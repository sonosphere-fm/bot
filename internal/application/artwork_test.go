package application

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestNowPlayingArtworkFallback(t *testing.T) {
	for _, scenario := range []string{"matching", "different-track", "different-artist", "offline", "unavailable", "existing-art", "historical"} {
		t.Run(scenario, func(t *testing.T) {
			lookups := 0
			app := testApp(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/user/nowplaying" {
					art, playing := "", "true"
					if scenario == "existing-art" {
						art = "https://sonosphere.fm/api/image/existing"
					}
					if scenario == "historical" {
						playing = "false"
					}
					fmt.Fprintf(w, `{"recenttracks":{"track":[{"name":"Next Levels","artist":{"#text":"King Geedorah"},"image":[{"#text":%q}],"@attr":{"nowplaying":%q}}]}}`, art, playing)
					return
				}
				lookups++
				if r.URL.Query().Get("name") != "cat" || r.URL.Query().Has("api_key") {
					t.Error("public artwork request has incorrect parameters")
				}
				if scenario == "unavailable" {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				if scenario == "offline" {
					fmt.Fprint(w, `{"nowPlaying":null}`)
					return
				}
				title, artist := "Next Levels", "King Geedorah"
				if scenario == "different-track" {
					title = "Another Song"
				}
				if scenario == "different-artist" {
					artist = "Another Artist"
				}
				fmt.Fprintf(w, `{"nowPlaying":{"title":%q,"artist":%q,"imageUrl":"https://sonosphere.fm/api/image/cover"}}`, title, artist)
			})
			// Use the mock server's scheme/host for root-relative artwork normalization.
			app.music.endpoint += "/2.0/"
			reply := app.nowPlaying(context.Background(), "cat")
			if len(reply.embeds) != 1 {
				t.Fatalf("artwork lookup prevented track response: %+v", reply)
			}
			image := reply.embeds[0].Image
			wantArt := scenario == "matching" || scenario == "existing-art"
			if (image != nil) != wantArt {
				t.Fatalf("image = %+v, want artwork %v", image, wantArt)
			}
			if scenario == "matching" && image.URL != "https://sonosphere.fm/api/image/cover" {
				t.Fatal("fallback cover not used")
			}
			if (scenario == "existing-art" || scenario == "historical") && lookups != 0 {
				t.Fatal("unnecessary artwork lookup")
			}
		})
	}
}

func TestSonosphereRelativeArtwork(t *testing.T) {
	client := newSonosphere("unused")
	got := client.imageURL("/api/image/cover")
	if got != "https://sonosphere.fm/api/image/cover" || !safeImageURL(got) {
		t.Fatalf("relative artwork not normalized: %q", got)
	}
	if got := client.imageURL(""); got != "" {
		t.Fatalf("empty artwork became %q", got)
	}
	if safeImageURL(client.imageURL("javascript:alert(1)")) {
		t.Fatal("unsafe image URL accepted")
	}
	if !strings.HasPrefix(client.imageURL("https://example.com/cover.jpg"), "https://example.com/") {
		t.Fatal("absolute artwork URL changed")
	}
}
