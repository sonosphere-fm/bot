package application

import (
	"fmt"
	"image"
	"strings"

	"sono-bot/internal/chart"
)

// ChartOptions is shared by album and artist charts and native slash controls.
// Use DefaultChartOptions to include titles and play counts.
// Artist filters album charts only, using a case-insensitive exact match.
type ChartOptions struct {
	NoTitles          bool
	ShowPlaycounts    bool
	SkipMissingCovers bool
	Artist            string
}

func DefaultChartOptions() ChartOptions { return ChartOptions{ShowPlaycounts: true} }

// parseChartOptions removes presentation flags before the size/period parser.
// Slash handlers can instead pass ChartOptions to chartCommandWithOptions or
// artistChartWithOptions, leaving the argument as just size and period.
func parseChartOptions(argument string) (string, ChartOptions) {
	options := DefaultChartOptions()
	var fields []string
	for _, field := range strings.Fields(argument) {
		switch strings.ToLower(strings.TrimPrefix(field, "--")) {
		case "notitles", "no-titles":
			options.NoTitles = true
		case "showplaycounts", "show-playcounts":
			options.ShowPlaycounts = true
		case "hideplaycounts", "hide-playcounts":
			options.ShowPlaycounts = false
		case "skipmissingcovers", "skip-missing-covers":
			options.SkipMissingCovers = true
		default:
			fields = append(fields, field)
		}
	}
	return strings.Join(fields, " "), options
}

// compactChartCovers keeps rank order and backfills holes from fetched candidates.
func compactChartCovers(entries []chartEntry, images []image.Image, limit int) ([]chartEntry, []image.Image) {
	kept := make([]chartEntry, 0, min(limit, len(entries)))
	covers := make([]image.Image, 0, cap(kept))
	for i, entry := range entries {
		if len(kept) == limit {
			break
		}
		if i < len(images) && images[i] != nil {
			kept = append(kept, entry)
			covers = append(covers, images[i])
		}
	}
	return kept, covers
}

func renderChart(width, height int, entries []chartEntry, images []image.Image, options ChartOptions, artists bool) (*image.RGBA, int) {
	tiles := make([]chart.Tile, 0, min(len(entries), width*height))
	missing := 0
	for i, entry := range entries {
		if i >= width*height {
			break
		}
		if i >= len(images) || images[i] == nil {
			missing++
		}
		var tile chart.Tile
		if !options.NoTitles {
			tile.Title = entry.artist
			if !artists {
				tile.Title, tile.Subtitle = entry.name, entry.artist
			}
		}
		if options.ShowPlaycounts {
			count := fmt.Sprintf("%d plays", entry.plays)
			if tile.Subtitle != "" {
				tile.Subtitle += " · " + count
			} else {
				tile.Subtitle = count
			}
		}
		tiles = append(tiles, tile)
	}
	return chart.RenderImages(tiles, images, chart.Options{
		Width: width, Height: height, Titles: !options.NoTitles || options.ShowPlaycounts,
	}), missing
}
