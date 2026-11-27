package application

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

type chartTransport func(*http.Request) (*http.Response, error)

func (f chartTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func coverBytes(t *testing.T, format string) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 32, 24))
	for y := 0; y < 24; y++ {
		for x := 0; x < 32; x++ {
			img.Set(x, y, color.RGBA{210, 20, 30, 255})
		}
	}
	var data bytes.Buffer
	var err error
	if format == "jpeg" {
		err = jpeg.Encode(&data, img, nil)
	} else {
		err = png.Encode(&data, img)
	}
	if err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}

func TestDownloadCoverLimitsAndFormats(t *testing.T) {
	oversized := append([]byte(nil), coverBytes(t, "png")...)
	// Change the IHDR dimensions and CRC without allocating a giant image.
	binary.BigEndian.PutUint32(oversized[16:20], 100000)
	binary.BigEndian.PutUint32(oversized[20:24], 100000)
	binary.BigEndian.PutUint32(oversized[29:33], crc32.ChecksumIEEE(oversized[12:29]))
	for _, tc := range []struct {
		name   string
		data   []byte
		status int
		valid  bool
	}{
		{"png", coverBytes(t, "png"), 200, true},
		{"jpeg", coverBytes(t, "jpeg"), 200, true},
		{"corrupt", []byte("not an image"), 200, false},
		{"http failure", coverBytes(t, "png"), 503, false},
		{"byte limit", bytes.Repeat([]byte{'x'}, (5<<20)+1), 200, false},
		{"pixel limit", oversized, 200, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			music := newSonosphere("test")
			music.http = &http.Client{Transport: chartTransport(func(r *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: tc.status, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(tc.data)), Request: r}, nil
			})}
			img := music.downloadCover(context.Background(), "https://covers.example/album")
			if (img != nil) != tc.valid {
				t.Fatalf("image present = %v, want %v", img != nil, tc.valid)
			}
		})
	}
}

func TestDownloadCoverRejectsUnsafeRedirect(t *testing.T) {
	music := newSonosphere("test")
	var requests int
	music.http = &http.Client{Transport: chartTransport(func(r *http.Request) (*http.Response, error) {
		requests++
		return &http.Response{StatusCode: 302, Header: http.Header{"Location": {"http://covers.example/insecure"}}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	})}
	if music.downloadCover(context.Background(), "https://covers.example/start") != nil || requests != 1 {
		t.Fatalf("followed unsafe redirect: %d requests", requests)
	}
	if music.downloadCover(context.Background(), "http://covers.example/start") != nil || requests != 1 {
		t.Fatal("requested unsafe initial URL")
	}
}

func TestDownloadCoverHonorsCancellation(t *testing.T) {
	music := newSonosphere("test")
	music.http = &http.Client{Transport: chartTransport(func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	})}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if img := music.downloadCover(ctx, "https://covers.example/album"); img != nil {
		t.Fatal("canceled download returned an image")
	}
}

func TestDownloadCoverReusesArtwork(t *testing.T) {
	music := newSonosphere("test")
	requests := 0
	data := coverBytes(t, "png")
	music.http = &http.Client{Transport: chartTransport(func(r *http.Request) (*http.Response, error) {
		requests++
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(data)), Request: r}, nil
	})}
	for i := 0; i < 2; i++ {
		if music.downloadCover(context.Background(), "https://covers.example/cached") == nil {
			t.Fatal("cover missing")
		}
	}
	if requests != 1 {
		t.Fatalf("downloaded the same artwork %d times", requests)
	}
}

func TestChartOptionsRejectBeforeFetching(t *testing.T) {
	app := testApp(t, func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected network request") })
	for _, option := range []string{"0x3", "31x1", "16x16", "9223372036854775807x2", "3x3 4x4", "weekly monthly", "3x3 junk weekly", "3xx3"} {
		reply := app.chartCommand(context.Background(), "cat", option)
		if len(reply.files) != 0 || strings.Contains(reply.content, "No cached albums") {
			t.Errorf("invalid option %q accepted: %+v", option, reply)
		}
	}
}

func TestChartRenderingAndMissingCovers(t *testing.T) {
	app := testApp(t, func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected real request") })
	ctx := context.Background()
	var items []listen
	for i := 0; i < 2; i++ {
		item := listen{Timestamp: 1700000000 + int64(i)}
		item.Metadata.Artist = "Artist"
		item.Metadata.Album = fmt.Sprintf("Album %d", i)
		item.Metadata.Track = "Track"
		items = append(items, item)
	}
	if err := app.store.saveListens(ctx, "cat", items); err != nil {
		t.Fatal(err)
	}
	data := coverBytes(t, "jpeg")
	var current, peak atomic.Int32
	app.music.http = &http.Client{Transport: chartTransport(func(r *http.Request) (*http.Response, error) {
		n := current.Add(1)
		defer current.Add(-1)
		for old := peak.Load(); n > old && !peak.CompareAndSwap(old, n); old = peak.Load() {
		}
		body := data
		if r.URL.Query().Get("method") == "album.getInfo" {
			body = []byte(`{"album":{"image":[{"#text":"https://covers.example/` + r.URL.Query().Get("album") + `"}]}}`)
		} else if strings.Contains(r.URL.Path, "Album 1") {
			body = []byte("broken")
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(body)), Request: r}, nil
	})}
	reply := app.chartCommand(ctx, "cat", "3X1 Nov 2023")
	if len(reply.files) != 1 || reply.content != "cat — nov 2023" {
		t.Fatalf("unexpected chart: %s", reply.content)
	}
	img, err := png.Decode(bytes.NewReader(reply.files[0].data))
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds() != image.Rect(0, 0, 900, 300) {
		t.Fatalf("dimensions = %v", img.Bounds())
	}
	r, g, _, a := img.At(40, 40).RGBA()
	if r <= g || a != 65535 {
		t.Fatal("first cover was not rendered")
	}
	if _, _, _, alpha := img.At(400, 40).RGBA(); alpha != 65535 {
		t.Fatal("unused cell is transparent")
	}
	if peak.Load() > 4 {
		t.Fatalf("too many concurrent fetches: %d", peak.Load())
	}
}
