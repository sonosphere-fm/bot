package application

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"strings"
	"testing"
)

func TestChartCaptionOptionsRenderIndependently(t *testing.T) {
	entries := []chartEntry{{artist: "Artist", name: "Album", plays: 123}}
	cover := image.NewUniform(color.RGBA{210, 20, 30, 255})
	// A finite cover bounds the scaler, unlike image.Uniform's infinite bounds.
	thumbnail := image.NewRGBA(image.Rect(0, 0, 160, 160))
	for y := 0; y < 160; y++ {
		for x := 0; x < 160; x++ {
			thumbnail.Set(x, y, cover.C)
		}
	}
	for _, artists := range []bool{false, true} {
		for _, tc := range []struct {
			name    string
			options ChartOptions
		}{
			{"titles and counts", DefaultChartOptions()},
			{"titles only", ChartOptions{}},
			{"counts only", ChartOptions{NoTitles: true, ShowPlaycounts: true}},
			{"cover only", ChartOptions{NoTitles: true}},
		} {
			t.Run(fmt.Sprintf("%t/%s", artists, tc.name), func(t *testing.T) {
				canvas, missing := renderChart(1, 1, entries, []image.Image{thumbnail}, tc.options, artists)
				if missing != 0 || canvas.Bounds() != image.Rect(0, 0, 300, 300) {
					t.Fatalf("bounds=%v missing=%d", canvas.Bounds(), missing)
				}
				if canvas.RGBAAt(40, 40) != (color.RGBA{210, 20, 30, 255}) {
					t.Fatal("cover pixels changed")
				}
				bottom := canvas.RGBAAt(150, 295)
				if tc.options.NoTitles && !tc.options.ShowPlaycounts {
					if bottom != (color.RGBA{210, 20, 30, 255}) {
						t.Fatal("cover-only chart has an overlay")
					}
				} else if bottom.R >= 210 {
					t.Fatal("caption background is not shaded")
				}
			})
		}
	}
}

func TestChartOptionFlags(t *testing.T) {
	argument, options := parseChartOptions("3x2 --no-titles Nov 2023 --hide-playcounts --skip-missing-covers")
	if argument != "3x2 Nov 2023" || !options.NoTitles || options.ShowPlaycounts || !options.SkipMissingCovers {
		t.Fatalf("argument=%q options=%+v", argument, options)
	}
	_, options = parseChartOptions("--hide-playcounts --show-playcounts")
	if !options.ShowPlaycounts {
		t.Fatal("explicit show-playcounts did not override hide-playcounts")
	}
}

func TestAlbumChartOptionsPreserveNativeArtworkFallback(t *testing.T) {
	data := coverBytes(t, "png")
	app := artistChartTestApp(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/album":
			if r.URL.Query().Get("artist") != "A & B" || r.URL.Query().Get("album") != "Album" {
				t.Errorf("unexpected native lookup: %v", r.URL.Query())
			}
			fmt.Fprint(w, `{"title":"Album","artist":"A & B","image":"0123456789abcdef0123456789abcdef"}`)
		case "/api/image/0123456789abcdef0123456789abcdef":
			w.Write(data)
		default:
			fmt.Fprint(w, `{"error":3}`)
		}
	})
	item := listen{Timestamp: 1700000000}
	item.Metadata.Artist, item.Metadata.Album, item.Metadata.Track = "A & B", "Album", "Track"
	if err := app.store.saveListens(context.Background(), "cat", []listen{item}); err != nil {
		t.Fatal(err)
	}
	reply := app.chartCommandWithOptions(context.Background(), "cat", "1x1 Nov 2023", ChartOptions{
		NoTitles: true, SkipMissingCovers: true, Artist: "a & b",
	})
	if len(reply.files) != 1 || !strings.Contains(reply.content, "cat") {
		t.Fatalf("native fallback failed: %+v", reply)
	}
	canvas, err := png.Decode(bytes.NewReader(reply.files[0].data))
	if err != nil {
		t.Fatal(err)
	}
	r, g, _, _ := canvas.At(40, 40).RGBA()
	if r <= g || canvas.Bounds() != image.Rect(0, 0, 300, 300) {
		t.Fatalf("native cover not rendered: %v", canvas.Bounds())
	}
}

func TestAlbumChartArtistFilterBeforeLimit(t *testing.T) {
	app := testApp(t, func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected network request") })
	ctx := context.Background()
	var items []listen
	for _, tc := range []struct {
		artist, album string
		count         int
	}{
		{"Other", "Popular", 8}, {"A & B", "Winner", 3},
		{"A & B", "Runner up", 2}, {"A & B tribute", "Wrong", 5},
	} {
		for i := 0; i < tc.count; i++ {
			item := listen{Timestamp: 1700000000 + int64(i)}
			item.Metadata.Artist, item.Metadata.Album = tc.artist, tc.album
			item.Metadata.Track = fmt.Sprintf("Track %d", i)
			items = append(items, item)
		}
	}
	if err := app.store.saveListens(ctx, "cat", items); err != nil {
		t.Fatal(err)
	}
	_, _, period, err := artistChartOptions("Nov 2023")
	if err != nil {
		t.Fatal(err)
	}
	entries, err := app.albumChartEntries(ctx, "cat", period, 1, " a & b ")
	if err != nil || len(entries) != 1 || entries[0].name != "Winner" || entries[0].plays != 3 {
		t.Fatalf("filter/limit/rank: %+v, %v", entries, err)
	}
	entries, err = app.albumChartEntries(ctx, "other", period, 1, "A & B")
	if err != nil || len(entries) != 0 {
		t.Fatalf("user isolation: %+v, %v", entries, err)
	}
	_, _, period, _ = artistChartOptions("2022")
	entries, err = app.albumChartEntries(ctx, "cat", period, 1, "A & B")
	if err != nil || len(entries) != 0 {
		t.Fatalf("period isolation: %+v, %v", entries, err)
	}
}

func TestChartSkipMissingCoversBackfillsAndCompacts(t *testing.T) {
	for _, artists := range []bool{false, true} {
		t.Run(fmt.Sprint(artists), func(t *testing.T) {
			data := coverBytes(t, "png")
			app := artistChartTestApp(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/cover" {
					w.Write(data)
					return
				}
				if r.URL.Path == "/broken" {
					fmt.Fprint(w, "invalid image")
					return
				}
				q := r.URL.Query()
				if q.Get("method") == "" {
					fmt.Fprint(w, `{}`) // Native album fallback has no image either.
					return
				}
				kind := "album"
				if artists {
					kind = "artist"
				}
				path := "/cover"
				if q.Get("artist") == "A missing" {
					path = "/broken"
				}
				fmt.Fprintf(w, `{"%s":{"image":[{"#text":%q}]}}`, kind, path)
			})
			var items []listen
			for i, artist := range []string{"A missing", "B present", "C present"} {
				for n := 0; n < 3-i; n++ {
					item := listen{Timestamp: 1700000000 + int64(n)}
					item.Metadata.Artist, item.Metadata.Album = artist, "Album"
					item.Metadata.Track = fmt.Sprintf("Track %d", n)
					items = append(items, item)
				}
			}
			if err := app.store.saveListens(context.Background(), "cat", items); err != nil {
				t.Fatal(err)
			}
			command := app.chartCommand
			if artists {
				command = app.artistChart
			}
			reply := command(context.Background(), "cat", "2x1 Nov 2023 --skip-missing-covers --no-titles --hide-playcounts")
			if len(reply.files) != 1 || reply.content != "cat — nov 2023" {
				t.Fatalf("unexpected reply: %s", reply.content)
			}
			canvas, err := png.Decode(bytes.NewReader(reply.files[0].data))
			if err != nil {
				t.Fatal(err)
			}
			if canvas.Bounds() != image.Rect(0, 0, 600, 300) {
				t.Fatalf("bounds=%v", canvas.Bounds())
			}
			for _, x := range []int{40, 200} {
				r, g, _, _ := canvas.At(x, 40).RGBA()
				if r <= g {
					t.Fatalf("cover not backfilled at x=%d", x)
				}
			}
		})
	}
}
