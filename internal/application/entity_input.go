package application

import (
	"context"
	"net/url"
	api "sono-bot/internal/sonosphere"
	"strings"
)

func splitEntityPair(input string) (string, string, bool) {
	for _, separator := range []string{"|", " — ", " – ", " - "} {
		artist, title, found := strings.Cut(input, separator)
		if found && strings.TrimSpace(artist) != "" && strings.TrimSpace(title) != "" {
			return strings.TrimSpace(artist), strings.TrimSpace(title), true
		}
	}
	return "", "", false
}

func (a *application) searchEntity(ctx context.Context, kind entityKind, query string) (string, string, error) {
	var response struct {
		Results struct {
			Albums struct {
				Items api.List[api.SearchAlbum] `json:"album"`
			} `json:"albummatches"`
			Tracks struct {
				Items api.List[api.SearchTrack] `json:"track"`
			} `json:"trackmatches"`
		} `json:"results"`
	}
	err := a.music.readParameters(ctx, string(kind)+".search", url.Values{string(kind): {query}, "limit": {"1"}}, &response)
	if err != nil {
		return "", "", err
	}
	var artist, title string
	if kind == entityAlbum && len(response.Results.Albums.Items) > 0 {
		item := response.Results.Albums.Items[0]
		artist, title = item.Artist.String(), item.Name
	} else if kind == entityTrack && len(response.Results.Tracks.Items) > 0 {
		item := response.Results.Tracks.Items[0]
		artist, title = item.Artist.String(), item.Name
	}
	if title == "" || artist == "" {
		return "", "", entityInputError("No matching " + string(kind) + ".")
	}
	return artist, title, nil
}
