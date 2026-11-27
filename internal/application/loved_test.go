package application

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestLovedLivePagination(t *testing.T) {
	for _, argument := range []string{"", " 2 "} {
		t.Run(argument, func(t *testing.T) {
			page := strings.TrimSpace(argument)
			if page == "" {
				page = "1"
			}
			calls := 0
			app := testApp(t, func(w http.ResponseWriter, r *http.Request) {
				calls++
				q := r.URL.Query()
				if q.Get("method") != "user.getLovedTracks" || q.Get("user") != "cat & dog" || q.Get("page") != page || q.Get("limit") != "10" || q.Get("api_key") != "test-api-key" || q.Get("format") != "json" {
					t.Errorf("unexpected query: %v", q)
				}
				fmt.Fprint(w, `{"lovedtracks":{"track":[{"name":"Track","url":"https://sonosphere.fm/track/123","artist":{"name":"Artist","url":"https://sonosphere.fm/artist/456"}},{"name":"Other / Song","artist":{"#text":"Other Artist"}}],"@attr":{"page":"`+page+`","totalPages":"3","total":"22"}}}`)
			})
			// No database is available: this command must never read the history cache.
			app.store = nil
			reply := app.loved(context.Background(), "cat & dog", argument)
			if calls != 1 || len(reply.embeds) != 1 {
				t.Fatalf("calls=%d reply=%+v", calls, reply)
			}
			embed := reply.embeds[0]
			for _, text := range []string{"[Artist](<https://sonosphere.fm/artist/456>)", "[Track](<https://sonosphere.fm/track/123>)", "https://www.last.fm/music/Other%20Artist/_/Other%20%2F%20Song"} {
				if !strings.Contains(embed.Description, text) {
					t.Errorf("missing %q in %s", text, embed.Description)
				}
			}
			if embed.Footer == nil || embed.Footer.Text != "Page "+page+" of 3 • 22 loved tracks" || strings.Contains(embed.Footer.Text, "cache") {
				t.Fatalf("unexpected footer: %+v", embed.Footer)
			}
		})
	}
}

func TestLovedInvalidPage(t *testing.T) {
	app := &application{}
	for _, argument := range []string{"0", "-1", "two", "1.5", "2 extra", "99999999999999999999999"} {
		if reply := app.loved(context.Background(), "cat", argument); !strings.Contains(reply.content, "positive page number") {
			t.Errorf("%q: %+v", argument, reply)
		}
	}
}

func TestLovedErrorsAndEmptyPages(t *testing.T) {
	tests := []struct {
		name, body, argument, want string
		status                     int
	}{
		{"empty", `{"lovedtracks":{"track":[],"@attr":{"total":"0","totalPages":"0"}}}`, "", "No loved tracks found", 200},
		{"past end", `{"lovedtracks":{"track":[],"@attr":{"totalPages":"2"}}}`, "3", "from 1 to 2", 200},
		{"empty page", `{"lovedtracks":{"track":[]}}`, "2", "first page", 200},
		{"missing user", `{"error":6,"message":"not found"}`, "", "couldn't find that", 200},
		{"private", `{"error":17}`, "", "loved tracks are private", 200},
		{"rate limited", `{"error":29}`, "", "rate-limiting", 200},
		{"http rate limited", `{}`, "", "rate-limiting", 429},
		{"http failure", `{}`, "", "unavailable", 503},
		{"invalid json", `broken`, "", "unavailable", 200},
		{"missing payload", `{}`, "", "unavailable", 200},
		{"null payload", `{"lovedtracks":null}`, "", "unavailable", 200},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app := testApp(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.status)
				fmt.Fprint(w, tt.body)
			})
			reply := app.loved(context.Background(), "cat", tt.argument)
			if len(reply.embeds) != 0 || !strings.Contains(reply.content, tt.want) {
				t.Fatalf("reply=%+v, want %q", reply, tt.want)
			}
		})
	}
}

func TestLovedLinkEscaping(t *testing.T) {
	got := lovedLink("[Song]\n*Title*", "https://sonosphere.fm/track/a(b)", "https://www.last.fm/music/Artist/_/Song")
	if strings.Contains(got, "\n") || !strings.Contains(got, `\[Song\]`) || !strings.Contains(got, "a%28b%29") {
		t.Fatalf("unsafe Markdown: %s", got)
	}
	got = lovedLink("Song", "javascript:alert(1)", "https://www.last.fm/music/Artist/_/Song")
	if strings.Contains(got, "javascript:") || !strings.Contains(got, "last.fm/music") {
		t.Fatalf("unsafe URL: %s", got)
	}
}
