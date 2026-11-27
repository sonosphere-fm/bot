package application

import (
	"bytes"
	"context"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"time"
)

func (l *sonosphere) artworkColor(ctx context.Context, imageURL string) (int, bool) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, imageURL, nil)
	if err != nil {
		return 0, false
	}
	resp, err := l.http.Do(req)
	if err != nil {
		return 0, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, false
	}
	const maxBytes = 5 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil || len(data) > maxBytes {
		return 0, false
	}
	config, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || config.Width <= 0 || config.Height <= 0 ||
		int64(config.Width)*int64(config.Height) > 16_000_000 {
		return 0, false
	}
	cover, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return 0, false
	}
	return dominantColor(cover)
}

// Quantize sampled pixels, then average the most common color bucket.
func dominantColor(cover image.Image) (int, bool) {
	type bucket struct{ count, red, green, blue int }
	var palette [4096]bucket
	bounds := cover.Bounds()
	stepX, stepY := max(1, bounds.Dx()/80), max(1, bounds.Dy()/80)
	winner := -1
	for y := bounds.Min.Y; y < bounds.Max.Y; y += stepY {
		for x := bounds.Min.X; x < bounds.Max.X; x += stepX {
			r, g, b, a := cover.At(x, y).RGBA()
			if a < 0x8000 {
				continue
			}
			red, green, blue := int(r*255/a), int(g*255/a), int(b*255/a)
			index := (red>>4)<<8 | (green>>4)<<4 | blue>>4
			entry := &palette[index]
			entry.count++
			entry.red += red
			entry.green += green
			entry.blue += blue
			if winner < 0 || entry.count > palette[winner].count {
				winner = index
			}
		}
	}
	if winner < 0 {
		return 0, false
	}
	entry := palette[winner]
	color := (entry.red/entry.count)<<16 | (entry.green/entry.count)<<8 | entry.blue/entry.count
	// Discord treats zero as an unset accent; use near-black for black covers.
	return max(1, color), true
}
