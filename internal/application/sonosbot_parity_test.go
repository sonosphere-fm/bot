package application

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/disgoorg/disgo/discord"
)

func TestNaturalEntityPairs(t *testing.T) {
	for _, input := range []string{"Artist - Title", "Artist — Title", "Artist – Title", "Artist | Title"} {
		req, err := parseEntityRequest(entityAlbum, input)
		if err != nil || req.Artist != "Artist" || req.Name != "Title" {
			t.Fatalf("%s: %+v %v", input, req, err)
		}
	}
}

func TestLoveSearchUsesSharedClientCache(t *testing.T) {
	searches, writes := 0, 0
	a := testApp(t, func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		switch r.Form.Get("method") {
		case "track.search":
			searches++
			fmt.Fprint(w, `{"results":{"trackmatches":{"track":[{"name":"Bad","artist":"Michael Jackson"}]}}}`)
		case "track.love":
			writes++
			if r.Form.Get("artist") != "Michael Jackson" || r.Form.Get("track") != "Bad" {
				t.Errorf("wrong search resolution: %v", r.Form)
			}
			fmt.Fprint(w, `{}`)
		}
	})
	a.music.secret = "secret"
	ctx := context.Background()
	if err := a.store.setPreference(ctx, "123", "session", "session"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if reply := a.execute(ctx, "123", "love", "bad"); !strings.Contains(reply.content, "confirmed") {
			t.Fatal(reply.content)
		}
	}
	if searches != 1 || writes != 2 {
		t.Fatalf("searches=%d writes=%d", searches, writes)
	}
}

func TestChartArtworkBulkLookupKeepsRankAndIdentity(t *testing.T) {
	a := mergedTestApp(t)
	entries := []chartEntry{{artist: "Imported artist", name: "Imported album"}, {artist: "API artist", name: "API album"}}
	// Point both frameworks at a test API with artwork but deliberately different ranks.
	server := testApp(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"topalbums":{"album":[{"name":"API album","artist":{"name":"API artist"},"image":[{"#text":"https://example.com/cover","size":"extralarge"}]}]}}`)
	})
	a.music.endpoint, a.music.http = server.music.endpoint, server.music.http
	a.populateChartArtwork(context.Background(), "cat", entries, false)
	if entries[0].artist != "Imported artist" || entries[0].cover != "" || entries[1].cover != "https://example.com/cover" {
		t.Fatalf("artwork changed identity/order: %+v", entries)
	}
	if compactChartHeight(5, 5, 6) != 2 {
		t.Fatal("chart did not remove unused rows")
	}
}

func TestCommandRegistrationContexts(t *testing.T) {
	for _, command := range slashCommands() {
		slash := command.(discord.SlashCommandCreate)
		switch slash.Name {
		case "prefix", "refreshmembers":
			if len(slash.Contexts) != 1 || slash.Contexts[0] != discord.InteractionContextTypeGuild || len(slash.IntegrationTypes) != 1 {
				t.Fatalf("server command registered in private contexts: %s", slash.Name)
			}
		case "fm":
			if len(slash.Contexts) != 3 || len(slash.IntegrationTypes) != 2 {
				t.Fatal("personal command missing user-install/private contexts")
			}
		}
	}
}
