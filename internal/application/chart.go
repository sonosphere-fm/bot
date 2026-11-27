package application

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	_ "image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/image/draw"
	"sono-bot/internal/chart"
)

type chartEntry struct {
	name, artist, cover string
	plays               int
}

type coverCacheEntry struct {
	image   image.Image
	expires time.Time
}

type coverCacheKey struct {
	client *sonosphere
	url    string
}

var downloadedCovers = struct {
	sync.Mutex
	entries map[coverCacheKey]coverCacheEntry
}{entries: make(map[coverCacheKey]coverCacheEntry)}

func (l *sonosphere) albumCover(ctx context.Context, artist, album string) string {
	var response struct {
		Album struct {
			Images []struct {
				URL  string `json:"#text"`
				Size string `json:"size"`
			} `json:"image"`
		} `json:"album"`
	}
	_ = l.readParameters(ctx, "album.getInfo", url.Values{"artist": {artist}, "album": {album}}, &response)
	for _, image := range response.Album.Images {
		if image.Size == "extralarge" && safeImageURL(l.imageURL(image.URL)) {
			return chart.ArtworkURL(l.imageURL(image.URL))
		}
	}
	for i := len(response.Album.Images) - 1; i >= 0; i-- {
		image := l.imageURL(response.Album.Images[i].URL)
		if safeImageURL(image) {
			return image
		}
	}
	return l.publicAlbumCover(ctx, artist, album)
}

// Sonosphere's native album API returns an image hash, rather than a Last.fm
// image array. Its web client resolves those hashes through /api/image/:hash.
func (l *sonosphere) publicAlbumCover(ctx context.Context, artist, album string) string {
	if err := l.wait(ctx); err != nil {
		return ""
	}
	endpoint, err := url.Parse(l.endpoint)
	if err != nil {
		return ""
	}
	endpoint.Path = "/api/album"
	endpoint.RawQuery = url.Values{"artist": {artist}, "album": {album}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return ""
	}
	resp, err := l.http.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode == 429 {
		l.cooldown(resp.Header.Get("Retry-After"))
	}
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	var result struct {
		Title  string `json:"title"`
		Artist string `json:"artist"`
		Image  string `json:"image"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&result) != nil {
		return ""
	}
	if !strings.EqualFold(strings.TrimSpace(result.Title), strings.TrimSpace(album)) || !strings.EqualFold(strings.TrimSpace(result.Artist), strings.TrimSpace(artist)) {
		return ""
	}
	if len(result.Image) != 32 {
		return ""
	}
	for _, c := range result.Image {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return ""
		}
	}
	endpoint.Path = "/api/image/" + result.Image
	endpoint.RawQuery = ""
	if safeImageURL(endpoint.String()) {
		return endpoint.String()
	}
	return ""
}

func (l *sonosphere) readParameters(ctx context.Context, method string, params url.Values, target any) error {
	return l.callAPI(ctx, method, params, false, target)
}

func (l *sonosphere) downloadCover(ctx context.Context, raw string) image.Image {
	raw = chart.ArtworkURL(raw)
	if !safeImageURL(raw) {
		return nil
	}
	key := coverCacheKey{client: l, url: raw}
	downloadedCovers.Lock()
	cached, ok := downloadedCovers.entries[key]
	downloadedCovers.Unlock()
	if ok && time.Now().Before(cached.expires) && ctx.Err() == nil {
		return cached.image
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil
	}
	client := *l.http
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if !safeImageURL(req.URL.String()) || len(via) >= 5 {
			return fmt.Errorf("invalid cover redirect")
		}
		if l.http.CheckRedirect != nil {
			return l.http.CheckRedirect(req, via)
		}
		return nil
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, (5<<20)+1))
	if err != nil || len(data) > 5<<20 {
		return nil
	}
	config, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || config.Width <= 0 || config.Height <= 0 || config.Width > 16_000_000/config.Height {
		return nil
	}
	cover, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil
	}
	// Retain only display-sized artwork, bounding the cache's memory footprint.
	if cover.Bounds().Dx() > 480 || cover.Bounds().Dy() > 480 {
		thumbnail := image.NewRGBA(image.Rect(0, 0, 480, 480))
		draw.ApproxBiLinear.Scale(thumbnail, thumbnail.Bounds(), cover, cover.Bounds(), draw.Src, nil)
		cover = thumbnail
	}
	downloadedCovers.Lock()
	if len(downloadedCovers.entries) >= 128 {
		for key := range downloadedCovers.entries {
			delete(downloadedCovers.entries, key)
			break
		}
	}
	downloadedCovers.entries[key] = coverCacheEntry{image: cover, expires: time.Now().Add(time.Hour)}
	downloadedCovers.Unlock()
	return cover
}

func (a *application) chartCommand(ctx context.Context, username, argument string) commandReply {
	argument, options := parseChartOptions(argument)
	return a.chartCommandWithOptions(ctx, username, argument, options)
}

func (a *application) chartCommandWithOptions(ctx context.Context, username, argument string, options ChartOptions) commandReply {
	width, height, period, err := artistChartOptions(argument)
	if err != nil {
		return commandReply{content: err.Error()}
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	limit := width * height
	if options.SkipMissingCovers {
		limit = min(900, limit*4)
	}
	entries, err := a.albumChartEntries(ctx, username, period, limit, options.Artist)
	if err != nil {
		return storageFailure(err)
	}
	if len(entries) == 0 {
		return commandReply{content: "No cached albums for that period. Run /update first."}
	}
	a.populateChartArtwork(ctx, username, entries, false)
	images := a.albumChartImages(ctx, entries)
	if ctx.Err() != nil {
		return commandReply{content: "Chart generation timed out or was canceled. Try a smaller chart."}
	}
	if options.SkipMissingCovers {
		entries, images = compactChartCovers(entries, images, width*height)
		if len(entries) == 0 {
			return commandReply{content: "No album covers available for that period."}
		}
	}
	height = compactChartHeight(width, height, len(entries))
	canvas, _ := renderChart(width, height, entries, images, options, false)
	var output bytes.Buffer
	if err = png.Encode(&output, canvas); err != nil {
		return commandReply{content: "Could not encode chart."}
	}
	return commandReply{content: username + " — " + period.label, files: []generatedFile{{name: "chart.png", data: output.Bytes()}}}
}

func (a *application) albumChartEntries(ctx context.Context, username string, period timeRange, limit int, artist string) ([]chartEntry, error) {
	rows, err := a.store.db.QueryContext(ctx, `SELECT album,artist,COUNT(*) n FROM effective_listens
		WHERE username=? AND album<>'' AND listened_at>=? AND listened_at<?
		AND (?='' OR artist = ? COLLATE NOCASE)
		GROUP BY artist,album ORDER BY n DESC,artist,album LIMIT ?`,
		username, period.from, period.to, strings.TrimSpace(artist), strings.TrimSpace(artist), limit)
	if err != nil {
		return nil, err
	}
	var entries []chartEntry
	for rows.Next() {
		var entry chartEntry
		if err = rows.Scan(&entry.name, &entry.artist, &entry.plays); err != nil {
			break
		}
		entries = append(entries, entry)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return nil, err
	}
	return entries, nil
}

func (a *application) albumChartImages(ctx context.Context, entries []chartEntry) []image.Image {
	// A bounded worker pool keeps concurrent image fetches from exhausting sockets.
	images := make([]image.Image, len(entries))
	jobs := make(chan int, len(entries))
	var group sync.WaitGroup
	for i := range entries {
		jobs <- i
	}
	close(jobs)
	for worker := 0; worker < 8; worker++ {
		group.Add(1)
		go func() {
			defer group.Done()
			for i := range jobs {
				if ctx.Err() != nil {
					return
				}
				cover := entries[i].cover
				if cover == "" {
					cover = a.music.albumCover(ctx, entries[i].artist, entries[i].name)
				}
				if original := a.music.downloadCover(ctx, cover); original != nil {
					thumbnail := image.NewRGBA(image.Rect(0, 0, 300, 300))
					draw.CatmullRom.Scale(thumbnail, thumbnail.Bounds(), original, original.Bounds(), draw.Src, nil)
					images[i] = thumbnail
				}
			}
		}()
	}
	group.Wait()
	return images
}
