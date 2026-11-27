package application

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestCountryChartOptions(t *testing.T) {
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct{ argument, label, theme string }{
		{"", "weekly", "dark"},
		{"OCEAN alltime", "all time", "ocean"},
		{"Nov 2023 light", "nov 2023", "light"},
		{"theme=synthwave 2023-11", "2023-11", "synthwave"},
	} {
		period, theme, err := countryChartOptions(tc.argument, now)
		if err != nil || period.label != tc.label || theme != tc.theme {
			t.Errorf("%q: %+v %q %v", tc.argument, period, theme, err)
		}
	}
	for _, argument := range []string{"dark light", "ocean ocean", "theme=bogus", "weekly monthly", "bogus", "3x3"} {
		reply := (&application{}).countryChart(context.Background(), "cat", argument)
		if reply.content == "" || len(reply.files) != 0 {
			t.Fatalf("invalid options reached storage: %q", argument)
		}
	}
}

func TestCountryChartRealGeometryAndThemes(t *testing.T) {
	features, err := countryMapFeatures()
	if err != nil || len(features) < 170 {
		t.Fatalf("real world dataset missing: %d features, %v", len(features), err)
	}
	vertices, islands := 0, 0
	for _, feature := range features {
		islands += len(feature.polygons)
		for _, polygon := range feature.polygons {
			for _, ring := range polygon {
				vertices += len(ring)
				for i, p := range ring {
					if i > 0 && math.Abs(p[0]-ring[i-1][0]) > 180 && (p[1] > -89 || ring[i-1][1] > -89) {
						t.Fatalf("unhandled antimeridian edge in %s: %v to %v", feature.code, ring[i-1], p)
					}
				}
			}
		}
	}
	if vertices < 9000 || islands < 250 {
		t.Fatalf("expected detailed polygons and islands: %d vertices, %d polygons", vertices, islands)
	}
	scores := map[string]int{"US": 100, "FR": 20, "AU": 5, "JP": 1}
	for name, palette := range countryChartThemes {
		img := renderCountryChart(features, scores, name, "cat - Nov 2023", countryChartCoverage{})
		if img.Bounds() != image.Rect(0, 0, 1200, 820) {
			t.Fatal(img.Bounds())
		}
		for _, tc := range []struct {
			lon, lat float64
			code     string
		}{
			{-100, 40, "US"}, {2, 47, "FR"}, {135, -25, "AU"},
			{100, 35, "CN"}, {-140, 0, ""}, {0, 0, ""},
		} {
			x, y := countryChartPoint([2]float64{tc.lon, tc.lat})
			want := palette.water
			if tc.code != "" {
				want = countryChartColor(scores[tc.code], 100, palette)
			}
			if got := img.RGBAAt(int(x), int(y)); got != want {
				t.Errorf("%s at (%g,%g): got %v want %v", name, tc.lon, tc.lat, got, want)
			}
		}
		second := renderCountryChart(features, scores, name, "cat - Nov 2023", countryChartCoverage{})
		if !bytes.Equal(img.Pix, second.Pix) {
			t.Fatal("render is nondeterministic")
		}
		if countryChartColor(1, 100, palette) == countryChartColor(100, 100, palette) {
			t.Fatal("choropleth intensity does not vary")
		}
	}
}

func TestCountryChartPolygonHoles(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 1200, 820))
	polygon := [][][2]float64{
		{{0, 0}, {20, 0}, {20, 20}, {0, 20}, {0, 0}},
		{{5, 5}, {15, 5}, {15, 15}, {5, 15}, {5, 5}},
	}
	ink := color.RGBA{255, 1, 1, 255}
	fillCountryPolygon(img, polygon, ink)
	x, y := countryChartPoint([2]float64{10, 10})
	if img.RGBAAt(int(x), int(y)).A != 0 {
		t.Fatal("interior ring was filled")
	}
	x, y = countryChartPoint([2]float64{2, 2})
	if img.RGBAAt(int(x), int(y)) != ink {
		t.Fatal("outer polygon not filled")
	}
}

func TestCountryChartAggregationAndCoverage(t *testing.T) {
	app := metadataTestApp(t, func(r *http.Request) (*http.Response, error) {
		t.Fatal("fresh country cache must avoid HTTP")
		return nil, fmt.Errorf("unexpected HTTP")
	})
	ctx := context.Background()
	const start = int64(1698796800)
	for _, tc := range []struct {
		artist, country string
		plays           int
	}{
		{" Alpha ", "US", 3}, {"alpha", "US", 2}, {"Beta", "US", 2},
		{"Gamma", "FR", 1}, {"Unknown", "", 2}, {"Small", "SG", 1}, {" ", "", 1},
	} {
		artistChartSave(t, app, "cat", tc.artist, start, tc.plays)
		if err := app.saveArtistMetadata(ctx, strings.ToLower(strings.TrimSpace(tc.artist)), artistMetadata{
			Country: tc.country, TagsAt: time.Now(), CountryAt: time.Now(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	artistChartSave(t, app, "cat", "Before", start-1, 1)
	artistChartSave(t, app, "cat", "After", start+30*86400, 1)
	artistChartSave(t, app, "other", "Other", start, 1)
	if err := app.store.link(ctx, "owner", "cat"); err != nil {
		t.Fatal(err)
	}
	_, err := app.store.db.Exec(`INSERT INTO imported_listens(owner,listened_at,artist,album,track,duration_ms)
		VALUES('owner',?,'Beta','','Imported',0)`, start+10)
	if err != nil {
		t.Fatal(err)
	}
	features, _ := countryMapFeatures()
	period, _, _ := countryChartOptions("Nov 2023", time.Now())
	scores, coverage, err := app.countryChartScores(ctx, "cat", period, features)
	if err != nil || scores["US"] != 8 || scores["FR"] != 1 || len(scores) != 2 {
		t.Fatalf("weighted normalized country totals: %v, %+v, %v", scores, coverage, err)
	}
	if coverage != (countryChartCoverage{total: 13, sampled: 12, known: 10, mapped: 9, artists: 5, resolved: 4}) {
		t.Fatalf("coverage: %+v", coverage)
	}
	reply := app.countryChart(ctx, "cat", "Nov 2023 ocean")
	if len(reply.files) != 1 || reply.files[0].name != "country-chart.png" || !strings.Contains(reply.content, "Mapped 9/13") || !strings.Contains(reply.content, "MusicBrainz") {
		t.Fatalf("reply: %+v", reply)
	}
	if _, err := png.Decode(bytes.NewReader(reply.files[0].data)); err != nil {
		t.Fatal(err)
	}
	if reply := app.countryChart(ctx, "cat", "2022"); len(reply.files) != 0 || !strings.Contains(reply.content, "/update") {
		t.Fatalf("empty history: %+v", reply)
	}
}

func TestCountryChartBoundedFailedMetadata(t *testing.T) {
	calls := 0
	app := metadataTestApp(t, func(r *http.Request) (*http.Response, error) {
		calls++
		return nil, fmt.Errorf("private transport details")
	})
	for i := 0; i < metadataArtistLimit+3; i++ {
		artistChartSave(t, app, "cat", fmt.Sprintf("Artist %02d", i), 1700000000, 1)
	}
	reply := app.countryChart(context.Background(), "cat", "Nov 2023")
	if calls != metadataArtistLimit || len(reply.files) != 1 || !strings.Contains(reply.content, "unknown/failed 15") || !strings.Contains(reply.content, "unsampled 3") || strings.Contains(reply.content, "private") {
		t.Fatalf("bounded partial result: calls=%d, content=%s", calls, reply.content)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	reply = app.countryChart(ctx, "cat", "Nov 2023")
	if len(reply.files) != 0 || calls != metadataArtistLimit {
		t.Fatal("canceled chart performed requests")
	}
}

func TestCountryChartMetadataDeadlineKeepsPartialScores(t *testing.T) {
	calls := 0
	app := metadataTestApp(t, func(r *http.Request) (*http.Response, error) {
		calls++
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	artistChartSave(t, app, "cat", "Known", 1700000000, 3)
	artistChartSave(t, app, "cat", "Slow", 1700000000, 2)
	artistChartSave(t, app, "cat", "Unfinished", 1700000000, 1)
	if err := app.saveArtistMetadata(context.Background(), "known", artistMetadata{
		Country: "GB", TagsAt: time.Now(), CountryAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	features, _ := countryMapFeatures()
	period, _, _ := countryChartOptions("Nov 2023", time.Now())
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	scores, coverage, err := app.countryChartScores(ctx, "cat", period, features)
	if err != nil || calls != 1 || scores["GB"] != 3 || coverage.mapped != 3 || coverage.sampled != 6 {
		t.Fatalf("deadline lost partial results: %v, %+v, %v; calls=%d", scores, coverage, err, calls)
	}
}
