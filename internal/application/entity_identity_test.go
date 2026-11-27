package application

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func entityTestApp(t *testing.T) *application {
	t.Helper()
	store, err := openStore(filepath.Join(t.TempDir(), "entities.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.db.Close() })
	return &application{store: store}
}

func entitySeed(t *testing.T, a *application, username, artist, album, track string, timestamp int64) {
	t.Helper()
	_, err := a.store.db.Exec(`INSERT INTO listens(username,listened_at,artist,album,track,duration_ms) VALUES(?,?,?,?,?,?)`, username, timestamp, artist, album, track, 60000)
	if err != nil {
		t.Fatal(err)
	}
}

func entityDescription(t *testing.T, r commandReply) string {
	t.Helper()
	if len(r.embeds) != 1 {
		t.Fatalf("expected an embed, got %+v", r)
	}
	return r.embeds[0].Description
}

func TestEntityArtistTitleCollisions(t *testing.T) {
	a := entityTestApp(t)
	ctx := context.Background()
	entitySeed(t, a, "cat", "First", "Shared", "Same", 1700000000)
	entitySeed(t, a, "cat", "Second", "Shared", "Same", 1700000001)
	entitySeed(t, a, "cat", "First", "Other", "Same", 1700000002)
	entitySeed(t, a, "other-user", "First", "Shared", "Same", 1700000003)
	for _, command := range []string{"album", "track", "albumtracks"} {
		title := "Shared"
		if command == "track" {
			title = "Same"
		}
		r := a.libraryEntity(ctx, "cat", command, title)
		if !strings.Contains(r.content, "multiple artists") {
			t.Errorf("%s merged artists: %+v", command, r)
		}
	}
	for _, tc := range []struct{ command, argument, count string }{
		{"album", "first | shared", "1 cached plays"},
		{"trackdetails", "FIRST | SAME", "2 cached plays"},
		{"albumtracks", "First | Shared", "1 cached plays"},
		{"artisttracks", "First", "2 cached plays"},
		{"artistalbums", "Second", "1 cached plays"},
	} {
		description := entityDescription(t, a.libraryEntity(ctx, "cat", tc.command, tc.argument))
		if !strings.Contains(description, tc.count) {
			t.Errorf("%s: %s", tc.command, description)
		}
	}
}

func TestEntityPeriodBoundariesAndIdentity(t *testing.T) {
	a := entityTestApp(t)
	ctx := context.Background()
	start := time.Date(2024, 2, 1, 0, 0, 0, 0, time.UTC).Unix()
	end := time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC).Unix()
	for _, timestamp := range []int64{start - 1, start, end - 1, end} {
		entitySeed(t, a, "cat", "First", "Shared", "Same", timestamp)
	}
	// The collision exists only outside the requested period; still require
	// qualification rather than changing identity with the requested window.
	entitySeed(t, a, "cat", "Second", "Shared", "Same", start-2)
	for _, tc := range []struct{ command, argument string }{
		{"artist", "First | 2024-02"},
		{"album", "First | Shared | 2024-02"},
		{"track", "First | Same | 2024-02"},
		{"artisttracks", "First | 2024-02"},
		{"artistalbums", "First | 2024-02"},
		{"albumtracks", "First | Shared | 2024-02"},
	} {
		r := a.libraryEntity(ctx, "cat", tc.command, tc.argument)
		description := entityDescription(t, r)
		if !strings.Contains(description, "2 cached plays") || !strings.Contains(r.embeds[0].Title, "2024-02") {
			t.Errorf("%s ignored period: %+v", tc.command, r)
		}
		if tc.command == "album" && (!strings.Contains(description, fmt.Sprintf("<t:%d:f>", start)) || !strings.Contains(description, fmt.Sprintf("<t:%d:f>", end-1))) {
			t.Errorf("wrong period dates: %s", description)
		}
	}
	if r := a.libraryEntity(ctx, "cat", "album", "Shared | 2024-02"); !strings.Contains(r.content, "multiple artists") {
		t.Fatalf("period silently selected an artist: %+v", r)
	}
	for _, argument := range []string{"First | Shared | invalid", "First | Shared | 2023-01"} {
		if r := a.libraryEntity(ctx, "cat", "album", argument); len(r.embeds) != 0 || r.content == "" {
			t.Errorf("expected period/empty result: %+v", r)
		}
	}
}

func TestEntityCurrentTrackDefaults(t *testing.T) {
	a := testApp(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"recenttracks":{"track":[{"name":"Live track","artist":{"#text":"Live artist"},"album":{"#text":"Live album"},"@attr":{"nowplaying":"true"}}]}}`)
	})
	ctx := context.Background()
	entitySeed(t, a, "cat", "Live artist", "Live album", "Live track", 1700000000)
	entitySeed(t, a, "cat", "Cached artist", "Cached album", "Cached track", 1700000100)
	entitySeed(t, a, "cat", "Collision", "Live album", "Live track", 1700000200)
	for _, command := range []string{"artist", "album", "trackdetails", "artisttracks", "artistalbums", "albumtracks"} {
		r := a.libraryEntity(ctx, "cat", command, "")
		description := entityDescription(t, r)
		if !strings.Contains(r.embeds[0].Title, "Live artist") || !strings.Contains(description, "1 cached plays") {
			t.Errorf("%s did not default to the qualified current track: %+v", command, r)
		}
	}
}

func TestEntityCurrentTrackMissingMetadata(t *testing.T) {
	a := testApp(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"recenttracks":{"track":[{"name":"Live track","artist":{"#text":"Live artist"},"album":{"#text":""}}]}}`)
	})
	entitySeed(t, a, "cat", "Cached", "Cached album", "Cached track", 1700000000)
	r := a.libraryEntity(context.Background(), "cat", "albumtracks", "")
	if !strings.Contains(r.content, "metadata") {
		t.Fatalf("silently used cached album: %+v", r)
	}
}

func TestEntityHistoryIntegrationAndTypedOptions(t *testing.T) {
	a := entityTestApp(t)
	ctx := context.Background()
	entitySeed(t, a, "cat", "Artist", "Album", "Track", 1700000000)
	entitySeed(t, a, "cat", "Other", "Track", "Album", 1700000001)
	for _, tc := range []struct{ command, argument string }{
		{"artistplays", "Artist"},
		{"albumplays", "Artist | Album"},
		{"trackplays", "Artist | Track"},
		{"discoverydate", "Artist | Album"},
		{"lastlistened", "Artist | Track"},
	} {
		description := entityDescription(t, a.entityHistoryResolved(ctx, "cat", tc.command, tc.argument))
		if !strings.Contains(description, "1 cached plays") || !strings.Contains(description, "cached listen in period") {
			t.Errorf("incorrect resolved history: %s", description)
		}
	}
	entitySeed(t, a, "cat", "Artist", "Track", "Track", 1700000002)
	if r := a.entityHistoryResolved(ctx, "cat", "lastlistened", "Artist | Track"); !strings.Contains(r.content, "No unique") {
		t.Fatalf("merged entity kinds: %+v", r)
	}
	r := a.libraryEntityRequest(ctx, "cat", "", entityRequest{Kind: entityTrack, Artist: "Artist", Name: "Track", Period: "2023"})
	if description := entityDescription(t, r); !strings.Contains(description, "2 cached plays") {
		t.Fatalf("typed kind not honored: %s", description)
	}
	if r := a.libraryEntityRequest(ctx, "cat", "", entityRequest{Kind: "unsafe SQL", Name: "Track"}); r.content != "Choose artist, album or track." {
		t.Fatalf("invalid kind accepted: %+v", r)
	}
}

func TestEntityRandomAndUnqualifiedUniqueTitles(t *testing.T) {
	a := entityTestApp(t)
	ctx := context.Background()
	entitySeed(t, a, "cat", "First", "Unique", "Unique track", 1700000000)
	entitySeed(t, a, "cat", "Second", "Old album", "Old track", 1500000000)
	for _, req := range []entityRequest{
		{Kind: entityAlbum, Name: "Unique", Period: "2023"},
		{Kind: entityAlbum, Random: true, Period: "2023"},
		{Kind: entityTrack, Random: true, Period: "2023"},
		{Kind: entityArtist, Random: true, Period: "2023"},
	} {
		r := a.libraryEntityRequest(ctx, "cat", "", req)
		if description := entityDescription(t, r); !strings.Contains(description, "1 cached plays") || !strings.Contains(r.embeds[0].Title, "First") {
			t.Errorf("random/unique selection ignored identity or period: %+v", r)
		}
	}
	if r := a.libraryEntity(ctx, "cat", "album", "Unique | 2023"); len(r.embeds) != 1 {
		t.Fatalf("bare unique title with period failed: %+v", r)
	}
	if r := a.libraryEntity(ctx, "cat", "album", "random | 2024"); !strings.Contains(r.content, "for that period") {
		t.Fatalf("random ignored empty period: %+v", r)
	}
	if r := a.libraryEntity(ctx, "cat", "album", ""); !strings.Contains(r.content, "current-track lookup is unavailable") {
		t.Fatalf("missing API silently defaulted to cache: %+v", r)
	}
}
