package application

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"strings"
	"time"

	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

var visualCommands = []struct{ name, description string }{
	{"iceberg", "Rank your cached artists by actual Sonosphere listener popularity."},
	{"artistchart", "Generate an artist-image chart: 3x3 weekly (up to 225 cells)."},
	{"chart", "Generate an album-cover chart: 3x3 weekly (up to 225 cells)."},
	{"receipt", "Generate a receipt image of your top cached tracks."},
	{"graph", "Generate a monthly listening-history graph from cached plays."},
}

func isVisualCommand(name string) bool {
	for _, item := range visualCommands {
		if item.name == name {
			return true
		}
	}
	return false
}

var visualFont = func() *opentype.Font {
	face, err := opentype.Parse(goregular.TTF)
	if err != nil {
		panic(err)
	}
	return face
}()

func drawLabel(canvas *image.RGBA, x, y int, text string, ink color.Color) {
	drawLabelFit(canvas, x, y, canvas.Bounds().Max.X-x-16, text, ink)
}

func drawLabelFit(canvas *image.RGBA, x, y, width int, text string, ink color.Color) {
	face, err := opentype.NewFace(visualFont, &opentype.FaceOptions{Size: 14, DPI: 72, Hinting: font.HintingFull})
	if err != nil {
		return
	}
	defer face.Close()
	runes := []rune(text)
	for len(runes) > 0 && font.MeasureString(face, text).Ceil() > width {
		runes = runes[:len(runes)-1]
		text = string(runes) + "…"
	}
	drawer := font.Drawer{Dst: canvas, Src: image.NewUniform(ink), Face: face, Dot: fixed.P(x, y)}
	drawer.DrawString(text)
}

func (a *application) visualCommand(ctx context.Context, username, command, argument string) commandReply {
	if command == "iceberg" {
		return a.iceberg(ctx, username, argument)
	}
	if command == "artistchart" {
		return a.artistChart(ctx, username, argument)
	}
	if !isVisualCommand(command) {
		return commandReply{content: "Unknown visual command."}
	}
	if command == "chart" {
		return a.chartCommand(ctx, username, argument)
	}
	period, err := parsePeriod(argument, time.Now())
	if err != nil {
		return commandReply{content: err.Error()}
	}
	canvas := image.NewRGBA(image.Rect(0, 0, 720, 700))
	for y := 0; y < 700; y++ {
		for x := 0; x < 720; x++ {
			canvas.SetRGBA(x, y, color.RGBA{248, 245, 234, 255})
		}
	}
	ink := color.RGBA{30, 30, 35, 255}
	drawLabel(canvas, 28, 35, "SONOSPHERE / "+strings.ToUpper(command), ink)
	drawLabel(canvas, 28, 60, username+" / "+period.label, ink)
	query := `SELECT artist||' - '||track,COUNT(*) n FROM effective_listens WHERE username=? AND listened_at>=? AND listened_at<? GROUP BY artist,track ORDER BY n DESC,artist,track LIMIT 30`
	if command == "graph" {
		query = `SELECT strftime('%Y-%m',listened_at,'unixepoch'),COUNT(*) n FROM effective_listens WHERE username=? AND listened_at>=? AND listened_at<? GROUP BY 1 ORDER BY 1 DESC LIMIT 24`
	}
	rows, err := a.store.db.QueryContext(ctx, query, username, period.from, period.to)
	if err != nil {
		return storageFailure(err)
	}
	type entry struct {
		name  string
		count int
	}
	var entries []entry
	largest := 1
	for rows.Next() {
		var item entry
		if err = rows.Scan(&item.name, &item.count); err != nil {
			break
		}
		entries = append(entries, item)
		largest = max(largest, item.count)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return storageFailure(err)
	}
	if len(entries) == 0 {
		return commandReply{content: "No cached listens for that period. Run /update first."}
	}
	for i, item := range entries {
		y := 100 + i*19
		if command == "graph" {
			width := int(float64(item.count) / float64(largest) * 480)
			for by := y - 12; by < y+2; by++ {
				for x := 150; x < 150+width; x++ {
					canvas.SetRGBA(x, by, color.RGBA{110, 128, 232, 255})
				}
			}
			drawLabel(canvas, 28, y, item.name, ink)
			drawLabel(canvas, 640, y, fmt.Sprint(item.count), ink)
		} else {
			name := []rune(item.name)
			if len(name) > 77 {
				name = append(name[:74], '.', '.', '.')
			}
			drawLabelFit(canvas, 28, y, 600, fmt.Sprintf("%02d  %s", i+1, string(name)), ink)
			drawLabel(canvas, 660, y, fmt.Sprint(item.count), ink)
		}
	}
	drawLabel(canvas, 28, 665, "Based on cached history / sonosphere.fm", ink)
	var buffer bytes.Buffer
	if err = png.Encode(&buffer, canvas); err != nil {
		return commandReply{content: "Could not render the image."}
	}
	scope := "Top 30 tracks"
	if command == "graph" {
		scope = "Most recent 24 active months (UTC); months without cached plays are omitted"
	}
	return commandReply{content: username + " — " + period.label + "\n" + scope, files: []generatedFile{{name: command + ".png", data: buffer.Bytes()}}}
}

type generatedFile struct {
	name string
	data []byte
}
