package application

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/cache"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/snowflake/v2"
)

type musicTestVoices struct {
	mu     sync.Mutex
	states map[snowflake.ID]discord.VoiceState
}

func (v *musicTestVoices) VoiceState(guild, user snowflake.ID) (discord.VoiceState, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	state, ok := v.states[user]
	return state, ok && state.GuildID == guild
}

type musicTestSigned struct {
	calls []url.Values
	err   error
}

func (c *musicTestSigned) signed(_ context.Context, method string, params url.Values, target any) error {
	if method != "track.scrobble" {
		return fmt.Errorf("wrong method: %s", method)
	}
	c.calls = append(c.calls, params)
	if c.err != nil {
		return c.err
	}
	return json.Unmarshal([]byte(`{"scrobbles":{"@attr":{"accepted":"1"}}}`), target)
}

func musicTestSetup(t *testing.T) (*application, *musicScrobbler, *musicTestSigned, *musicTestVoices, time.Time) {
	t.Helper()
	store, err := openStore(filepath.Join(t.TempDir(), "music.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.db.Close() })
	a := &application{store: store}
	ctx := context.Background()
	if err = store.link(ctx, "1", "listener"); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{"session": "verified-session", musicScrobblingPreference: musicAuthorization("verified-session", "listener")} {
		if err = store.setPreference(ctx, "1", name, value); err != nil {
			t.Fatal(err)
		}
	}
	client := &musicTestSigned{}
	s := &musicScrobbler{ctx: ctx, store: store, client: client, trusted: map[snowflake.ID]bool{2: true}, queue: make(map[string]*musicQueueItem)}
	channel := snowflake.ID(100)
	voices := &musicTestVoices{states: map[snowflake.ID]discord.VoiceState{
		1: {GuildID: 10, UserID: 1, ChannelID: &channel},
		2: {GuildID: 10, UserID: 2, ChannelID: &channel},
	}}
	return a, s, client, voices, time.Now().Truncate(time.Second)
}

func musicTestMessage(start time.Time, duration string) discord.Message {
	return discord.Message{ID: snowflake.New(start), Author: discord.User{ID: 2, Bot: true}, Embeds: []discord.Embed{{
		Title: "Now Playing", Footer: &discord.EmbedFooter{Text: "sono-music/v1"}, Timestamp: &start,
		Fields: []discord.EmbedField{{Name: "Artist", Value: "Artist"}, {Name: "Track", Value: "Song"}, {Name: "Album", Value: "Album"}, {Name: "Duration", Value: duration}},
	}}}
}

func TestMusicPlaybackStrictContract(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	tests := []struct {
		name   string
		change func(*discord.Message)
	}{
		{"human", func(m *discord.Message) { m.Author.Bot = false }},
		{"webhook", func(m *discord.Message) { id := snowflake.ID(2); m.WebhookID = &id }},
		{"generic title", func(m *discord.Message) { m.Embeds[0].Footer = nil }},
		{"no timestamp", func(m *discord.Message) { m.Embeds[0].Timestamp = nil }},
		{"stale", func(m *discord.Message) { old := now.Add(-11 * time.Second); m.Embeds[0].Timestamp = &old }},
		{"future", func(m *discord.Message) { future := now.Add(time.Second); m.Embeds[0].Timestamp = &future }},
		{"old message", func(m *discord.Message) { m.ID = snowflake.New(now.Add(-time.Minute)) }},
		{"ambiguous", func(m *discord.Message) { m.Embeds = append(m.Embeds, m.Embeds[0]) }},
		{"duplicate field", func(m *discord.Message) { m.Embeds[0].Fields = append(m.Embeds[0].Fields, m.Embeds[0].Fields[0]) }},
		{"unknown field", func(m *discord.Message) {
			m.Embeds[0].Fields = append(m.Embeds[0].Fields, discord.EmbedField{Name: "Paused", Value: "yes"})
		}},
		{"missing artist", func(m *discord.Message) { m.Embeds[0].Fields[0].Value = " " }},
		{"multiline", func(m *discord.Message) { m.Embeds[0].Fields[1].Value = "Song\nby somebody" }},
		{"live", func(m *discord.Message) { m.Embeds[0].Fields[3].Value = "LIVE" }},
		{"short", func(m *discord.Message) { m.Embeds[0].Fields[3].Value = "29" }},
		{"overflow", func(m *discord.Message) { m.Embeds[0].Fields[3].Value = "99999999999999999999999" }},
	}
	if _, ok := parseMusicPlayback(musicTestMessage(now, "180"), now); !ok {
		t.Fatal("valid contract rejected")
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			m := musicTestMessage(now, "180")
			test.change(&m)
			if _, ok := parseMusicPlayback(m, now); ok {
				t.Fatal("unsafe format accepted")
			}
		})
	}
	for seconds, want := range map[int]time.Duration{30: 30 * time.Second, 59: 30 * time.Second, 180: 90 * time.Second, 1000: 240 * time.Second} {
		if got := musicThreshold(time.Duration(seconds) * time.Second); got != want {
			t.Errorf("%d: got %v want %v", seconds, got, want)
		}
	}
}

func TestMusicQueueThresholdTimestampAndDurableDedupe(t *testing.T) {
	_, s, client, voices, start := musicTestSetup(t)
	m := musicTestMessage(start, "180")
	s.enqueue(10, m, voices, start.Add(2*time.Second))
	s.enqueue(10, m, voices, start.Add(3*time.Second))
	s.process(start.Add(91 * time.Second))
	if len(client.calls) != 0 {
		t.Fatal("credited unobserved listening time")
	}
	s.process(start.Add(92 * time.Second))
	s.process(start.Add(93 * time.Second))
	if len(client.calls) != 1 {
		t.Fatalf("got %d submissions", len(client.calls))
	}
	call := client.calls[0]
	if call.Get("timestamp") != fmt.Sprint(start.Unix()) || call.Get("duration") != "180" || call.Get("sk") != "verified-session" || call.Get("album") != "Album" {
		t.Fatalf("incorrect payload: %v", call)
	}
	// Reconstructed queues share the persistent claim; no second network write.
	play, _ := parseMusicPlayback(m, start)
	s.submit(play, musicListener{id: "1", authorization: musicAuthorization("verified-session", "listener")})
	if len(client.calls) != 1 {
		t.Fatal("persistent dedupe failed")
	}
	// Two Discord users can authorize the same upstream account.
	s.store.link(s.ctx, "3", "listener")
	s.store.setPreference(s.ctx, "3", "session", "another-session")
	consent := musicAuthorization("another-session", "listener")
	s.store.setPreference(s.ctx, "3", musicScrobblingPreference, consent)
	s.submit(play, musicListener{id: "3", authorization: consent})
	if len(client.calls) != 1 {
		t.Fatal("same upstream account submitted twice")
	}
	if status := s.store.preference(context.Background(), "music-account:listener", "music-scrobble:"+musicClaimHash(play)); status != "accepted" {
		t.Fatalf("missing outcome: %q", status)
	}
}

func TestMusicQueueEligibilityAndInterruptions(t *testing.T) {
	for _, scenario := range []string{"untrusted", "different channel", "no voice cache", "deafened", "no opt in", "session replaced", "account replaced", "disabled", "leave rejoin", "bot leave", "skip", "expired", "cancelled"} {
		t.Run(scenario, func(t *testing.T) {
			a, s, client, voices, start := musicTestSetup(t)
			m := musicTestMessage(start, "180")
			switch scenario {
			case "untrusted":
				m.Author.ID = 3
			case "different channel":
				state := voices.states[1]
				other := snowflake.ID(101)
				state.ChannelID = &other
				voices.states[1] = state
			case "no voice cache":
				clear(voices.states)
			case "deafened":
				state := voices.states[1]
				state.SelfDeaf = true
				voices.states[1] = state
			case "no opt in":
				a.store.setPreference(s.ctx, "1", musicScrobblingPreference, "")
			}
			s.enqueue(10, m, voices, start)
			switch scenario {
			case "session replaced":
				a.store.setPreference(s.ctx, "1", "session", "different-session")
			case "account replaced":
				a.store.link(s.ctx, "1", "someone-else")
			case "disabled":
				a.musicScrobblingCommand(s.ctx, "1", "disable")
			case "leave rejoin":
				s.voiceUpdate(discord.VoiceState{GuildID: 10, UserID: 1})
			case "bot leave":
				s.voiceUpdate(discord.VoiceState{GuildID: 10, UserID: 2})
			case "skip":
				s.enqueue(10, musicTestMessage(start.Add(20*time.Second), "180"), voices, start.Add(20*time.Second))
			case "cancelled":
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				s.ctx = ctx
			}
			elapsed := 90 * time.Second
			if scenario == "expired" {
				elapsed = 200 * time.Second
			}
			s.process(start.Add(elapsed))
			if len(client.calls) != 0 {
				t.Fatal("ineligible listen submitted")
			}
		})
	}
}

func TestMusicFailedSubmissionNeverRetried(t *testing.T) {
	_, s, client, voices, start := musicTestSetup(t)
	client.err = fmt.Errorf("ambiguous network failure")
	s.enqueue(10, musicTestMessage(start, "60"), voices, start)
	s.process(start.Add(30 * time.Second))
	play, _ := parseMusicPlayback(musicTestMessage(start, "60"), start)
	s.submit(play, musicListener{id: "1", authorization: musicAuthorization("verified-session", "listener")})
	if len(client.calls) != 1 {
		t.Fatal("ambiguous failure retried")
	}
}

func TestMusicCommandVerifiedConsent(t *testing.T) {
	identity := "listener"
	a := testApp(t, func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		if r.Form.Get("method") != "user.getInfo" || r.Form.Get("sk") != "session" || r.Form.Get("api_sig") != apiSignature(r.Form, "secret") {
			t.Error("identity verification not signed correctly")
		}
		fmt.Fprintf(w, `{"user":{"name":%q}}`, identity)
	})
	a.music.secret = "secret"
	ctx := context.Background()
	if reply := a.musicScrobblingCommand(ctx, "1", "enable"); !strings.Contains(reply.content, "/connect") {
		t.Fatal(reply.content)
	}
	a.store.link(ctx, "1", "listener")
	a.store.setPreference(ctx, "1", "session", "session")
	identity = "different"
	if reply := a.musicScrobblingCommand(ctx, "1", "enable"); !strings.Contains(reply.content, "does not match") {
		t.Fatal(reply.content)
	}
	identity = "listener"
	if reply := a.musicScrobblingCommand(ctx, "1", "enable"); !strings.Contains(reply.content, "enabled") {
		t.Fatal(reply.content)
	}
	restarted := &application{store: a.store, music: a.music}
	if reply := restarted.musicScrobblingCommand(ctx, "1", "status"); !strings.Contains(reply.content, "enabled=true") {
		t.Fatal(reply.content)
	}
	a.musicScrobblingCommand(ctx, "1", "disable")
	if reply := a.musicScrobblingCommand(ctx, "1", ""); !strings.Contains(reply.content, "enabled=false") {
		t.Fatal(reply.content)
	}
}

func TestMusicDisgoHandlersAndShutdown(t *testing.T) {
	a, _, _, _, start := musicTestSetup(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := a.startMusicScrobbling(ctx, "2,invalid"); err == nil {
		t.Fatal("partial allowlist accepted")
	}
	stop, err := a.startMusicScrobbling(ctx, "2")
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	if _, err = a.startMusicScrobbling(ctx, "2"); err == nil {
		t.Fatal("duplicate worker started")
	}
	caches := cache.New(cache.WithCaches(cache.FlagVoiceStates))
	channel := snowflake.ID(100)
	for _, id := range []snowflake.ID{1, 2} {
		caches.AddVoiceState(discord.VoiceState{GuildID: 10, UserID: id, ChannelID: &channel})
	}
	client := &bot.Client{Caches: caches}
	guild := snowflake.ID(10)
	base := events.NewGenericEvent(client, 1, 0)
	a.onMusicMessage(&events.MessageCreate{GenericMessage: &events.GenericMessage{GenericEvent: base, GuildID: &guild, Message: musicTestMessage(start, "180")}})
	value, _ := musicScrobblers.Load(a)
	s := value.(*musicScrobbler)
	s.mu.Lock()
	size := len(s.queue)
	s.mu.Unlock()
	if size != 1 {
		t.Fatal("disgo event did not enqueue")
	}
	a.onMusicVoiceStateUpdate(&events.GuildVoiceStateUpdate{GenericGuildVoiceState: &events.GenericGuildVoiceState{GenericEvent: base, VoiceState: discord.VoiceState{GuildID: 10, UserID: 1}}})
	s.mu.Lock()
	listeners := len(s.queue[musicStreamKey(10, 2)].listeners)
	s.mu.Unlock()
	if listeners != 0 {
		t.Fatal("voice event did not cancel listener")
	}
	cancel()
	stop()
	if _, ok := musicScrobblers.Load(a); ok {
		t.Fatal("worker retained after shutdown")
	}
	if s.ctx.Err() == nil {
		t.Fatal("HTTP context not cancelled")
	}
}

type musicBlockingSigned struct {
	entered chan struct{}
}

func (c musicBlockingSigned) signed(ctx context.Context, _ string, _ url.Values, _ any) error {
	close(c.entered)
	<-ctx.Done()
	return ctx.Err()
}

func TestMusicCancellationAbortsInFlightWrite(t *testing.T) {
	_, s, _, voices, start := musicTestSetup(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.ctx = ctx
	client := musicBlockingSigned{entered: make(chan struct{})}
	s.client = client
	s.enqueue(10, musicTestMessage(start, "60"), voices, start)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.process(start.Add(30 * time.Second))
	}()
	select {
	case <-client.entered:
	case <-time.After(time.Second):
		t.Fatal("submission did not start")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("in-flight write ignored cancellation")
	}
}

func TestMusicVoiceInterruptionsRemainCancelledAfterRecovery(t *testing.T) {
	for _, scenario := range []string{"self deaf", "guild deaf", "move", "bot suppress", "bot move"} {
		t.Run(scenario, func(t *testing.T) {
			_, s, client, voices, start := musicTestSetup(t)
			s.enqueue(10, musicTestMessage(start, "60"), voices, start)
			id := snowflake.ID(1)
			if strings.HasPrefix(scenario, "bot") {
				id = 2
			}
			state := voices.states[id]
			switch scenario {
			case "self deaf":
				state.SelfDeaf = true
			case "guild deaf":
				state.GuildDeaf = true
			case "move", "bot move":
				channel := snowflake.ID(101)
				state.ChannelID = &channel
			case "bot suppress":
				state.Suppress = true
			}
			// Cache already shows recovery when an earlier interruption arrives.
			s.voiceUpdate(state)
			s.voiceUpdate(voices.states[id])
			s.process(start.Add(30 * time.Second))
			if len(client.calls) != 0 {
				t.Fatal("interrupted listen credited after recovery")
			}
		})
	}
}

func TestMusicLateListenerAndExpiredShortTrack(t *testing.T) {
	_, s, client, voices, start := musicTestSetup(t)
	state := voices.states[1]
	delete(voices.states, 1)
	s.enqueue(10, musicTestMessage(start, "60"), voices, start)
	voices.states[1] = state
	s.voiceUpdate(state)
	s.process(start.Add(30 * time.Second))
	if len(client.calls) != 0 {
		t.Fatal("late join credited before a new playback")
	}
	// The minimum 30s listen cannot fit in a 30s song announced 2s late.
	s.enqueue(10, musicTestMessage(start.Add(time.Minute), "30"), voices, start.Add(62*time.Second))
	s.process(start.Add(92 * time.Second))
	if len(client.calls) != 0 {
		t.Fatal("listening beyond track end credited")
	}
	s.enqueue(10, musicTestMessage(start.Add(2*time.Minute), "60"), nil, start.Add(2*time.Minute))
}

func TestMusicDistinctPlaybackAndEmptyAuthorization(t *testing.T) {
	_, s, client, _, start := musicTestSetup(t)
	play, _ := parseMusicPlayback(musicTestMessage(start, "60"), start)
	s.submit(play, musicListener{id: "1"})
	if len(client.calls) != 0 {
		t.Fatal("empty authorization submitted")
	}
	listener := musicListener{id: "1", authorization: musicAuthorization("verified-session", "listener")}
	s.submit(play, listener)
	play.start = play.start.Add(time.Minute)
	s.submit(play, listener)
	if len(client.calls) != 2 {
		t.Fatal("distinct repeat playback suppressed")
	}
}

func TestMusicConcurrentDurableClaim(t *testing.T) {
	_, s, client, _, start := musicTestSetup(t)
	play, _ := parseMusicPlayback(musicTestMessage(start, "60"), start)
	listener := musicListener{id: "1", authorization: musicAuthorization("verified-session", "listener")}
	var writers sync.WaitGroup
	for range 8 {
		writers.Add(1)
		go func() {
			defer writers.Done()
			s.submit(play, listener)
		}()
	}
	writers.Wait()
	if len(client.calls) != 1 {
		t.Fatalf("concurrent claim produced %d writes", len(client.calls))
	}
}

func TestMusicEnableRejectsAuthorizationChangedDuringVerification(t *testing.T) {
	var a *application
	a = testApp(t, func(w http.ResponseWriter, r *http.Request) {
		if err := a.store.setPreference(r.Context(), "1", "session", "replacement"); err != nil {
			t.Error(err)
		}
		fmt.Fprint(w, `{"user":{"name":"listener"}}`)
	})
	a.music.secret = "secret"
	ctx := context.Background()
	if err := a.store.link(ctx, "1", "listener"); err != nil {
		t.Fatal(err)
	}
	if err := a.store.setPreference(ctx, "1", "session", "original"); err != nil {
		t.Fatal(err)
	}
	reply := a.musicScrobblingCommand(ctx, "1", "enable")
	if !strings.Contains(reply.content, "changed during verification") {
		t.Fatal(reply.content)
	}
	if consent := a.store.preference(ctx, "1", musicScrobblingPreference); consent != "" {
		t.Fatal("consent saved after authorization changed")
	}
}
