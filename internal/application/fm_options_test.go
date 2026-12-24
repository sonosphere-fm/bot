package application

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/disgoorg/disgo/discord"
)

func TestFMArgumentParsing(t *testing.T) {
	base := defaultFMOptions()
	base.Buttons = []string{"profile"}
	for _, tc := range []struct {
		input, layout, message string
		tracks                 int
	}{
		{"", "embedfull", "", 1},
		{"embedmini tracks=2 this is a nice song", "embedmini", "this is a nice song", 2},
		{"embedtiny -- embedfull is too big", "embedtiny", "embedfull is too big", 1},
		{"textmini", "textmini", "", 1},
		{"textfull", "embedfull", "", 1},
		{"oneline", "embedtiny", "", 1},
		{"--layout=embedmini --tracks=2 -- nice  song", "embedmini", "nice  song", 2},
		{"my song tracks=2", "embedfull", "my song tracks=2", 1},
	} {
		t.Run(tc.input, func(t *testing.T) {
			got, err := parseFMArguments(tc.input, base)
			if err != nil || got.Layout != tc.layout || got.Message != tc.message || got.Tracks != tc.tracks {
				t.Fatalf("options=%+v err=%v", got, err)
			}
		})
	}
	for _, input := range []string{"tracks=0", "tracks=3", "layout=nope", "cover=nope", "buttons=delete", "buttons=profile,profile", "bogus=yes", "--bogus", strings.Repeat("x", 501)} {
		if _, err := parseFMArguments(input, base); err == nil {
			t.Errorf("accepted %q", input)
		}
	}
	got, err := parseFMArguments("buttons=spotify,youtube footer=off cover=still", base)
	if err != nil || got.Footer != "off" || got.Cover != "still" || len(got.Buttons) != 2 {
		t.Fatalf("options=%+v err=%v", got, err)
	}
	got.Buttons[0] = "genius"
	if base.Buttons[0] != "profile" {
		t.Fatal("parser mutated saved preferences")
	}
}

func TestFMPreferencesPersistAndValidate(t *testing.T) {
	ctx := context.Background()
	file := filepath.Join(t.TempDir(), "fm.db")
	store, err := openStore(file)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.db.Close() })
	if err := store.setPreference(ctx, "caller", "mode", "oneline"); err != nil {
		t.Fatal(err)
	}
	got, err := store.fmPreferences(ctx, "caller")
	if err != nil || got.Layout != "embedtiny" {
		t.Fatalf("legacy migration=%+v err=%v", got, err)
	}
	settings := map[string]string{"layout": "embedmini", "tracks": "2", "message": "hello world", "footer": "My custom footer", "buttons": "profile,spotify", "cover": "still"}
	for key, value := range settings {
		if err := store.setFMPreference(ctx, "caller", key, value); err != nil {
			t.Fatal(err)
		}
	}
	before, err := store.fmPreferences(ctx, "caller")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.setFMPreference(ctx, "caller", "tracks", "99"); err == nil {
		t.Fatal("invalid setting saved")
	}
	store.db.Close()
	store, err = openStore(file)
	if err != nil {
		t.Fatal(err)
	}
	got, err = store.fmPreferences(ctx, "caller")
	if err != nil || !reflect.DeepEqual(got, before) || got.Footer != settings["footer"] || got.Tracks != 2 {
		t.Fatalf("persisted=%+v before=%+v err=%v", got, before, err)
	}
	other, err := store.fmPreferences(ctx, "other")
	if err != nil || !reflect.DeepEqual(other, defaultFMOptions()) {
		t.Fatalf("settings leaked to another owner: %+v %v", other, err)
	}
	if err := store.setPreference(ctx, "caller", "fm-options", "broken json"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.fmPreferences(ctx, "caller"); err == nil {
		t.Fatal("corrupt preferences ignored")
	}
}

func fmTestTrack(t *testing.T) recentTrack {
	t.Helper()
	var track recentTrack
	if err := json.Unmarshal([]byte(`{"name":"Song *title*","artist":{"#text":"Artist"},"album":{"#text":"Album"},"date":{"uts":"1700000000"},"image":[{"#text":"https://example.com/still.jpg"},{"#text":"https://example.com/animated.gif"}]}`), &track); err != nil {
		t.Fatal(err)
	}
	return track
}

func TestFMRenderingEmbedsAndLimits(t *testing.T) {
	track := fmTestTrack(t)
	for _, layout := range []string{"embedfull", "embedmini", "embedtiny", "textmini", "textfull", "oneline"} {
		t.Run(layout, func(t *testing.T) {
			options := defaultFMOptions()
			options.Layout, options.Tracks, options.Message = layout, 2, "my **message**"
			options.Footer = "Custom footer"
			options.Buttons = []string{"profile", "spotify", "applemusic", "youtube", "genius"}
			reply := renderFM("listener", []recentTrack{track, track}, options)
			if reply.content != "" || len(reply.embeds) != 1 || len(reply.components) != 1 {
				t.Fatalf("not an embed reply: %+v", reply)
			}
			embed := reply.embeds[0]
			if embed.URL != profileURL("listener") || embed.Timestamp == nil || embed.Footer == nil || embed.Footer.Text != "Custom footer" {
				t.Fatalf("missing profile/timestamp/footer: %+v", embed)
			}
			if (layout == "embedfull" || layout == "textfull") != (embed.Image != nil) {
				t.Fatalf("wrong full-size cover for %s", layout)
			}
			if (layout == "embedmini") != (embed.Thumbnail != nil) {
				t.Fatalf("wrong thumbnail for %s", layout)
			}
			last := embed.Fields[len(embed.Fields)-1]
			if last.Name != "Message" || last.Value != `my \*\*message\*\*` || embed.Fields[len(embed.Fields)-2].Name != "Previous scrobble" {
				t.Fatalf("missing previous/message: %+v", embed.Fields)
			}
			row := reply.components[0].(discord.ActionRowComponent)
			if len(row.Components) != 5 {
				t.Fatalf("buttons=%+v", row)
			}
		})
	}
	options := defaultFMOptions()
	options.Footer = "off"
	if reply := renderFM("listener", []recentTrack{track}, options); reply.embeds[0].Footer != nil {
		t.Fatal("footer not disabled")
	}
	if reply := renderFM("listener", nil, options); len(reply.embeds) != 1 {
		t.Fatal("empty history must render an embed")
	}
	track.Artist.Name = strings.Repeat("*", 2000)
	track.Name = strings.Repeat("*", 2000)
	options.Tracks, options.Layout = 2, "textmini"
	reply := renderFM(strings.Repeat("u", 256), []recentTrack{track, track}, options)
	if len([]rune(reply.embeds[0].Title)) > 256 || len([]rune(reply.embeds[0].Description)) > 4096 {
		t.Fatal("embed title/description exceeded Discord limits")
	}
	for _, field := range reply.embeds[0].Fields {
		if len([]rune(field.Value)) > 1024 {
			t.Fatal("embed field exceeded Discord limit")
		}
	}
}

func TestFMCoversAndActionLinks(t *testing.T) {
	track := fmTestTrack(t)
	if got := fmCoverURL(track, "animated"); got != "https://example.com/animated.gif" {
		t.Fatal(got)
	}
	if got := fmCoverURL(track, "still"); got != "https://example.com/still.jpg" {
		t.Fatal(got)
	}
	track.Images = track.Images[1:]
	if got := fmCoverURL(track, "still"); got != "" {
		t.Fatalf("still mode used an animated or invented URL: %s", got)
	}
	track.Artist.Name, track.Name = "A & B", "song/?#"
	for _, kind := range []string{"profile", "spotify", "applemusic", "youtube", "genius"} {
		label, link := fmActionLink(kind, "a/b", track)
		u, err := url.Parse(link)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.Fragment != "" || label == "" {
			t.Fatalf("invalid action link %s %q", kind, link)
		}
	}
}

func TestFMWithOptionsTwoTracks(t *testing.T) {
	app := testApp(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("limit") != "2" || r.URL.Query().Get("user") != "target" || r.URL.Query().Get("method") != "user.getRecentTracks" {
			t.Errorf("wrong two-track request: %s", r.URL.RawQuery)
		}
		fmt.Fprint(w, `{"recenttracks":{"track":[{"name":"New","artist":{"#text":"Artist"},"date":{"uts":"1700000001"}},{"name":"Old","artist":{"#text":"Artist"},"date":{"uts":"1700000000"}}]}}`)
	})
	ctx := context.Background()
	if err := app.store.setFMPreference(ctx, "caller", "layout", "textmini"); err != nil {
		t.Fatal(err)
	}
	reply := app.fmWithOptions(ctx, "caller", "target", "tracks=2 hello there")
	if len(reply.embeds) != 1 || !strings.Contains(reply.embeds[0].Title, "target") || len(reply.embeds[0].Fields) != 2 || !strings.Contains(reply.embeds[0].Fields[0].Value, "Old") {
		t.Fatalf("two-track reply=%+v", reply)
	}
	saved, err := app.store.fmPreferences(ctx, "caller")
	if err != nil || saved.Tracks != 1 || saved.Message != "" {
		t.Fatalf("per-call options persisted: %+v %v", saved, err)
	}
}

func TestFMWithOptionsWithoutHistory(t *testing.T) {
	app := testApp(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"recenttracks":{"track":[]}}`)
	})
	for _, argument := range []string{"", "tracks=2"} {
		reply := app.fmWithOptions(context.Background(), "caller", "target", argument)
		if len(reply.embeds) != 1 || reply.embeds[0].Title != "No listening history" {
			t.Fatalf("argument %q reply=%+v", argument, reply)
		}
	}
}

func TestFMRecentFailures(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
	}{
		{200, `{"error":17}`},
		{429, `{}`},
		{503, `{}`},
		{200, `invalid`},
	} {
		t.Run(fmt.Sprint(tc.status, tc.body), func(t *testing.T) {
			app := testApp(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			})
			if _, err := app.music.fmRecent(context.Background(), "listener", 2); err == nil {
				t.Fatal("API failure ignored")
			}
		})
	}
}
