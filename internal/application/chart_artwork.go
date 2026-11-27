package application

import (
	"context"
	"strings"

	api "sono-bot/internal/sonosphere"
)

// Top-list metadata supplies artwork only; cached/import-aware ranks stay intact.
func (a *application) populateChartArtwork(ctx context.Context, username string, entries []chartEntry, artists bool) {
	if a.mergedBot() == nil {
		return
	}
	client := a.music.apiClient()
	key := func(artist, album string) string {
		return strings.ToLower(strings.TrimSpace(artist)) + "\x00" + strings.ToLower(strings.TrimSpace(album))
	}
	covers := map[string]string{}
	if artists {
		result, err := client.TopArtists(ctx, username, api.PeriodOverall, 1000, 1)
		if err != nil {
			return
		}
		for _, artist := range result.Artist {
			covers[key(artist.Name, "")] = artist.Image.Best()
		}
	} else {
		result, err := client.TopAlbums(ctx, username, api.PeriodOverall, 1000, 1)
		if err != nil {
			return
		}
		for _, album := range result.Album {
			covers[key(album.Artist.String(), album.Name)] = album.Image.Best()
		}
	}
	for i := range entries {
		album := entries[i].name
		if artists {
			album = ""
		}
		if cover := a.music.imageURL(covers[key(entries[i].artist, album)]); safeImageURL(cover) {
			entries[i].cover = cover
		}
	}
}

func compactChartHeight(width, height, count int) int {
	return min(height, max(1, (count+width-1)/width))
}
