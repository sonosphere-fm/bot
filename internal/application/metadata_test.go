package application

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

const metadataTestMBID = "5b11f4ce-a62d-471e-81fc-a69a8278c7da"

type metadataTestTransport func(*http.Request) (*http.Response, error)

func (f metadataTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func metadataTestApp(t *testing.T, handler metadataTestTransport) *application {
	t.Helper()
	store, err := openStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.db.Close() })
	return &application{store: store, music: &sonosphere{
		endpoint: "https://sonosphere.invalid/2.0/", apiKey: "test-key",
		http: &http.Client{Transport: handler},
	}}
}

func metadataTestResponse(body string) *http.Response {
	return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func metadataTestSeed(t *testing.T, app *application, artist string, plays int) {
	t.Helper()
	for i := 0; i < plays; i++ {
		_, err := app.store.db.Exec(`INSERT INTO listens(username,listened_at,artist,album,track) VALUES(?,?,?,?,?)`,
			"cat", time.Now().Unix()-int64(i), artist, "", fmt.Sprint(i))
		if err != nil {
			t.Fatal(err)
		}
	}
}

func metadataTestDescription(reply commandReply) string {
	if len(reply.embeds) > 0 {
		return reply.embeds[0].Description
	}
	return reply.content
}

func TestMetadataArtistSourcesAndCache(t *testing.T) {
	calls, countries := 0, 0
	app := metadataTestApp(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "musicbrainz.org" {
			countries++
			if r.Header.Get("User-Agent") != metadataUserAgent || !strings.Contains(metadataUserAgent, "https://") {
				t.Error("MusicBrainz requires identified application and contact URL")
			}
			if r.URL.Path != "/ws/2/artist/"+metadataTestMBID || r.URL.Query().Get("fmt") != "json" {
				t.Errorf("unexpected MusicBrainz request: %s", r.URL)
			}
			return metadataTestResponse(`{"id":"` + metadataTestMBID + `","country":"GB"}`), nil
		}
		calls++
		if r.URL.Query().Get("method") != "artist.getInfo" || r.URL.Query().Get("artist") != "Radiohead" {
			t.Errorf("unexpected artist request: %s", r.URL)
		}
		return metadataTestResponse(`{"artist":{"mbid":"` + metadataTestMBID + `","tags":{"tag":[{"name":"Rock"},{"name":" rock "},{"name":"alternative"}]}}}`), nil
	})
	ctx := context.Background()
	genre := metadataTestDescription(app.metadataCommand(ctx, "cat", "genre", "Radiohead"))
	if !strings.Contains(genre, "rock, alternative") || !strings.Contains(genre, "Sonosphere artist.getInfo") || countries != 0 {
		t.Fatalf("genre source/deduplication: %s; country calls %d", genre, countries)
	}
	for range 2 {
		country := metadataTestDescription(app.metadataCommand(ctx, "cat", "country", "radiohead"))
		if !strings.Contains(country, "GB") || !strings.Contains(country, "MusicBrainz") {
			t.Fatal(country)
		}
	}
	if calls != 1 || countries != 1 {
		t.Fatalf("cache missed: artist=%d country=%d", calls, countries)
	}
	if app.store.preference(ctx, "metadata:artist", "radiohead") == "" {
		t.Fatal("cache not persisted in expected preference owner")
	}
}

func TestMetadataMissingAndInvalidMBID(t *testing.T) {
	for _, mbid := range []string{"", "../../not-an-id"} {
		t.Run(mbid, func(t *testing.T) {
			app := metadataTestApp(t, func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "musicbrainz.org" {
					t.Fatal("invalid or missing MBID reached MusicBrainz")
				}
				return metadataTestResponse(fmt.Sprintf(`{"artist":{"mbid":%q,"tags":{"tag":[]}}}`, mbid)), nil
			})
			reply := metadataTestDescription(app.metadataCommand(context.Background(), "cat", "country", "Unknown"))
			if !strings.Contains(strings.ToLower(reply), "unknown") && !strings.Contains(reply, "unavailable") {
				t.Fatal(reply)
			}
		})
	}
}

func TestMetadataFailuresAreNotCached(t *testing.T) {
	calls := 0
	app := metadataTestApp(t, func(r *http.Request) (*http.Response, error) {
		calls++
		return metadataTestResponse(`{"error":6,"message":"Artist not found"}`), nil
	})
	for range 2 {
		reply := app.metadataCommand(context.Background(), "cat", "genre", "Missing")
		if !strings.Contains(reply.content, "unavailable") {
			t.Fatal(reply)
		}
	}
	if calls != 2 || app.store.preference(context.Background(), "metadata:artist", "missing") != "" {
		t.Fatal("failed response was cached")
	}
}

func TestMetadataTopWeightsBoundAndImports(t *testing.T) {
	app := metadataTestApp(t, func(r *http.Request) (*http.Response, error) {
		t.Fatal("fresh cache should avoid all HTTP")
		return nil, fmt.Errorf("unexpected HTTP")
	})
	ctx := context.Background()
	for i := 0; i < metadataArtistLimit+2; i++ {
		artist := fmt.Sprintf("Artist %02d", i)
		metadataTestSeed(t, app, artist, 1)
		data := artistMetadata{Tags: []string{"rock"}, Country: "GB", TagsAt: time.Now(), CountryAt: time.Now()}
		if err := app.saveArtistMetadata(ctx, strings.ToLower(artist), data); err != nil {
			t.Fatal(err)
		}
	}
	if err := app.store.link(ctx, "owner", "cat"); err != nil {
		t.Fatal(err)
	}
	_, err := app.store.db.Exec(`INSERT INTO imported_listens(owner,listened_at,artist,album,track,duration_ms) VALUES(?,?,?,?,?,?)`,
		"owner", time.Now().Unix()-100, "Artist 00", "", "imported", 1000)
	if err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"topgenres", "topcountries"} {
		desc := metadataTestDescription(app.metadataCommand(ctx, "cat", command, "weekly"))
		if !strings.Contains(desc, "16 plays") || !strings.Contains(desc, "15/15") {
			t.Fatalf("bounded weighted aggregation should include imports: %s", desc)
		}
	}
	if reply := app.metadataCommand(ctx, "cat", "topgenres", "bogus"); !strings.Contains(reply.content, "unknown period") {
		t.Fatal(reply)
	}
}

func TestMetadataPartialAndLatestArtist(t *testing.T) {
	app := metadataTestApp(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.Query().Get("artist") == "Broken" {
			return nil, fmt.Errorf("transport failed with secret URL")
		}
		return metadataTestResponse(`{"artist":{"tags":{"tag":[{"name":"ambient"}]}}}`), nil
	})
	metadataTestSeed(t, app, "Good", 2)
	metadataTestSeed(t, app, "Broken", 1)
	desc := metadataTestDescription(app.metadataCommand(context.Background(), "cat", "topgenres", ""))
	if !strings.Contains(desc, "ambient — 2 plays") || !strings.Contains(desc, "1/2") || strings.Contains(desc, "secret") {
		t.Fatal(desc)
	}
	_, err := app.store.db.Exec(`INSERT INTO listens VALUES('cat',?,'Latest','','latest',0)`, time.Now().Unix()+1)
	if err != nil {
		t.Fatal(err)
	}
	reply := app.metadataCommand(context.Background(), "cat", "genre", "")
	if len(reply.embeds) != 1 || !strings.Contains(reply.embeds[0].Title, "Latest") {
		t.Fatalf("latest cached artist fallback: %+v", reply)
	}
}

func TestMetadataGateSpacingAndCancellation(t *testing.T) {
	gate := newMetadataRateGate()
	var starts []time.Time
	call := func() (time.Duration, error) {
		starts = append(starts, time.Now())
		return 0, nil
	}
	for range 2 {
		if err := gate.run(context.Background(), call); err != nil {
			t.Fatal(err)
		}
	}
	if starts[1].Sub(starts[0]) < time.Second {
		t.Fatalf("MusicBrainz requests too close: %s", starts[1].Sub(starts[0]))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if err := gate.run(ctx, call); err == nil || len(starts) != 2 {
		t.Fatal("deadline ignored while waiting for rate gate")
	}
	gate.token <- struct{}{}
	if err := gate.run(ctx, call); err == nil {
		t.Fatal("deadline ignored while gate occupied")
	}
	<-gate.token
}

func TestMetadataDeadlineAndStaleCache(t *testing.T) {
	app := metadataTestApp(t, func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	if err := app.saveArtistMetadata(context.Background(), "old", artistMetadata{
		Tags: []string{"stale"}, TagsAt: time.Now().Add(-2 * metadataCacheTTL),
	}); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	reply := app.metadataCommand(ctx, "cat", "genre", "Old")
	if !strings.Contains(reply.content, "unavailable") || time.Since(start) > time.Second {
		t.Fatalf("deadline/stale cache handling: %+v", reply)
	}
}

func TestMetadataCountryUnknownAndRetry(t *testing.T) {
	calls := 0
	app := metadataTestApp(t, func(r *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return nil, fmt.Errorf("temporary failure")
		}
		return metadataTestResponse(`{"id":"` + metadataTestMBID + `"}`), nil
	})
	ctx := context.Background()
	if err := app.saveArtistMetadata(ctx, "test", artistMetadata{MBID: metadataTestMBID, TagsAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := app.loadArtistMetadata(ctx, "Test", true); err == nil {
		t.Fatal("transport failure was hidden")
	}
	for range 2 {
		data, err := app.loadArtistMetadata(ctx, "Test", true)
		if err != nil || data.Country != "" || data.CountryAt.IsZero() {
			t.Fatalf("unknown country should be cached without inference: %+v %v", data, err)
		}
	}
	if calls != 2 {
		t.Fatalf("country failure must retry, successful empty country must cache: %d calls", calls)
	}
}
