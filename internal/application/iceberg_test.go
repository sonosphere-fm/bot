package application

import (
	"bytes"
	"context"
	"fmt"
	"image/png"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func icebergSave(t *testing.T, app *application, username, artist string, timestamp int64, count int) {
	t.Helper()
	items := make([]listen, count)
	for i := range items {
		items[i].Timestamp = timestamp + int64(i)
		items[i].Metadata.Artist = artist
		items[i].Metadata.Track = fmt.Sprintf("Iceberg track %d", i)
	}
	if err := app.store.saveListens(context.Background(), username, items); err != nil {
		t.Fatal(err)
	}
}

func TestIcebergOptions(t *testing.T) {
	for _, tc := range []struct {
		argument string
		size     int
		period   string
	}{
		{"", 25, "all time"},
		{"weekly 10", 10, "weekly"},
		{"size=50 monthly", 50, "monthly"},
		{"1 alltime", 1, "all time"},
		{"Nov 2023 size=15", 15, "nov 2023"},
		{"2023", 25, "2023"},
		{"2023 20", 20, "2023"},
	} {
		size, period, err := icebergOptions(tc.argument)
		if err != nil || size != tc.size || period.label != tc.period {
			t.Errorf("options %q: %d %+v %v", tc.argument, size, period, err)
		}
	}
	for _, argument := range []string{
		"0", "-1", "51", "size=0", "size=2023", "size=bad", "size=", "10 20",
		"size=5 10", "999999999999999999999", "3x3", "weekly monthly", "junk",
	} {
		reply := (&application{}).iceberg(context.Background(), "cat", argument)
		if reply.content == "" || len(reply.files) != 0 {
			t.Errorf("invalid option %q accepted: %+v", argument, reply)
		}
	}
}

func TestIcebergListenerStats(t *testing.T) {
	responses := map[string]string{
		"string":    `{"artist":{"stats":{"listeners":"1234567"}}}`,
		"number":    `{"artist":{"stats":{"listeners":123}}}`,
		"zero":      `{"artist":{"stats":{"listeners":"0"}}}`,
		"maximum":   `{"artist":{"stats":{"listeners":"18446744073709551615"}}}`,
		"missing":   `{"artist":{"stats":{"playcount":"10000000"}}}`,
		"null":      `{"artist":{"stats":{"listeners":null}}}`,
		"empty":     `{"artist":{"stats":{"listeners":""}}}`,
		"negative":  `{"artist":{"stats":{"listeners":-1}}}`,
		"fraction":  `{"artist":{"stats":{"listeners":1.5}}}`,
		"overflow":  `{"artist":{"stats":{"listeners":"18446744073709551616"}}}`,
		"bad value": `{"artist":{"stats":{"listeners":"unknown"}}}`,
		"error":     `{"error":6,"artist":{"stats":{"listeners":"9000000"}}}`,
		"bad json":  `{`,
	}
	app := testApp(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("method") != "artist.getInfo" || q.Get("format") != "json" || q.Get("api_key") != "test-api-key" {
			t.Errorf("unexpected API parameters: %v", q)
		}
		if q.Get("artist") == "http failure" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		fmt.Fprint(w, responses[q.Get("artist")])
	})
	want := map[string]uint64{"string": 1234567, "number": 123, "zero": 0, "maximum": ^uint64(0)}
	for _, name := range []string{
		"string", "number", "zero", "maximum", "missing", "null", "empty", "negative",
		"fraction", "overflow", "bad value", "error", "bad json", "http failure",
	} {
		value, known := app.music.icebergListeners(context.Background(), name)
		expected, ok := want[name]
		if known != ok || (known && value != expected) {
			t.Errorf("%s: (%d, %t), want (%d, %t)", name, value, known, expected, ok)
		}
	}
}

func TestIcebergSelectionRankingAndPNG(t *testing.T) {
	var requested sync.Map
	app := testApp(t, func(w http.ResponseWriter, r *http.Request) {
		name := r.URL.Query().Get("artist")
		requested.Store(name, true)
		switch name {
		case "Most played":
			fmt.Fprint(w, `{"artist":{"stats":{"listeners":"12"}}}`)
		case "Popular & artist":
			fmt.Fprint(w, `{"artist":{"stats":{"listeners":"2000000"}}}`)
		case "Unknown":
			fmt.Fprint(w, `{"artist":{}}`)
		default:
			t.Errorf("unexpected selected artist: %s", name)
		}
	})
	const start = int64(1698796800) // November 2023 UTC.
	icebergSave(t, app, "cat", "Most played", start, 5)
	icebergSave(t, app, "cat", "Popular & artist", start, 3)
	icebergSave(t, app, "cat", "Unknown", start, 2)
	icebergSave(t, app, "cat", "Excluded", start, 1)
	icebergSave(t, app, "cat", "Before", start-1, 1)
	icebergSave(t, app, "cat", "After", start+30*86400, 1)
	icebergSave(t, app, "cat", " ", start, 9)
	icebergSave(t, app, "other", "Wrong user", start, 10)
	_, period, _ := icebergOptions("Nov 2023")
	entries, err := app.artistChartEntries(context.Background(), "cat", period, 3)
	if err != nil {
		t.Fatal(err)
	}
	artists := app.icebergFetch(context.Background(), entries)
	if len(artists) != 3 || artists[0].name != "Popular & artist" || artists[1].name != "Most played" ||
		artists[2].name != "Unknown" || artists[2].known || artists[1].plays != 5 {
		t.Fatalf("popularity ranking used plays or guessed missing counts: %+v", artists)
	}
	reply := app.iceberg(context.Background(), "cat", "Nov 2023 size=3")
	if len(reply.files) != 1 || reply.files[0].name != "iceberg.png" ||
		!strings.Contains(reply.content, "cat —") {
		t.Fatalf("unexpected reply: %+v", reply)
	}
	img, err := png.Decode(bytes.NewReader(reply.files[0].data))
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds().Dx() != 1000 || img.Bounds().Dy() < 500 {
		t.Fatalf("invalid image size: %v", img.Bounds())
	}
	// Check that the existing font path drew white text in the image header.
	white := 0
	for y := 15; y < 33; y++ {
		for x := 24; x < 400; x++ {
			r, g, b, _ := img.At(x, y).RGBA()
			if r == 65535 && g == 65535 && b == 65535 {
				white++
			}
		}
	}
	if white == 0 {
		t.Fatal("header labels not drawn")
	}
	count := 0
	requested.Range(func(_, _ any) bool { count++; return true })
	if count != 3 {
		t.Fatalf("requested %d artists, want 3", count)
	}
	if empty := app.iceberg(context.Background(), "cat", "2022"); len(empty.files) != 0 || !strings.Contains(empty.content, "/update") {
		t.Fatalf("empty period: %+v", empty)
	}
}

func TestIcebergTierBoundaries(t *testing.T) {
	for _, tc := range []struct {
		listeners uint64
		tier      int
	}{
		{0, 4}, {999, 4}, {1000, 3}, {9999, 3}, {10000, 2},
		{99999, 2}, {100000, 1}, {999999, 1}, {1000000, 0}, {^uint64(0), 0},
	} {
		if tier := icebergTier(icebergArtist{listeners: tc.listeners, known: true}); tier != tc.tier {
			t.Errorf("%d listeners: tier %d, want %d", tc.listeners, tier, tc.tier)
		}
	}
	if icebergTier(icebergArtist{}) != 5 {
		t.Fatal("missing count treated as zero")
	}
}

func TestIcebergBoundedFetchAndCancellation(t *testing.T) {
	var active, peak atomic.Int32
	app := testApp(t, func(w http.ResponseWriter, r *http.Request) {
		n := active.Add(1)
		defer active.Add(-1)
		for old := peak.Load(); n > old && !peak.CompareAndSwap(old, n); old = peak.Load() {
		}
		<-r.Context().Done()
	})
	entries := make([]chartEntry, 8)
	for i := range entries {
		entries[i].artist = fmt.Sprintf("Artist %d", i)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1200*time.Millisecond)
	defer cancel()
	start := time.Now()
	artists := app.icebergFetch(ctx, entries)
	if time.Since(start) > 3*time.Second || peak.Load() < 2 || peak.Load() > icebergWorkers {
		t.Fatalf("fetch not bounded: elapsed=%v peak=%d", time.Since(start), peak.Load())
	}
	for _, artist := range artists {
		if artist.known || icebergTier(artist) != 5 {
			t.Fatalf("failed lookup given a popularity: %+v", artist)
		}
	}
	icebergSave(t, app, "cat", "Artist", 1700000000, 1)
	reply := app.iceberg(ctx, "cat", "alltime")
	if len(reply.files) != 0 || reply.content == "" {
		t.Fatalf("canceled command returned image: %+v", reply)
	}
}

func TestIcebergPerCallDeadlineProducesUnavailablePNG(t *testing.T) {
	app := testApp(t, func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	icebergSave(t, app, "cat", "Slow artist", 1700000000, 1)
	start := time.Now()
	reply := app.iceberg(context.Background(), "cat", "alltime 1")
	if time.Since(start) > icebergCallLimit+2*time.Second || len(reply.files) != 1 ||
		!strings.Contains(reply.content, "cat —") {
		t.Fatalf("lookup deadline failed: elapsed=%v reply=%s", time.Since(start), reply.content)
	}
}
