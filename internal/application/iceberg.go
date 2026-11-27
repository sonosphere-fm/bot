package application

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	icebergMaxArtists = 50
	icebergWorkers    = 4
	icebergFetchLimit = 20 * time.Second
	icebergCallLimit  = 4 * time.Second
)

// A bare count or size=N selects artists, not pixel dimensions. Calendar years
// remain period tokens; size= is unambiguous when specifying a calendar period.
func icebergOptions(argument string) (int, timeRange, error) {
	size, hasSize := 25, false
	var periodFields []string
	for _, field := range strings.Fields(strings.ToLower(argument)) {
		value := strings.TrimPrefix(field, "size=")
		n, err := strconv.Atoi(value)
		isYear := err == nil && n >= 1900 && n <= time.Now().Year()
		if !strings.HasPrefix(field, "size=") && (err != nil || isYear) {
			periodFields = append(periodFields, field)
			continue
		}
		if hasSize || err != nil || n < 1 || n > icebergMaxArtists {
			return 0, timeRange{}, fmt.Errorf("use one iceberg size from 1–50, e.g. weekly size=25")
		}
		size, hasSize = n, true
	}
	period, err := parsePeriod(strings.Join(periodFields, " "), time.Now())
	return size, period, err
}

type icebergArtist struct {
	name      string
	plays     int
	listeners uint64
	known     bool
}

// stats.listeners can be a JSON string or integer. An absent, null, negative,
// fractional, or overflowing value is unavailable; a reported zero is valid.
func (l *sonosphere) icebergListeners(ctx context.Context, artist string) (uint64, bool) {
	ctx, cancel := context.WithTimeout(ctx, icebergCallLimit)
	defer cancel()
	var response struct {
		Error  int `json:"error"`
		Artist struct {
			Stats struct {
				Listeners json.RawMessage `json:"listeners"`
			} `json:"stats"`
		} `json:"artist"`
	}
	err := l.readParameters(ctx, "artist.getInfo", url.Values{"artist": {artist}}, &response)
	if err != nil || response.Error != 0 {
		return 0, false
	}
	raw := strings.TrimSpace(string(response.Artist.Stats.Listeners))
	if strings.HasPrefix(raw, `"`) {
		if json.Unmarshal(response.Artist.Stats.Listeners, &raw) != nil {
			return 0, false
		}
	}
	if raw == "" || strings.IndexFunc(raw, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
		return 0, false
	}
	n, err := strconv.ParseUint(raw, 10, 64)
	return n, err == nil
}

func (a *application) icebergFetch(ctx context.Context, entries []chartEntry) []icebergArtist {
	artists := make([]icebergArtist, len(entries))
	jobs := make(chan int, len(entries))
	for i, entry := range entries {
		artists[i] = icebergArtist{name: entry.artist, plays: entry.plays}
		jobs <- i
	}
	close(jobs)

	var group sync.WaitGroup
	for worker := 0; worker < min(icebergWorkers, len(entries)); worker++ {
		group.Add(1)
		go func() {
			defer group.Done()
			for i := range jobs {
				if ctx.Err() != nil {
					return
				}
				artists[i].listeners, artists[i].known = a.music.icebergListeners(ctx, artists[i].name)
			}
		}()
	}
	group.Wait()
	// Unknown statistics never participate in the popularity ranking.
	sort.SliceStable(artists, func(i, j int) bool {
		left, right := artists[i], artists[j]
		if left.known != right.known {
			return left.known
		}
		if left.listeners != right.listeners {
			return left.listeners > right.listeners
		}
		return left.name < right.name
	})
	return artists
}

var icebergTierLabels = [...]string{
	"SURFACE / 1,000,000+ listeners",
	"SHALLOWS / 100,000–999,999 listeners",
	"DEPTHS / 10,000–99,999 listeners",
	"DEEP WATER / 1,000–9,999 listeners",
	"ABYSS / 0–999 listeners",
	"UNAVAILABLE / listener count not reported or lookup failed",
}

func icebergTier(artist icebergArtist) int {
	if !artist.known {
		return 5
	}
	for i, threshold := range []uint64{1_000_000, 100_000, 10_000, 1_000} {
		if artist.listeners >= threshold {
			return i
		}
	}
	return 4
}

func icebergLabel(text string, limit int) string {
	text = strings.Join(strings.Fields(text), " ")
	runes := []rune(text)
	if len(runes) > limit {
		return string(runes[:limit-3]) + "..."
	}
	return text
}

func renderIceberg(username, period string, artists []icebergArtist) *image.RGBA {
	var tiers [6][]icebergArtist
	for _, artist := range artists {
		tier := icebergTier(artist)
		tiers[tier] = append(tiers[tier], artist)
	}
	const width, rowHeight = 1000, 22
	height := 126
	for _, tier := range tiers {
		height += 44 + max(1, len(tier))*rowHeight
	}
	canvas := image.NewRGBA(image.Rect(0, 0, width, height))
	draw.Draw(canvas, canvas.Bounds(), image.NewUniform(color.RGBA{12, 24, 40, 255}), image.Point{}, draw.Src)
	drawLabel(canvas, 24, 30, "SONOSPHERE / LISTENING ICEBERG", color.White)
	drawLabel(canvas, 24, 53, icebergLabel(username, 60)+" / "+period, color.White)
	drawLabel(canvas, 24, 76, "Top cached artists by plays; depth ranked by global artist.getInfo listeners", color.White)
	y := 94
	for i, tier := range tiers {
		bottom := y + 44 + max(1, len(tier))*rowHeight
		shade := color.RGBA{uint8(44 - i*5), uint8(86 - i*10), uint8(116 - i*12), 255}
		draw.Draw(canvas, image.Rect(16, y, width-16, bottom-4), image.NewUniform(shade), image.Point{}, draw.Src)
		drawLabel(canvas, 28, y+20, icebergTierLabels[i], color.White)
		if len(tier) == 0 {
			drawLabel(canvas, 40, y+44, "No artists in this tier", color.White)
		}
		for j, artist := range tier {
			baseline := y + 44 + j*rowHeight
			drawLabelFit(canvas, 40, baseline, 446, artist.name, color.White)
			stats := "listeners unavailable"
			if artist.known {
				stats = fmt.Sprintf("%d listeners", artist.listeners)
			}
			drawLabel(canvas, 510, baseline, stats, color.White)
			drawLabel(canvas, 840, baseline, fmt.Sprintf("%d plays", artist.plays), color.White)
		}
		y = bottom
	}
	drawLabel(canvas, 24, height-12, "Global listener counts are not period-specific. Unavailable counts are not estimated.", color.White)
	return canvas
}

func (a *application) iceberg(ctx context.Context, username, argument string) commandReply {
	size, period, err := icebergOptions(argument)
	if err != nil {
		return commandReply{content: err.Error()}
	}
	fetchCtx, cancel := context.WithTimeout(ctx, icebergFetchLimit)
	defer cancel()
	entries, err := a.artistChartEntries(fetchCtx, username, period, size)
	if err != nil {
		return storageFailure(err)
	}
	if len(entries) == 0 {
		return commandReply{content: "No cached artists for that period. Run /update first."}
	}
	artists := a.icebergFetch(fetchCtx, entries)
	if ctx.Err() != nil {
		return commandReply{content: "Iceberg generation timed out or was canceled."}
	}
	var output bytes.Buffer
	if err := png.Encode(&output, renderIceberg(username, period.label, artists)); err != nil {
		return commandReply{content: "Could not encode iceberg image."}
	}
	if ctx.Err() != nil {
		return commandReply{content: "Iceberg generation timed out or was canceled."}
	}
	return commandReply{
		content: username + " — " + period.label,
		files:   []generatedFile{{name: "iceberg.png", data: output.Bytes()}},
	}
}
