package application

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestLrcRedLyrics(t *testing.T) {
	app := testApp(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") != "SonoBot/1.0 (https://sonosphere.fm; operator@example.com)" {
			t.Error("missing required identification")
		}
		switch r.URL.Path {
		case "/search.json":
			fmt.Fprint(w, `{"hits":[{"isrc":"GBAYE9200070","title":"Creep","artist":"Radiohead"}]}`)
		case "/s/GBAYE9200070.ttml":
			fmt.Fprint(w, `<tt xmlns="http://www.w3.org/ns/ttml"><body><div><p><span>First </span><span>line</span></p><p>Second line</p></div></body></tt>`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	})
	app.music.lyricsEndpoint = app.music.endpoint
	app.music.lyricsIdentity = "SonoBot/1.0 (https://sonosphere.fm; operator@example.com)"
	reply := app.lyrics(context.Background(), "cat", "Radiohead | Creep")
	if len(reply.embeds) != 1 || reply.embeds[0].Description != "First line\nSecond line" {
		t.Fatalf("unexpected lyrics %+v", reply)
	}
	if !strings.Contains(reply.content, "https://lrc.red/s/GBAYE9200070") || !strings.Contains(reply.embeds[0].Footer.Text, "lrc.red") {
		t.Fatal("missing linked credit")
	}
	app.music.lyricsIdentity = ""
	if reply := app.lyrics(context.Background(), "cat", "Radiohead | Creep"); !strings.Contains(reply.content, "CONTACT_EMAIL") {
		t.Fatal("unidentified API usage permitted")
	}
}
