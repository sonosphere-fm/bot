package application

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/png"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/image/draw"
	"sono-bot/internal/chart"
)

func artistChartOptions(argument string) (int, int, timeRange, error) {
	width, height := 3, 3
	var periodFields []string
	hasSize := false
	for _, field := range strings.Fields(argument) {
		if !strings.Contains(strings.ToLower(field), "x") {
			periodFields = append(periodFields, field)
			continue
		}
		if hasSize {
			return 0, 0, timeRange{}, fmt.Errorf("specify only one chart size")
		}
		hasSize = true
		parts := strings.Split(strings.ToLower(field), "x")
		if len(parts) != 2 {
			return 0, 0, timeRange{}, fmt.Errorf("use a chart size such as 3x3 or 5x5")
		}
		var widthErr, heightErr error
		width, widthErr = strconv.Atoi(parts[0])
		height, heightErr = strconv.Atoi(parts[1])
		if widthErr != nil || heightErr != nil {
			return 0, 0, timeRange{}, fmt.Errorf("invalid chart dimensions")
		}
	}
	if width < 1 || height < 1 || width > 30 || height > 30 || width*height > 225 {
		return 0, 0, timeRange{}, fmt.Errorf("charts support 1–225 cells, up to 30 rows or columns")
	}
	periodName := "weekly"
	if len(periodFields) > 0 {
		periodName = strings.Join(periodFields, " ")
	}
	period, err := parsePeriod(periodName, time.Now())
	return width, height, period, err
}

func (l *sonosphere) artistChartArtwork(ctx context.Context, artist string) string {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var response struct {
		Error  int `json:"error"`
		Artist struct {
			Images []struct {
				URL  string `json:"#text"`
				Size string `json:"size"`
			} `json:"image"`
		} `json:"artist"`
	}
	err := l.readParameters(ctx, "artist.getInfo", url.Values{"artist": {artist}}, &response)
	if err != nil || response.Error != 0 {
		return ""
	}
	for _, image := range response.Artist.Images {
		if image.Size == "extralarge" && safeImageURL(l.imageURL(image.URL)) {
			return chart.ArtworkURL(l.imageURL(image.URL))
		}
	}
	for i := len(response.Artist.Images) - 1; i >= 0; i-- {
		candidate := l.imageURL(response.Artist.Images[i].URL)
		if safeImageURL(candidate) {
			return candidate
		}
	}
	return ""
}

func (a *application) artistChart(ctx context.Context, username, argument string) commandReply {
	argument, options := parseChartOptions(argument)
	return a.artistChartWithOptions(ctx, username, argument, options)
}

func (a *application) artistChartWithOptions(ctx context.Context, username, argument string, options ChartOptions) commandReply {
	width, height, period, err := artistChartOptions(argument)
	if err != nil {
		return commandReply{content: err.Error()}
	}
	if strings.TrimSpace(options.Artist) != "" {
		return commandReply{content: "The artist filter is only available for album charts."}
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	limit := width * height
	if options.SkipMissingCovers {
		limit = min(900, limit*4)
	}
	entries, err := a.artistChartEntries(ctx, username, period, limit)
	if err != nil {
		return storageFailure(err)
	}
	if len(entries) == 0 {
		return commandReply{content: "No cached artists for that period. Run /update first."}
	}
	a.populateChartArtwork(ctx, username, entries, true)
	images := a.artistChartImages(ctx, entries)
	if ctx.Err() != nil {
		return commandReply{content: "Artist chart generation timed out or was canceled. Try a smaller chart."}
	}
	if options.SkipMissingCovers {
		entries, images = compactChartCovers(entries, images, width*height)
		if len(entries) == 0 {
			return commandReply{content: "No artist artwork available for that period."}
		}
	}
	height = compactChartHeight(width, height, len(entries))
	canvas, _ := renderChart(width, height, entries, images, options, true)
	var output bytes.Buffer
	if err := png.Encode(&output, canvas); err != nil {
		return commandReply{content: "Could not encode artist chart."}
	}
	if ctx.Err() != nil {
		return commandReply{content: "Artist chart generation timed out or was canceled. Try a smaller chart."}
	}
	return commandReply{
		content: username + " — " + period.label,
		files:   []generatedFile{{name: "artist-chart.png", data: output.Bytes()}},
	}
}

func (a *application) artistChartEntries(ctx context.Context, username string, period timeRange, limit int) ([]chartEntry, error) {
	rows, err := a.store.db.QueryContext(ctx, `SELECT artist,COUNT(*) n FROM effective_listens
		WHERE username=? AND trim(artist)<>'' AND listened_at>=? AND listened_at<?
		GROUP BY artist ORDER BY n DESC,artist LIMIT ?`, username, period.from, period.to, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var entries []chartEntry
	for rows.Next() {
		var entry chartEntry
		if err := rows.Scan(&entry.artist, &entry.plays); err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}

func (a *application) artistChartImages(ctx context.Context, entries []chartEntry) []image.Image {
	images := make([]image.Image, len(entries))
	jobs := make(chan int, len(entries))
	for i := range entries {
		jobs <- i
	}
	close(jobs)

	var group sync.WaitGroup
	for worker := 0; worker < min(4, len(entries)); worker++ {
		group.Add(1)
		go func() {
			defer group.Done()
			for i := range jobs {
				if ctx.Err() != nil {
					return
				}
				cover := entries[i].cover
				if cover == "" {
					cover = a.music.artistChartArtwork(ctx, entries[i].artist)
				}
				original := a.music.downloadCover(ctx, cover)
				if original == nil {
					continue
				}
				// Retain thumbnails only; full-size decoded images are bounded by the worker count.
				thumbnail := image.NewRGBA(image.Rect(0, 0, 300, 300))
				draw.CatmullRom.Scale(thumbnail, thumbnail.Bounds(), original, original.Bounds(), draw.Src, nil)
				images[i] = thumbnail
			}
		}()
	}
	group.Wait()
	return images
}

func renderArtistChart(width, height int, entries []chartEntry, images []image.Image) (*image.RGBA, int) {
	return renderChart(width, height, entries, images, DefaultChartOptions(), true)
}
