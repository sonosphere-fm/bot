package application

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func artistChartTestApp(t *testing.T, handler http.HandlerFunc) *application {
	t.Helper()
	app := testApp(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("unexpected request to unused API server")
	})
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	app.music.endpoint = server.URL
	app.music.http = server.Client()
	app.music.http.Transport = localTestTransport{base: app.music.http.Transport, origin: server.URL}
	return app
}

func artistChartSave(t *testing.T, app *application, username, artist string, timestamp int64, count int) {
	t.Helper()
	items := make([]listen, count)
	for i := range items {
		items[i].Timestamp = timestamp + int64(i)
		items[i].Metadata.Artist = artist
		items[i].Metadata.Track = fmt.Sprintf("Track %d", i)
	}
	if err := app.store.saveListens(context.Background(), username, items); err != nil {
		t.Fatal(err)
	}
}

func TestArtistChartOptions(t *testing.T) {
	for _, argument := range []string{
		"0x3", "-1x2", "31x1", "1x31", "16x16", "226x1", "9223372036854775807x2",
		"99999999999999999999x1", "3x3 4x4", "3xx3", "x3", "3x", "weekly monthly", "3x3 junk weekly",
	} {
		// Invalid options must fail before touching storage or the API.
		reply := (&application{}).artistChart(context.Background(), "cat", argument)
		if len(reply.files) != 0 || reply.content == "" {
			t.Errorf("invalid argument %q accepted: %+v", argument, reply)
		}
	}
	for _, tc := range []struct {
		argument string
		w, h     int
		label    string
	}{
		{"", 3, 3, "weekly"},
		{"15X15 alltime", 15, 15, "all time"},
		{"30x7 monthly", 30, 7, "monthly"},
		{"Nov 2023 3x1", 3, 1, "nov 2023"},
	} {
		w, h, period, err := artistChartOptions(tc.argument)
		if err != nil || w != tc.w || h != tc.h || period.label != tc.label {
			t.Errorf("options %q = %dx%d %+v, %v", tc.argument, w, h, period, err)
		}
	}
}

func TestArtistChartEffectiveHistoryRanking(t *testing.T) {
	app := testApp(t, func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected network request") })
	ctx := context.Background()
	const start = int64(1698796800) // November 2023, UTC.
	artistChartSave(t, app, "cat", "Beta", start, 2)
	artistChartSave(t, app, "cat", "Alpha", start, 2)
	artistChartSave(t, app, "cat", "Imported", start, 1)
	artistChartSave(t, app, "cat", "Before", start-1, 1)
	artistChartSave(t, app, "cat", "After", start+30*86400, 1)
	artistChartSave(t, app, "cat", " ", start, 4)
	artistChartSave(t, app, "other", "Wrong user", start, 10)
	if err := app.store.link(ctx, "123", "cat"); err != nil {
		t.Fatal(err)
	}
	// One duplicate of a native listen plus three unique imported plays.
	_, err := app.store.db.Exec(`INSERT INTO imported_listens(owner,listened_at,artist,album,track,duration_ms)
		VALUES('123',?,'Imported','','Track 0',0),('123',?,'Imported','','Extra 1',0),
		('123',?,'Imported','','Extra 2',0),('123',?,'Imported','','Extra 3',0)`, start, start+1, start+2, start+3)
	if err != nil {
		t.Fatal(err)
	}
	_, _, period, err := artistChartOptions("Nov 2023")
	if err != nil {
		t.Fatal(err)
	}
	entries, err := app.artistChartEntries(ctx, "cat", period, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 || entries[0].artist != "Imported" || entries[0].plays != 4 ||
		entries[1].artist != "Alpha" || entries[2].artist != "Beta" {
		t.Fatalf("unexpected ranking: %+v", entries)
	}
	entries, err = app.artistChartEntries(ctx, "cat", period, 1)
	if err != nil || len(entries) != 1 || entries[0].artist != "Imported" {
		t.Fatalf("limit not applied: %+v, %v", entries, err)
	}
	reply := app.artistChart(ctx, "cat", "1x1 2022")
	if len(reply.files) != 0 || !strings.Contains(reply.content, "/update") {
		t.Fatalf("empty period: %+v", reply)
	}
}

func TestArtistChartRenderingAndUnavailableArtwork(t *testing.T) {
	var requested sync.Map
	var imageRequests atomic.Int32
	data := coverBytes(t, "png")
	app := artistChartTestApp(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/cover" {
			imageRequests.Add(1)
			w.Write(data)
			return
		}
		if r.URL.Path == "/broken" {
			imageRequests.Add(1)
			w.Write([]byte("not an image"))
			return
		}
		q := r.URL.Query()
		if q.Get("method") != "artist.getInfo" || q.Get("api_key") != "test-api-key" || q.Get("format") != "json" {
			t.Errorf("unexpected API parameters: %v", q)
		}
		artist := q.Get("artist")
		requested.Store(artist, true)
		switch artist {
		case "A & Artist":
			// Prefer the last safe image, resolving relative artwork URLs.
			fmt.Fprint(w, `{"artist":{"image":[{"#text":"/broken"},{"#text":"/cover"},{"#text":"http://unsafe.invalid/image"}]}}`)
		case "B broken":
			fmt.Fprint(w, `{"artist":{"image":[{"#text":"/broken"}]}}`)
		case "C missing":
			fmt.Fprint(w, `{"artist":{"image":[{"#text":""}]}}`)
		case "D API error":
			fmt.Fprint(w, `{"error":6,"artist":{"image":[{"#text":"/cover"}]}}`)
		case "E bad JSON":
			fmt.Fprint(w, `{`)
		default:
			t.Errorf("unexpected artist %q", artist)
		}
	})
	for _, artist := range []string{"A & Artist", "B broken", "C missing", "D API error", "E bad JSON"} {
		artistChartSave(t, app, "cat", artist, 1700000000, 1)
	}
	reply := app.artistChart(context.Background(), "cat", "3X2 Nov 2023")
	if len(reply.files) != 1 || reply.files[0].name != "artist-chart.png" ||
		!strings.Contains(reply.content, "cat —") {
		t.Fatalf("unexpected reply: %+v", reply)
	}
	img, err := png.Decode(bytes.NewReader(reply.files[0].data))
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds() != image.Rect(0, 0, 900, 600) {
		t.Fatalf("PNG dimensions: %v", img.Bounds())
	}
	r, g, _, alpha := img.At(40, 40).RGBA()
	if r <= g || alpha != 65535 {
		t.Fatal("artist artwork was not rendered")
	}
	if got := color.RGBAModel.Convert(img.At(340, 40)).(color.RGBA); got.R < 40 || got.R >= 100 || got.B < 70 {
		t.Fatalf("missing artwork background: %v", got)
	}
	if got := color.RGBAModel.Convert(img.At(740, 340)); got != (color.RGBA{18, 18, 24, 255}) {
		t.Fatalf("unused cell background: %v", got)
	}
	labelPixels := 0
	for y := 240; y < 290; y++ {
		for x := 306; x < 590; x++ {
			if color.RGBAModel.Convert(img.At(x, y)) == (color.RGBA{255, 255, 255, 255}) {
				labelPixels++
			}
		}
	}
	if labelPixels == 0 {
		t.Fatal("missing artwork label was not drawn")
	}
	if imageRequests.Load() != 2 {
		t.Fatalf("image requests = %d, want 2", imageRequests.Load())
	}
	count := 0
	requested.Range(func(_, _ any) bool { count++; return true })
	if count != 5 {
		t.Fatalf("artist lookups = %d, want 5", count)
	}
}

func TestArtistChartBoundedWorkers(t *testing.T) {
	data := coverBytes(t, "jpeg")
	var current, peak, images atomic.Int32
	app := artistChartTestApp(t, func(w http.ResponseWriter, r *http.Request) {
		n := current.Add(1)
		defer current.Add(-1)
		for old := peak.Load(); n > old && !peak.CompareAndSwap(old, n); old = peak.Load() {
		}
		if r.URL.Query().Get("method") == "artist.getInfo" {
			json.NewEncoder(w).Encode(map[string]any{"artist": map[string]any{"image": []map[string]string{{"#text": "/cover?artist=" + url.QueryEscape(r.URL.Query().Get("artist"))}}}})
			return
		}
		images.Add(1)
		select {
		case <-time.After(1100 * time.Millisecond):
			w.Write(data)
		case <-r.Context().Done():
		}
	})
	for i := 0; i < 6; i++ {
		artistChartSave(t, app, "cat", fmt.Sprintf("Artist %d", i), 1700000000, 1)
	}
	reply := app.artistChart(context.Background(), "cat", "3x2 alltime")
	if len(reply.files) != 1 || images.Load() != 6 {
		t.Fatalf("workers failed: %s; images=%d", reply.content, images.Load())
	}
	if peak.Load() < 2 || peak.Load() > 4 {
		t.Fatalf("concurrent requests = %d, want 2–4", peak.Load())
	}
}

func TestArtistChartCancellation(t *testing.T) {
	started := make(chan struct{})
	app := artistChartTestApp(t, func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	})
	artistChartSave(t, app, "cat", "Artist", 1700000000, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan commandReply, 1)
	go func() { done <- app.artistChart(ctx, "cat", "alltime") }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("API lookup did not start")
	}
	cancel()
	select {
	case reply := <-done:
		if len(reply.files) != 0 || !strings.Contains(reply.content, "canceled") {
			t.Fatalf("unexpected cancellation reply: %+v", reply)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("cancellation did not stop artwork lookup")
	}
}
