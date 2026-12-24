package application

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"unicode"

	"github.com/disgoorg/disgo/discord"
)

// fmOptions are caller-owned preferences, even when viewing another user's FM.
// All layouts, including legacy text aliases, deliberately render Discord embeds.
type fmOptions struct {
	Layout  string   `json:"layout"`
	Tracks  int      `json:"tracks"`
	Message string   `json:"message,omitempty"`
	Footer  string   `json:"footer"`
	Buttons []string `json:"buttons,omitempty"`
	Cover   string   `json:"cover"`
}

func defaultFMOptions() fmOptions {
	return fmOptions{Layout: "embedfull", Tracks: 1, Footer: "default", Cover: "animated"}
}

func fmLayout(value string) (string, bool) {
	switch strings.ToLower(value) {
	case "embedfull", "textfull":
		return "embedfull", true
	case "embedmini":
		return "embedmini", true
	case "embedtiny", "oneline", "textoneline":
		return "embedtiny", true
	case "textmini":
		return "textmini", true
	}
	return "", false
}

// parseFMArguments recognizes leading options only. The first ordinary word
// starts a verbatim custom message; -- explicitly starts a message containing
// option-like words. Use selectedUserKey for users; bare words are never users.
// Examples: embedmini tracks=2 footer=off; embedtiny -- this is a nice song.
func parseFMArguments(argument string, options fmOptions) (fmOptions, error) {
	options.Buttons = append([]string(nil), options.Buttons...)
	remaining := strings.TrimSpace(argument)
	for remaining != "" {
		end := strings.IndexFunc(remaining, unicode.IsSpace)
		if end < 0 {
			end = len(remaining)
		}
		token := remaining[:end]
		if token == "--" {
			options.Message = strings.TrimSpace(remaining[end:])
			break
		}
		if layout, ok := fmLayout(token); ok {
			options.Layout = layout
		} else if key, value, ok := strings.Cut(strings.TrimPrefix(token, "--"), "="); ok {
			if err := setFMOption(&options, strings.ToLower(key), value); err != nil {
				return options, err
			}
		} else if strings.HasPrefix(token, "--") {
			return options, fmt.Errorf("unknown FM option %q; use key=value or -- before a message", token)
		} else {
			options.Message = remaining
			break
		}
		remaining = strings.TrimSpace(remaining[end:])
	}
	return options, validateFMOptions(options)
}

func setFMOption(options *fmOptions, key, value string) error {
	switch key {
	case "layout", "mode", "embed-type":
		layout, ok := fmLayout(value)
		if !ok {
			return errors.New("choose embedfull, embedmini, embedtiny or textmini (all render embeds)")
		}
		options.Layout = layout
	case "tracks":
		n, err := strconv.Atoi(value)
		if err != nil || (n != 1 && n != 2) {
			return errors.New("tracks must be 1 or 2")
		}
		options.Tracks = n
	case "message":
		options.Message = value
	case "footer":
		options.Footer = value
	case "buttons":
		options.Buttons = nil
		if value != "off" && value != "" {
			options.Buttons = strings.Split(strings.ToLower(value), ",")
		}
	case "cover":
		options.Cover = strings.ToLower(value)
	default:
		return fmt.Errorf("unknown FM setting %q", key)
	}
	return validateFMOptions(*options)
}

func validateFMOptions(options fmOptions) error {
	if _, ok := fmLayout(options.Layout); !ok || (options.Tracks != 1 && options.Tracks != 2) {
		return errors.New("invalid FM layout or track count")
	}
	if options.Cover != "still" && options.Cover != "animated" {
		return errors.New("cover must be still or animated")
	}
	if len([]rune(options.Message)) > 500 || len([]rune(options.Footer)) > 256 {
		return errors.New("FM message is limited to 500 characters; footer to 256")
	}
	if len(options.Buttons) > 5 {
		return errors.New("choose at most five FM buttons")
	}
	seen := make(map[string]bool)
	for _, button := range options.Buttons {
		switch button {
		case "profile", "spotify", "applemusic", "youtube", "genius":
		default:
			return fmt.Errorf("unknown FM button %q", button)
		}
		if seen[button] {
			return fmt.Errorf("duplicate FM button %q", button)
		}
		seen[button] = true
	}
	return nil
}

// fmPreferences returns database/JSON errors rather than silently losing saved
// settings. With no new preferences it imports the existing social mode value.
func (s *accountStore) fmPreferences(ctx context.Context, owner string) (fmOptions, error) {
	options := defaultFMOptions()
	rows, err := s.db.QueryContext(ctx, "SELECT name,value FROM preferences WHERE owner=? AND name IN ('mode','fm-options')", owner)
	if err != nil {
		return options, err
	}
	defer rows.Close()
	values := make(map[string]string)
	for rows.Next() {
		var name, value string
		if err := rows.Scan(&name, &value); err != nil {
			return options, err
		}
		values[name] = value
	}
	if err := rows.Err(); err != nil {
		return options, err
	}
	if raw := values["fm-options"]; raw != "" {
		if err := json.Unmarshal([]byte(raw), &options); err != nil {
			return options, fmt.Errorf("decode FM preferences: %w", err)
		}
	} else if layout, ok := fmLayout(values["mode"]); ok {
		options.Layout = layout
	}
	return options, validateFMOptions(options)
}

// setFMPreference validates a single setting and persists the complete options
// atomically in one row. Multiword message/footer values are accepted directly.
func (s *accountStore) setFMPreference(ctx context.Context, owner, setting, value string) error {
	options, err := s.fmPreferences(ctx, owner)
	if err != nil {
		return err
	}
	if err := setFMOption(&options, setting, value); err != nil {
		return err
	}
	data, err := json.Marshal(options)
	if err != nil {
		return err
	}
	return s.setPreference(ctx, owner, "fm-options", string(data))
}

// fmWithOptions is the replacement for execute's nowPlaying + mode conversion
// block. username must already be resolved through the existing user machinery.
func (a *application) fmWithOptions(ctx context.Context, owner, username, argument string) commandReply {
	options, err := a.store.fmPreferences(ctx, owner)
	if err != nil {
		return storageFailure(err)
	}
	options, err = parseFMArguments(argument, options)
	if err != nil {
		return analyticsEmbed("FM options", err.Error())
	}
	tracks, err := a.music.fmRecent(ctx, username, options.Tracks)
	if err != nil {
		return apiFailure(err)
	}
	reply := renderFM(username, tracks, options)
	if len(tracks) > 0 && len(reply.embeds) > 0 {
		art := fmCoverURL(tracks[0], options.Cover)
		if art != "" {
			if color, ok := a.music.artworkColor(ctx, art); ok {
				reply.embeds[0].Color = color
			}
		}
	}
	return reply
}

// fmRecent requests two tracks when needed instead of relying on recent's
// hardcoded limit=1. It retains artwork normalization and now-playing fallback.
func (l *sonosphere) fmRecent(ctx context.Context, username string, count int) ([]recentTrack, error) {
	if count == 1 {
		return l.recent(ctx, username)
	}
	if count != 2 {
		return nil, errors.New("FM track count must be 1 or 2")
	}
	if err := l.wait(ctx); err != nil {
		return nil, err
	}
	u, err := url.Parse(l.endpoint)
	if err != nil {
		return nil, errors.New("invalid Sonosphere endpoint")
	}
	query := u.Query()
	for key, value := range map[string]string{"method": "user.getRecentTracks", "user": username, "api_key": l.apiKey, "format": "json", "limit": "2"} {
		query.Set(key, value)
	}
	u.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, errors.New("could not create Sonosphere request")
	}
	req.Header.Set("User-Agent", "SonoBot/1.0")
	resp, err := l.http.Do(req)
	if err != nil {
		return nil, errors.New("Sonosphere could not be reached")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests {
		l.cooldown(resp.Header.Get("Retry-After"))
		return nil, &sonosphereError{Code: 29}
	}
	var result struct {
		Code   int `json:"error"`
		Recent struct {
			Tracks []recentTrack `json:"track"`
		} `json:"recenttracks"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&result); err != nil {
		return nil, errors.New("Sonosphere returned an invalid response")
	}
	if result.Code != 0 {
		if result.Code == 29 {
			l.cooldown("")
		}
		return nil, &sonosphereError{Code: result.Code}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Sonosphere returned HTTP %d", resp.StatusCode)
	}
	tracks := result.Recent.Tracks
	if len(tracks) > count {
		tracks = tracks[:count]
	}
	for i := range tracks {
		for j := range tracks[i].Images {
			tracks[i].Images[j].URL = l.imageURL(tracks[i].Images[j].URL)
		}
	}
	if len(tracks) > 0 && tracks[0].Attr.NowPlaying == "true" && !hasArtwork(tracks[0]) {
		l.addNowPlayingArtwork(ctx, username, &tracks[0])
	}
	return tracks, nil
}

func renderFM(username string, tracks []recentTrack, options fmOptions) commandReply {
	if err := validateFMOptions(options); err != nil {
		return analyticsEmbed("FM options", err.Error())
	}
	if len(tracks) == 0 {
		return analyticsEmbed("No listening history", "No listening history found for "+profileURL(username)+". Scrobble a track and try again.")
	}
	track := tracks[0]
	embed := trackEmbed(username, track)
	embed.Title = fmLimit(embed.Title, 256)
	embed.Image = nil
	art := fmCoverURL(track, options.Cover)
	layout, _ := fmLayout(options.Layout)
	if art != "" && layout == "embedfull" {
		embed = embed.WithImage(art)
	} else if art != "" && layout == "embedmini" {
		embed = embed.WithThumbnail(art)
	}
	if layout == "embedtiny" || layout == "textmini" {
		embed.Fields = nil
		embed.Description = embedText(track.Artist.Name) + " — **" + embedText(track.Name) + "**"
		if layout == "textmini" && track.Album.Name != "" {
			embed.Description += "\n" + embedText(track.Album.Name)
		}
	}
	if options.Tracks == 2 && len(tracks) > 1 {
		previous := embedText(fmLimit(tracks[1].Artist.Name, 180)) + " — " + embedText(fmLimit(tracks[1].Name, 180))
		embed = embed.AddField("Previous scrobble", previous, false)
	}
	if options.Message != "" {
		embed = embed.AddField("Message", embedText(options.Message), false)
	}
	switch options.Footer {
	case "default":
	case "off", "":
		embed.Footer = nil
	default:
		embed = embed.WithFooterText(options.Footer)
	}
	reply := commandReply{embeds: []discord.Embed{embed}}
	if len(options.Buttons) > 0 {
		buttons := make([]discord.InteractiveComponent, 0, len(options.Buttons))
		for _, kind := range options.Buttons {
			label, link := fmActionLink(kind, username, track)
			buttons = append(buttons, discord.NewLinkButton(label, link))
		}
		reply.components = []discord.LayoutComponent{discord.NewActionRow(buttons...)}
	}
	return reply
}

// Still mode uses only JPEG/PNG candidates, never inventing a CDN conversion
// URL. Unknown formats (including potentially animated WebP) are omitted.
// The upstream server still controls the actual bytes returned at any URL.
func fmCoverURL(track recentTrack, mode string) string {
	for i := len(track.Images) - 1; i >= 0; i-- {
		raw := track.Images[i].URL
		if !safeImageURL(raw) {
			continue
		}
		u, _ := url.Parse(raw)
		ext := strings.ToLower(path.Ext(u.Path))
		if mode != "still" || ext == ".jpg" || ext == ".jpeg" || ext == ".png" {
			return raw
		}
	}
	return ""
}

func fmActionLink(kind, username string, track recentTrack) (string, string) {
	search := fmLimit(track.Artist.Name+" "+track.Name, 300)
	query := url.QueryEscape(search)
	switch kind {
	case "spotify":
		return "Spotify", "https://open.spotify.com/search/" + url.PathEscape(search)
	case "applemusic":
		return "Apple Music", "https://music.apple.com/us/search?term=" + query
	case "youtube":
		return "YouTube", "https://www.youtube.com/results?search_query=" + query
	case "genius":
		return "Genius", "https://genius.com/search?q=" + query
	default:
		return "Sonosphere profile", profileURL(username)
	}
}

func fmLimit(value string, limit int) string {
	runes := []rune(value)
	if len(runes) > limit {
		return string(runes[:limit-1]) + "…"
	}
	return value
}
