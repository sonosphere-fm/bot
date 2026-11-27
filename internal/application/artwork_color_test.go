package application

import (
	"context"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestArtworkColor(t *testing.T) {
	cover := image.NewNRGBA(image.Rect(0, 0, 10, 10))
	for y := 0; y < 10; y++ {
		for x := 0; x < 10; x++ {
			cover.SetNRGBA(x, y, color.NRGBA{R: 30, G: 120, B: 210, A: 255})
		}
	}
	cover.SetNRGBA(0, 0, color.NRGBA{R: 255, A: 255})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/broken" {
			w.Write([]byte("not an image"))
			return
		}
		png.Encode(w, cover)
	}))
	defer server.Close()
	client := newSonosphere("")
	client.http = server.Client()
	if got, ok := client.artworkColor(context.Background(), server.URL); !ok || got != 0x1E78D2 {
		t.Fatalf("dominant color = %#x, ok = %v", got, ok)
	}
	if _, ok := client.artworkColor(context.Background(), server.URL+"/broken"); ok {
		t.Fatal("invalid image should leave fallback color intact")
	}
}

func TestTransparentArtworkColor(t *testing.T) {
	if _, ok := dominantColor(image.NewNRGBA(image.Rect(0, 0, 5, 5))); ok {
		t.Fatal("fully transparent cover should not produce a color")
	}
}
