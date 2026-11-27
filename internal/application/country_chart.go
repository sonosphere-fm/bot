package application

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"sort"
	"strings"
	"sync"
	"time"
)

//go:embed assets/world-map.geojson
var countryChartGeometry []byte

type countryMapFeature struct {
	code     string
	polygons [][][][2]float64
}

var countryMapCache struct {
	sync.Once
	features []countryMapFeature
	err      error
}

func countryMapFeatures() ([]countryMapFeature, error) {
	countryMapCache.Do(func() {
		countryMapCache.features, countryMapCache.err = decodeCountryMap(countryChartGeometry)
	})
	return countryMapCache.features, countryMapCache.err
}

func decodeCountryMap(data []byte) ([]countryMapFeature, error) {
	var collection struct {
		Features []struct {
			Properties struct {
				ISO string `json:"ISO_A2"`
				EH  string `json:"ISO_A2_EH"`
			} `json:"properties"`
			Geometry struct {
				Type        string          `json:"type"`
				Coordinates json.RawMessage `json:"coordinates"`
			} `json:"geometry"`
		} `json:"features"`
	}
	if err := json.Unmarshal(data, &collection); err != nil {
		return nil, err
	}
	var features []countryMapFeature
	for _, item := range collection.Features {
		feature := countryMapFeature{code: item.Properties.EH}
		if len(feature.code) != 2 {
			feature.code = item.Properties.ISO
		}
		var err error
		switch item.Geometry.Type {
		case "Polygon":
			var polygon [][][2]float64
			err = json.Unmarshal(item.Geometry.Coordinates, &polygon)
			feature.polygons = [][][][2]float64{polygon}
		case "MultiPolygon":
			err = json.Unmarshal(item.Geometry.Coordinates, &feature.polygons)
		default:
			return nil, fmt.Errorf("unsupported world map geometry")
		}
		if err != nil {
			return nil, err
		}
		features = append(features, feature)
	}
	if len(features) == 0 {
		return nil, fmt.Errorf("empty world map geometry")
	}
	return features, nil
}

type countryChartPalette struct {
	background, water, land, border, text, low, high color.RGBA
}

var countryChartThemes = map[string]countryChartPalette{
	"dark":      {color.RGBA{18, 21, 29, 255}, color.RGBA{25, 34, 46, 255}, color.RGBA{62, 71, 82, 255}, color.RGBA{28, 34, 43, 255}, color.RGBA{235, 240, 246, 255}, color.RGBA{57, 102, 119, 255}, color.RGBA{88, 235, 185, 255}},
	"light":     {color.RGBA{248, 246, 240, 255}, color.RGBA{225, 235, 241, 255}, color.RGBA{204, 207, 204, 255}, color.RGBA{246, 246, 240, 255}, color.RGBA{30, 44, 53, 255}, color.RGBA{154, 199, 183, 255}, color.RGBA{13, 100, 81, 255}},
	"ocean":     {color.RGBA{8, 28, 45, 255}, color.RGBA{12, 44, 66, 255}, color.RGBA{47, 79, 95, 255}, color.RGBA{12, 44, 66, 255}, color.RGBA{218, 246, 250, 255}, color.RGBA{25, 112, 153, 255}, color.RGBA{108, 243, 237, 255}},
	"synthwave": {color.RGBA{27, 12, 45, 255}, color.RGBA{39, 18, 65, 255}, color.RGBA{79, 51, 101, 255}, color.RGBA{27, 12, 45, 255}, color.RGBA{251, 229, 255, 255}, color.RGBA{107, 64, 182, 255}, color.RGBA{255, 79, 180, 255}},
}

func countryChartOptions(argument string, now time.Time) (timeRange, string, error) {
	theme, hasTheme := "dark", false
	var fields []string
	for _, field := range strings.Fields(strings.ToLower(argument)) {
		candidate := strings.TrimPrefix(field, "theme=")
		_, valid := countryChartThemes[candidate]
		if !valid && !strings.HasPrefix(field, "theme=") {
			fields = append(fields, field)
			continue
		}
		if !valid || hasTheme {
			return timeRange{}, "", fmt.Errorf("use one theme: dark, light, ocean, or synthwave")
		}
		theme, hasTheme = candidate, true
	}
	periodName := strings.Join(fields, " ")
	if periodName == "" {
		periodName = "weekly"
	}
	period, err := parsePeriod(periodName, now)
	return period, theme, err
}

type countryChartCoverage struct {
	total, sampled, known, mapped, artists, resolved int
}

func (c countryChartCoverage) summary() string {
	return fmt.Sprintf("Mapped %d/%d plays; known country %d; unknown/failed %d; unsampled %d; known but off-map %d. Country coverage: %d/%d sampled artists (top %d).",
		c.mapped, c.total, c.known, c.sampled-c.known, c.total-c.sampled, c.known-c.mapped, c.resolved, c.artists, metadataArtistLimit)
}

func (a *application) countryChart(ctx context.Context, username, argument string) commandReply {
	period, theme, err := countryChartOptions(argument, time.Now())
	if err != nil {
		return commandReply{content: err.Error()}
	}
	features, err := countryMapFeatures()
	if err != nil {
		return commandReply{content: "Could not load world map geometry."}
	}
	requestCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	scores, coverage, err := a.countryChartScores(requestCtx, username, period, features)
	if err != nil {
		return storageFailure(err)
	}
	if ctx.Err() != nil {
		return commandReply{content: "Country chart was canceled."}
	}
	if coverage.total == 0 {
		return commandReply{content: "No cached plays for that period. Run /update first."}
	}
	canvas := renderCountryChart(features, scores, theme, shortText(username, 80)+" - "+period.label, coverage)
	var output bytes.Buffer
	if err := png.Encode(&output, canvas); err != nil {
		return commandReply{content: "Could not encode country chart."}
	}
	return commandReply{
		content: fmt.Sprintf("%s • %s • %s\n%s\nArtist country: MusicBrainz via Sonosphere MBIDs; not listener nationality. Missing, failed and unfinished lookups remain unknown.", username, period.label, theme, coverage.summary()),
		files:   []generatedFile{{name: "country-chart.png", data: output.Bytes()}},
	}
}

func (a *application) countryChartScores(ctx context.Context, username string, period timeRange, features []countryMapFeature) (map[string]int, countryChartCoverage, error) {
	var coverage countryChartCoverage
	err := a.store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM effective_listens
		WHERE username=? AND listened_at>=? AND listened_at<?`, username, period.from, period.to).Scan(&coverage.total)
	if err != nil {
		return nil, coverage, err
	}
	rows, err := a.store.db.QueryContext(ctx, `SELECT MIN(trim(artist)),COUNT(*) n FROM effective_listens
		WHERE username=? AND listened_at>=? AND listened_at<? AND trim(artist)<>''
		GROUP BY lower(trim(artist)) ORDER BY n DESC,MIN(trim(artist)) LIMIT ?`, username, period.from, period.to, metadataArtistLimit)
	if err != nil {
		return nil, coverage, err
	}
	var artists []chartEntry
	for rows.Next() {
		var entry chartEntry
		if err = rows.Scan(&entry.artist, &entry.plays); err != nil {
			break
		}
		artists = append(artists, entry)
		coverage.sampled += entry.plays
	}
	rowErr := rows.Err()
	rows.Close() // Cache helpers need the store's single connection.
	if err != nil {
		return nil, coverage, err
	}
	if rowErr != nil {
		return nil, coverage, rowErr
	}
	coverage.artists = len(artists)
	mappable := make(map[string]bool)
	for _, feature := range features {
		mappable[feature.code] = true
	}
	scores := make(map[string]int)
	for _, entry := range artists {
		if ctx.Err() != nil {
			break
		}
		data, err := a.loadArtistMetadata(ctx, entry.artist, true)
		code := strings.ToUpper(strings.TrimSpace(data.Country))
		if err != nil || len(code) != 2 || strings.Trim(code, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") != "" {
			continue
		}
		coverage.known += entry.plays
		coverage.resolved++
		if mappable[code] {
			scores[code] += entry.plays
			coverage.mapped += entry.plays
		}
	}
	return scores, coverage, nil
}

func countryChartColor(plays, maximum int, palette countryChartPalette) color.RGBA {
	if plays <= 0 || maximum <= 0 {
		return palette.land
	}
	weight := math.Log1p(float64(plays)) / math.Log1p(float64(maximum))
	mix := func(a, b uint8) uint8 { return uint8(math.Round(float64(a) + weight*(float64(b)-float64(a)))) }
	return color.RGBA{mix(palette.low.R, palette.high.R), mix(palette.low.G, palette.high.G), mix(palette.low.B, palette.high.B), 255}
}

func countryChartPoint(point [2]float64) (float64, float64) {
	return 24 + (point[0]+180)*3.2, 100 + (90-point[1])*3.2
}

// Even/odd scan conversion preserves interior lakes and polygon holes regardless
// of ring orientation. Each MultiPolygon member is filled independently.
func fillCountryPolygon(canvas *image.RGBA, polygon [][][2]float64, ink color.RGBA) {
	minY, maxY := 676, 100
	for _, ring := range polygon {
		for _, point := range ring {
			_, y := countryChartPoint(point)
			minY, maxY = min(minY, int(math.Floor(y))), max(maxY, int(math.Ceil(y)))
		}
	}
	var intersections []float64
	for y := max(100, minY); y < min(676, maxY); y++ {
		intersections = intersections[:0]
		scan := float64(y) + 0.5
		for _, ring := range polygon {
			for i := 0; i < len(ring); i++ {
				x1, y1 := countryChartPoint(ring[i])
				x2, y2 := countryChartPoint(ring[(i+1)%len(ring)])
				if (y1 > scan) != (y2 > scan) {
					intersections = append(intersections, x1+(scan-y1)*(x2-x1)/(y2-y1))
				}
			}
		}
		sort.Float64s(intersections)
		for i := 0; i+1 < len(intersections); i += 2 {
			left := max(24, int(math.Ceil(intersections[i]-0.5)))
			right := min(1176, int(math.Ceil(intersections[i+1]-0.5)))
			draw.Draw(canvas, image.Rect(left, y, right, y+1), image.NewUniform(ink), image.Point{}, draw.Src)
		}
	}
}

func outlineCountryPolygon(canvas *image.RGBA, polygon [][][2]float64, ink color.RGBA) {
	for _, ring := range polygon {
		for i := 0; i < len(ring); i++ {
			x1, y1 := countryChartPoint(ring[i])
			x2, y2 := countryChartPoint(ring[(i+1)%len(ring)])
			steps := max(1, int(math.Ceil(max(math.Abs(x2-x1), math.Abs(y2-y1)))))
			for step := 0; step <= steps; step++ {
				t := float64(step) / float64(steps)
				x, y := int(x1+t*(x2-x1)), int(y1+t*(y2-y1))
				if image.Pt(x, y).In(image.Rect(24, 100, 1176, 676)) {
					canvas.SetRGBA(x, y, ink)
				}
			}
		}
	}
}

func renderCountryChart(features []countryMapFeature, scores map[string]int, theme, title string, coverage countryChartCoverage) *image.RGBA {
	palette, ok := countryChartThemes[theme]
	if !ok {
		palette = countryChartThemes["dark"]
	}
	canvas := image.NewRGBA(image.Rect(0, 0, 1200, 820))
	draw.Draw(canvas, canvas.Bounds(), image.NewUniform(palette.background), image.Point{}, draw.Src)
	draw.Draw(canvas, image.Rect(24, 100, 1176, 676), image.NewUniform(palette.water), image.Point{}, draw.Src)
	drawLabel(canvas, 24, 30, "ARTIST COUNTRY / WORLD MAP", palette.text)
	drawLabel(canvas, 24, 55, title, palette.text)
	maximum := 0
	for _, plays := range scores {
		maximum = max(maximum, plays)
	}
	for _, feature := range features {
		for _, polygon := range feature.polygons {
			fillCountryPolygon(canvas, polygon, countryChartColor(scores[feature.code], maximum, palette))
		}
	}
	for _, feature := range features {
		for _, polygon := range feature.polygons {
			outlineCountryPolygon(canvas, polygon, palette.border)
		}
	}
	draw.Draw(canvas, image.Rect(24, 700, 42, 714), image.NewUniform(palette.land), image.Point{}, draw.Src)
	drawLabel(canvas, 50, 712, "No mapped plays", palette.text)
	if maximum == 0 {
		drawLabel(canvas, 240, 712, "No mapped country metadata", palette.text)
	} else {
		for x := 0; x < 240; x++ {
			weight := float64(x) / 239
			plays := int(math.Round(math.Expm1(weight * math.Log1p(float64(maximum)))))
			ink := countryChartColor(max(1, plays), maximum, palette)
			draw.Draw(canvas, image.Rect(240+x, 700, 241+x, 714), image.NewUniform(ink), image.Point{}, draw.Src)
		}
		drawLabel(canvas, 490, 712, fmt.Sprintf("1 - %d plays (log scale)", maximum), palette.text)
	}
	drawLabel(canvas, 24, 744, fmt.Sprintf("Mapped %d/%d plays | Known %d | Unknown/failed %d | Unsampled %d | Off-map %d", coverage.mapped, coverage.total, coverage.known, coverage.sampled-coverage.known, coverage.total-coverage.sampled, coverage.known-coverage.mapped), palette.text)
	drawLabel(canvas, 24, 768, fmt.Sprintf("Country coverage: %d/%d sampled artists (top %d). Artist origin, not listener nationality.", coverage.resolved, coverage.artists, metadataArtistLimit), palette.text)
	drawLabel(canvas, 24, 798, "Artist countries: MusicBrainz via Sonosphere MBIDs. Geometry credits and license: assets/README.md", palette.text)
	return canvas
}
