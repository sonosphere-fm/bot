package chart

import "testing"

func TestArtworkURL(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{"https://lastfm.freetls.fastly.net/i/u/ar0/cover.jpg", "https://lastfm.freetls.fastly.net/i/u/300x300/cover.jpg"},
		{"https://lastfm.freetls.fastly.net/i/u/1200x1200/cover.jpg", "https://lastfm.freetls.fastly.net/i/u/300x300/cover.jpg"},
		{"https://sonosphere.fm/api/image/hash", "https://sonosphere.fm/api/image/hash"},
	} {
		if got := ArtworkURL(tc.input); got != tc.want {
			t.Errorf("ArtworkURL(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}
}
