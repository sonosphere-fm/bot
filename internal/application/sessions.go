package application

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
)

func apiSignature(params url.Values, secret string) string {
	var keys []string
	for key := range params {
		if key != "format" && key != "callback" && key != "api_sig" {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	var text strings.Builder
	for _, key := range keys {
		text.WriteString(key)
		text.WriteString(params.Get(key))
	}
	text.WriteString(secret)
	digest := md5.Sum([]byte(text.String()))
	return hex.EncodeToString(digest[:])
}

func (l *sonosphere) signed(ctx context.Context, method string, params url.Values, target any) error {
	if l.secret == "" {
		return fmt.Errorf("Sonosphere shared secret is not configured")
	}
	return l.callAPI(ctx, method, params, true, target)
}

var sessionCommands = []struct{ name, description string }{
	{"logout", "Unlink your Sonosphere account and clear saved authorization."},
	{"connect", "Authorize your Sonosphere account; run again after approving the link."},
	{"disconnect", "Remove your Sonosphere authorization session."},
	{"love", "Love your current track, or specify Artist | Track."},
	{"unlove", "Unlove your current track, or specify Artist | Track."},
	{"scrobble", "Scrobble a track now: Artist | Track | Album (requires /connect)."},
}

func isSessionCommand(name string) bool {
	for _, item := range sessionCommands {
		if item.name == name {
			return true
		}
	}
	return false
}

func (a *application) sessionCommand(ctx context.Context, id, command, argument string) commandReply {
	if command == "logout" {
		tx, err := a.store.db.BeginTx(ctx, nil)
		if err != nil {
			return storageFailure(err)
		}
		defer tx.Rollback()
		if _, err = tx.ExecContext(ctx, "DELETE FROM accounts WHERE discord_id=?", id); err != nil {
			return storageFailure(err)
		}
		if _, err = tx.ExecContext(ctx, "DELETE FROM preferences WHERE owner=? AND name IN ('session','auth-token','music-scrobbling')", id); err != nil {
			return storageFailure(err)
		}
		if err = tx.Commit(); err != nil {
			return storageFailure(err)
		}
		return commandReply{content: "Logged out. Your Sonosphere link and saved authorization have been cleared. Your settings and listening cache are preserved. Use /login to authorize again."}
	}
	if command == "disconnect" {
		if err := a.store.setPreference(ctx, id, "session", ""); err != nil {
			return storageFailure(err)
		}
		return commandReply{content: "Your Sonosphere authorization has been removed from this bot."}
	}
	if a.music.secret == "" {
		return commandReply{content: "The operator must configure SONOSPHERE_SHARED_SECRET to enable account authorization and writes."}
	}
	if command == "connect" {
		return a.connect(ctx, id)
	}
	session := a.store.preference(ctx, id, "session")
	if session == "" {
		return commandReply{content: "Authorize your own Sonosphere account with /connect first."}
	}
	parts := strings.Split(argument, "|")
	if command == "love" || command == "unlove" {
		if artist, title, ok := splitEntityPair(argument); ok {
			parts = []string{artist, title}
		} else if strings.TrimSpace(argument) != "" {
			artist, title, err := a.searchEntity(ctx, entityTrack, argument)
			if err != nil {
				return apiFailure(err)
			}
			parts = []string{artist, title}
		}
	}
	if strings.TrimSpace(argument) == "" && (command == "love" || command == "unlove") {
		username, err := a.store.username(ctx, id)
		if err != nil {
			return commandReply{content: "Link your account with /login first."}
		}
		tracks, err := a.music.recent(ctx, username)
		if err != nil {
			return apiFailure(err)
		}
		if len(tracks) == 0 {
			return commandReply{content: "No recent track found."}
		}
		parts = []string{tracks[0].Artist.Name, tracks[0].Name}
	}
	if len(parts) < 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
		return commandReply{content: "Use Artist | Track, optionally followed by | Album."}
	}
	params := url.Values{"sk": {session}, "artist": {strings.TrimSpace(parts[0])}, "track": {strings.TrimSpace(parts[1])}}
	if len(parts) > 2 {
		params.Set("album", strings.TrimSpace(parts[2]))
	}
	if command == "scrobble" {
		params.Set("timestamp", fmt.Sprint(time.Now().Unix()))
	}
	var response map[string]json.RawMessage
	if err := a.music.signed(ctx, "track."+command, params, &response); err != nil {
		return apiFailure(err)
	}
	if command == "scrobble" {
		var result struct {
			Attr struct {
				Accepted int `json:"accepted,string"`
				Ignored  int `json:"ignored,string"`
			} `json:"@attr"`
		}
		if err := json.Unmarshal(response["scrobbles"], &result); err != nil || result.Attr.Accepted < 1 {
			return commandReply{content: "Sonosphere did not accept the scrobble. Check the track details and try again."}
		}
	}
	return commandReply{content: "Sonosphere confirmed: " + command + " — " + shortText(parts[0], 80) + " / " + shortText(parts[1], 100)}
}

func (a *application) connect(ctx context.Context, id string) commandReply {
	token := a.store.preference(ctx, id, "auth-token")
	if token == "" {
		var response struct {
			Token string `json:"token"`
		}
		if err := a.music.signed(ctx, "auth.getToken", url.Values{}, &response); err != nil {
			return apiFailure(err)
		}
		if response.Token == "" {
			return commandReply{content: "Sonosphere did not issue an authorization token."}
		}
		if err := a.store.setPreference(ctx, id, "auth-token", response.Token); err != nil {
			return storageFailure(err)
		}
		link := "https://sonosphere.fm/api/auth?" + url.Values{"api_key": {a.music.apiKey}, "token": {response.Token}}.Encode()
		return commandReply{content: "Open Sonosphere to approve access, then click Confirm authorization below.", components: []discord.LayoutComponent{discord.NewActionRow(discord.NewLinkButton("Authorize Sonosphere", link), discord.NewPrimaryButton("Confirm authorization", "authconfirm:"+id))}}
	}
	var response struct {
		Session struct {
			Name string `json:"name"`
			Key  string `json:"key"`
		} `json:"session"`
	}
	if err := a.music.signed(ctx, "auth.getSession", url.Values{"token": {token}}, &response); err != nil {
		if failure, ok := err.(*sonosphereError); ok && failure.Code == 14 {
			return commandReply{content: "Approve the authorization link first, then run /connect again."}
		}
		a.store.setPreference(ctx, id, "auth-token", "")
		return apiFailure(err)
	}
	if response.Session.Name == "" || response.Session.Key == "" {
		return commandReply{content: "Sonosphere returned an incomplete authorization session."}
	}
	tx, err := a.store.db.BeginTx(ctx, nil)
	if err != nil {
		return storageFailure(err)
	}
	defer tx.Rollback()
	for name, value := range map[string]string{"session": response.Session.Key, "auth-token": ""} {
		if _, err = tx.ExecContext(ctx, `INSERT INTO preferences(owner,name,value) VALUES(?,?,?) ON CONFLICT(owner,name) DO UPDATE SET value=excluded.value`, id, name, value); err != nil {
			return storageFailure(err)
		}
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO accounts(discord_id,username) VALUES(?,?) ON CONFLICT(discord_id) DO UPDATE SET username=excluded.username`, id, response.Session.Name); err != nil {
		return storageFailure(err)
	}
	if err = tx.Commit(); err != nil {
		return storageFailure(err)
	}
	return commandReply{content: "Authorized " + profileURL(response.Session.Name) + ". You can now use /love, /unlove and /scrobble."}
}
