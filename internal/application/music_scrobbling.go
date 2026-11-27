package application

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/snowflake/v2"
)

const musicScrobblingPreference = "music-scrobbling"

// Only this explicit producer contract is supported. No title/description or
// service-specific markdown guessing is performed:
//
//	title: Now Playing; footer.text: sono-music/v1; timestamp: actual track start
//	fields: Artist, Track, Duration (integer seconds), optional Album
//
// Producers must announce every new playback (including repeats) with a NEW
// message within ten seconds of its start. Edits, live streams and pause/seek
// playback are unsupported: producers must stop announcing those sessions.
// A bot leaving, moving, or becoming suppressed cancels its pending playback.
type musicPlayback struct {
	artist, track, album string
	start                time.Time
	duration             time.Duration
}

type musicVoiceCache interface {
	VoiceState(snowflake.ID, snowflake.ID) (discord.VoiceState, bool)
}

type musicSignedClient interface {
	signed(context.Context, string, url.Values, any) error
}

type musicListener struct {
	id, authorization string
	eligibleAt        time.Time
}

type musicQueueItem struct {
	play                musicPlayback
	guild, bot, channel snowflake.ID
	voices              musicVoiceCache
	listeners           map[string]musicListener
}

// application is owned by another file. Keep optional integration state here,
// and explicitly unregister it on shutdown rather than extending that struct.
var musicScrobblers sync.Map // *application -> *musicScrobbler

type musicScrobbler struct {
	mu      sync.Mutex
	ctx     context.Context
	store   *accountStore
	client  musicSignedClient
	trusted map[snowflake.ID]bool
	queue   map[string]*musicQueueItem
}

// startMusicScrobbling must run before opening the gateway. The returned stop
// cancels in-flight HTTP and waits for the worker; it is safe to call repeatedly.
// An empty allowlist is fail-closed. Invalid IDs fail startup, not partially trust.
func (a *application) startMusicScrobbling(parent context.Context, ids string) (func(), error) {
	trusted := make(map[snowflake.ID]bool)
	for _, text := range strings.Fields(strings.ReplaceAll(ids, ",", " ")) {
		id, err := snowflake.Parse(text)
		if err != nil || id == 0 {
			return nil, fmt.Errorf("MUSIC_BOT_IDS contains an invalid bot ID")
		}
		trusted[id] = true
	}
	ctx, cancel := context.WithCancel(parent)
	s := &musicScrobbler{ctx: ctx, store: a.store, client: a.music, trusted: trusted, queue: make(map[string]*musicQueueItem)}
	if _, loaded := musicScrobblers.LoadOrStore(a, s); loaded {
		cancel()
		return nil, fmt.Errorf("music scrobbling already started")
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer musicScrobblers.CompareAndDelete(a, s)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.process(time.Now())
			}
		}
	}()
	return func() { cancel(); <-done }, nil
}

func musicAuthorization(session, username string) string {
	if session == "" || username == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(session + "\x00" + strings.ToLower(username)))
	return hex.EncodeToString(sum[:])
}

func (a *application) musicScrobblingCommand(ctx context.Context, id, argument string) commandReply {
	switch strings.ToLower(strings.TrimSpace(argument)) {
	case "disable":
		if err := a.store.setPreference(ctx, id, musicScrobblingPreference, ""); err != nil {
			return storageFailure(err)
		}
		if value, ok := musicScrobblers.Load(a); ok {
			s := value.(*musicScrobbler)
			s.mu.Lock()
			for _, item := range s.queue {
				delete(item.listeners, id)
			}
			s.mu.Unlock()
		}
		return commandReply{content: "Music-bot scrobbling disabled."}
	case "", "status":
		username, _ := a.store.username(ctx, id)
		auth := musicAuthorization(a.store.preference(ctx, id, "session"), username)
		enabled := auth != "" && a.store.preference(ctx, id, musicScrobblingPreference) == auth
		active := false
		if value, ok := musicScrobblers.Load(a); ok {
			s := value.(*musicScrobbler)
			active = s.ctx.Err() == nil && len(s.trusted) != 0
		}
		return commandReply{content: fmt.Sprintf("Music-bot scrobbling: enabled=%t; trusted-bot integration active=%t; readiness: %s. Use enable or disable. Only supported now-playing embeds count while you remain in the bot's voice channel and are not deafened.", enabled, active, a.musicReadiness())}
	case "enable":
		return a.enableMusicScrobbling(ctx, id)
	default:
		return commandReply{content: "Use music-scrobbling enable, disable, or status."}
	}
}

func (a *application) enableMusicScrobbling(ctx context.Context, id string) commandReply {
	if a.music == nil || a.music.secret == "" {
		return commandReply{content: "The operator must configure SONOSPHERE_SHARED_SECRET first."}
	}
	session := a.store.preference(ctx, id, "session")
	username, err := a.store.username(ctx, id)
	if err != nil || session == "" {
		return commandReply{content: "Authorize your own account with /connect first."}
	}
	// /login can replace a public account link independently of /connect. Verify
	// the authenticated identity before binding consent to this session/account.
	var response struct {
		User struct {
			Name string `json:"name"`
		} `json:"user"`
	}
	if err = a.music.signed(ctx, "user.getInfo", url.Values{"sk": {session}}, &response); err != nil {
		return apiFailure(err)
	}
	if !strings.EqualFold(response.User.Name, username) || response.User.Name == "" {
		return commandReply{content: "Your linked account does not match your authorized session. Run /disconnect and /connect first."}
	}
	currentUsername, currentErr := a.store.username(ctx, id)
	if currentErr != nil || currentUsername != username || a.store.preference(ctx, id, "session") != session {
		return commandReply{content: "Your account authorization changed during verification. Try enable again."}
	}
	if err = a.store.setPreference(ctx, id, musicScrobblingPreference, musicAuthorization(session, username)); err != nil {
		return storageFailure(err)
	}
	return commandReply{content: "Music-bot scrobbling enabled for your verified account. Listening starts with the next supported announcement from a trusted bot while you are in its voice channel. Use status to check operator configuration."}
}

func parseMusicPlayback(message discord.Message, now time.Time) (musicPlayback, bool) {
	var play musicPlayback
	if message.ID == 0 || len(message.Embeds) != 1 || message.WebhookID != nil || !message.Author.Bot {
		return play, false
	}
	embed := message.Embeds[0]
	if embed.Title != "Now Playing" || embed.Footer == nil || embed.Footer.Text != "sono-music/v1" || embed.Timestamp == nil {
		return play, false
	}
	play.start = *embed.Timestamp
	created := message.ID.Time()
	if play.start.After(now) || now.Sub(play.start) > 10*time.Second || created.Before(play.start.Add(-time.Second)) || created.After(play.start.Add(10*time.Second)) {
		return play, false
	}
	fields := make(map[string]string)
	for _, field := range embed.Fields {
		if _, exists := fields[field.Name]; exists {
			return play, false
		}
		switch field.Name {
		case "Artist", "Track", "Album", "Duration":
		default:
			return play, false
		}
		value := strings.TrimSpace(field.Value)
		if value == "" || len(value) > 512 || strings.ContainsAny(value, "\r\n\x00") {
			return play, false
		}
		fields[field.Name] = value
	}
	seconds, err := strconv.ParseUint(fields["Duration"], 10, 32)
	if err != nil || seconds < 30 || seconds > 86400 || fields["Artist"] == "" || fields["Track"] == "" {
		return play, false
	}
	play.artist, play.track, play.album = fields["Artist"], fields["Track"], fields["Album"]
	play.duration = time.Duration(seconds) * time.Second
	return play, true
}

func musicThreshold(duration time.Duration) time.Duration {
	return max(30*time.Second, min(duration/2, 240*time.Second))
}

func (a *application) onMusicMessage(event *events.MessageCreate) {
	value, ok := musicScrobblers.Load(a)
	if !ok || event == nil || event.GenericMessage == nil || event.GuildID == nil || event.GenericEvent == nil {
		return
	}
	client := event.Client()
	if client == nil || client.Caches == nil {
		return
	}
	value.(*musicScrobbler).enqueue(*event.GuildID, event.Message, client.Caches, time.Now())
}

func musicStreamKey(guild, bot snowflake.ID) string { return guild.String() + ":" + bot.String() }

func (s *musicScrobbler) enqueue(guild snowflake.ID, message discord.Message, voices musicVoiceCache, now time.Time) {
	if s.ctx.Err() != nil || guild == 0 || voices == nil || !s.trusted[message.Author.ID] {
		return
	}
	play, ok := parseMusicPlayback(message, now)
	if !ok {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := musicStreamKey(guild, message.Author.ID)
	if old := s.queue[key]; old != nil && !play.start.After(old.play.start) {
		return
	}
	// Even a new playback with no eligible listeners replaces the previous song.
	delete(s.queue, key)
	state, ok := voices.VoiceState(guild, message.Author.ID)
	if !ok || state.ChannelID == nil || state.Suppress {
		return
	}
	item := &musicQueueItem{play: play, guild: guild, bot: message.Author.ID, channel: *state.ChannelID, voices: voices, listeners: make(map[string]musicListener)}
	rows, err := s.store.db.QueryContext(s.ctx, `SELECT p.owner,p.value,session.value,a.username FROM preferences p
		JOIN preferences session ON session.owner=p.owner AND session.name='session'
		JOIN accounts a ON a.discord_id=p.owner WHERE p.name=? AND p.value<>''`, musicScrobblingPreference)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var id, consent, session, username string
		if rows.Scan(&id, &consent, &session, &username) != nil || consent != musicAuthorization(session, username) || session == "" {
			continue
		}
		user, err := snowflake.Parse(id)
		if err != nil || !item.present(user) || user == item.bot {
			continue
		}
		item.listeners[id] = musicListener{id: id, authorization: consent, eligibleAt: now.Add(musicThreshold(play.duration))}
	}
	if rows.Err() == nil {
		s.queue[key] = item
	}
}

func (item *musicQueueItem) present(user snowflake.ID) bool {
	bot, ok := item.voices.VoiceState(item.guild, item.bot)
	if !ok || bot.ChannelID == nil || *bot.ChannelID != item.channel || bot.Suppress {
		return false
	}
	state, ok := item.voices.VoiceState(item.guild, user)
	return ok && state.ChannelID != nil && *state.ChannelID == item.channel && !state.GuildDeaf && !state.SelfDeaf
}

// Disgo dispatches this for joins, moves, leaves AND deafening changes, after
// updating its voice cache. Use the event itself so a rapid leave/rejoin cannot
// retrospectively turn an interrupted listen into a continuous one.
func (a *application) onMusicVoiceStateUpdate(event *events.GuildVoiceStateUpdate) {
	if event == nil || event.GenericGuildVoiceState == nil {
		return
	}
	if value, ok := musicScrobblers.Load(a); ok {
		value.(*musicScrobbler).voiceUpdate(event.VoiceState)
	}
}

func (s *musicScrobbler) voiceUpdate(state discord.VoiceState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, item := range s.queue {
		if item.guild != state.GuildID {
			continue
		}
		left := state.ChannelID == nil || *state.ChannelID != item.channel
		if state.UserID == item.bot && (left || state.Suppress) {
			clear(item.listeners)
		} else if left || state.GuildDeaf || state.SelfDeaf {
			delete(item.listeners, state.UserID.String())
		}
	}
}

func (s *musicScrobbler) process(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, item := range s.queue {
		for id, listener := range item.listeners {
			user, err := snowflake.Parse(id)
			if err != nil || !item.present(user) || now.After(item.play.start.Add(item.play.duration).Add(time.Second)) {
				delete(item.listeners, id)
				continue
			}
			if now.Before(listener.eligibleAt) {
				continue
			}
			delete(item.listeners, id)
			s.submit(item.play, listener)
		}
		// Retain an empty item through the freshness window to reject duplicate
		// announcements, without retaining every completed song in memory.
		if len(item.listeners) == 0 && now.Sub(item.play.start) > 10*time.Second {
			delete(s.queue, key)
		}
	}
}

func (s *musicScrobbler) submit(play musicPlayback, listener musicListener) {
	if s.client == nil || listener.authorization == "" || s.ctx.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(s.ctx, 10*time.Second)
	defer cancel()
	session := s.store.preference(ctx, listener.id, "session")
	username, err := s.store.username(ctx, listener.id)
	if err != nil || ctx.Err() != nil || listener.authorization != musicAuthorization(session, username) || s.store.preference(ctx, listener.id, musicScrobblingPreference) != listener.authorization {
		return
	}
	// Durable at-most-once claim, also across duplicate messages, bot sources and
	// restarts. Claim BEFORE HTTP: ambiguous failures are never automatically
	// retried, because the upstream may have accepted the write already.
	name := "music-scrobble:" + musicClaimHash(play)
	owner := "music-account:" + strings.ToLower(username)
	result, err := s.store.db.ExecContext(ctx, `INSERT INTO preferences(owner,name,value) VALUES(?,?,'attempted') ON CONFLICT(owner,name) DO NOTHING`, owner, name)
	if err != nil {
		return
	}
	count, err := result.RowsAffected()
	if err != nil || count != 1 {
		return
	}
	params := url.Values{"sk": {session}, "artist": {play.artist}, "track": {play.track}, "album": {play.album}, "duration": {strconv.FormatInt(int64(play.duration/time.Second), 10)}, "timestamp": {strconv.FormatInt(play.start.Unix(), 10)}}
	var response struct {
		Scrobbles struct {
			Attr struct {
				Accepted string `json:"accepted"`
			} `json:"@attr"`
		} `json:"scrobbles"`
	}
	status := "failed-or-unknown"
	if err = s.client.signed(ctx, "track.scrobble", params, &response); err == nil && response.Scrobbles.Attr.Accepted == "1" {
		status = "accepted"
	}
	// Do not persist payloads, session keys, or upstream error text.
	_ = s.store.setPreference(ctx, owner, name, status)
}

func musicClaimHash(play musicPlayback) string {
	digest := sha256.Sum256([]byte(fmt.Sprintf("%d\x00%s\x00%s", play.start.Unix(), strings.ToLower(play.artist), strings.ToLower(play.track))))
	return hex.EncodeToString(digest[:])
}
