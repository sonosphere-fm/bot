package application

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestPixelSkipsMissingAndBrokenCovers(t *testing.T) {
	app := testApp(t, func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected request") })
	items := historyFixture(3)
	for i := range items {
		items[i].Metadata.Album = fmt.Sprintf("Album %d", i)
	}
	if err := app.store.saveListens(context.Background(), "cat", items); err != nil {
		t.Fatal(err)
	}
	lookups := 0
	data := coverBytes(t, "png")
	app.music.http = &http.Client{Transport: chartTransport(func(r *http.Request) (*http.Response, error) {
		body := ""
		if r.URL.Query().Get("method") == "album.getInfo" {
			lookups++
			switch lookups {
			case 1:
				body = `{"album":{"image":[]}}`
			case 2:
				body = `{"album":{"image":[{"#text":"https://covers.example/broken"}]}}`
			default:
				body = `{"album":{"image":[{"#text":"https://covers.example/good"}]}}`
			}
		} else if r.URL.Path == "/good" {
			body = string(data)
		} else {
			body = "not an image"
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})}
	reply := app.startPixel(context.Background(), "channel", "cat")
	if len(reply.files) != 1 || lookups != 3 {
		t.Fatalf("did not skip unusable artwork: lookups=%d reply=%+v", lookups, reply)
	}
	var count int
	if err := app.store.db.QueryRow("SELECT COUNT(*) FROM games WHERE channel_id='channel'").Scan(&count); err != nil || count != 1 {
		t.Fatalf("game not persisted count=%d err=%v", count, err)
	}
}

func TestPixelNativeSonosphereArtwork(t *testing.T) {
	app := testApp(t, func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected request") })
	app.music.endpoint = "https://sonosphere.fm/2.0/"
	item := historyFixture(1)
	item[0].Metadata.Album = "Icedancer"
	item[0].Metadata.Artist = "Bladee"
	if err := app.store.saveListens(context.Background(), "cat", item); err != nil {
		t.Fatal(err)
	}
	data := coverBytes(t, "png")
	app.music.http = &http.Client{Transport: chartTransport(func(r *http.Request) (*http.Response, error) {
		body := `{"album":{"image":[]}}`
		switch r.URL.Path {
		case "/api/album":
			if r.URL.Query().Get("artist") != "Bladee" || r.URL.Query().Get("album") != "Icedancer" {
				t.Error("wrong native album lookup")
			}
			body = `{"title":"Icedancer","artist":"Bladee","image":"8b65d20c01fd1f51fad837050ba2154d"}`
		case "/api/image/8b65d20c01fd1f51fad837050ba2154d":
			body = string(data)
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})}
	if reply := app.startPixel(context.Background(), "native", "cat"); len(reply.files) != 1 {
		t.Fatalf("native artwork not rendered: %+v", reply)
	}
}

func TestGameExpirationAndEmptyAnswers(t *testing.T) {
	app := testApp(t, func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected request") })
	ctx := context.Background()
	for _, started := range []int64{time.Now().Add(-gameLifetime).Unix(), time.Now().Add(time.Hour).Unix()} {
		if _, err := app.store.db.Exec(`INSERT INTO games(channel_id,answer,kind,artist,cover,hints,started_at) VALUES('expired','Artist','jumble','','',0,?)`, started); err != nil {
			t.Fatal(err)
		}
		if app.checkGuess(ctx, "expired", "1", "Artist") != "" {
			t.Fatal("expired or future game awarded a win")
		}
		var count int
		if err := app.store.db.QueryRow("SELECT COUNT(*) FROM games WHERE channel_id='expired'").Scan(&count); err != nil || count != 0 {
			t.Fatalf("stale game remains: %d, %v", count, err)
		}
	}
	if _, err := app.store.db.Exec(`INSERT INTO games(channel_id,answer,kind,artist,cover,hints,started_at) VALUES('empty','!!!','jumble','','',0,?)`, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	if app.checkGuess(ctx, "empty", "1", "???") != "" {
		t.Fatal("empty normalized answer awarded a win")
	}
}

func TestJumbleUnicodeHintsAndShuffle(t *testing.T) {
	app := &application{}
	for i := 0; i < 100; i++ {
		reply := app.renderGame(context.Background(), "jumble", "A\u0301BC", "", 1)
		if !strings.Contains(reply.content, "Starts with: A\u0301") {
			t.Fatalf("combining mark separated in hint: %q", reply.content)
		}
		parts := strings.Split(reply.content, "**")
		if len(parts) < 3 || normalizedAnswer(parts[1]) == normalizedAnswer("A\u0301BC") {
			t.Fatalf("answer revealed: %q", reply.content)
		}
	}
	for _, answer := range []string{"", "!!!", "AAAA", strings.Repeat("a", 151)} {
		if reply := app.renderGame(context.Background(), "jumble", answer, "", -1); strings.HasPrefix(reply.content, "Guess the artist") {
			t.Fatalf("unplayable name accepted: %q", answer)
		}
	}
}

func TestPixelHintBoundsAndFailedDownload(t *testing.T) {
	app := testApp(t, func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected request") })
	data := coverBytes(t, "png")
	app.music.http = &http.Client{Transport: chartTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(data)), Request: r}, nil
	})}
	for _, hints := range []int{-1, 0, int(^uint(0) >> 1)} {
		reply := app.renderGame(context.Background(), "pixel", "Album", "https://covers.example/album", hints)
		if len(reply.files) != 1 {
			t.Fatalf("no pixel image for hints=%d: %+v", hints, reply)
		}
		img, err := png.Decode(bytes.NewReader(reply.files[0].data))
		if err != nil || img.Bounds() != image.Rect(0, 0, 480, 480) {
			t.Fatalf("invalid pixel image: %v", err)
		}
	}
	if reply := app.renderGame(context.Background(), "pixel", "Album", "http://insecure.example/cover", 0); len(reply.files) != 0 {
		t.Fatal("failed download produced an image")
	}
}

func TestGameOptionsDoNotStartOrReplaceGames(t *testing.T) {
	app := testApp(t, func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected request") })
	ctx := context.WithValue(context.Background(), commandContextKey{}, commandContext{channel: "options"})
	for _, option := range []string{"hint", "reshuffle", "typo"} {
		app.gameCommand(ctx, "1", "cat", "jumble", option)
		var count int
		if err := app.store.db.QueryRow("SELECT COUNT(*) FROM games").Scan(&count); err != nil || count != 0 {
			t.Fatalf("option %q created game: %d %v", option, count, err)
		}
	}
	if _, err := app.store.db.Exec(`INSERT INTO games(channel_id,answer,kind,artist,cover,hints,started_at) VALUES('options','Artist','jumble','','',0,?)`, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	if reply := app.gameCommand(ctx, "1", "cat", "pixel", "stop"); !strings.Contains(reply.content, "/jumble stop") {
		t.Fatalf("wrong kind stopped game: %+v", reply)
	}
}

func TestJumbleWinnerIsAtomic(t *testing.T) {
	app := testApp(t, func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected request") })
	ctx := context.WithValue(context.Background(), commandContextKey{}, commandContext{channel: "channel", id: "1"})
	item := listen{Timestamp: 1700000000}
	item.Metadata.Artist = "King Geedorah"
	item.Metadata.Album = "Album"
	item.Metadata.Track = "Track"
	if err := app.store.saveListens(ctx, "cat", []listen{item}); err != nil {
		t.Fatal(err)
	}
	if reply := app.gameCommand(ctx, "1", "cat", "jumble", ""); !strings.Contains(reply.content, "Guess the artist") {
		t.Fatalf("game not started: %+v", reply)
	}
	if got := app.checkGuess(ctx, "channel", "1", "wrong"); got != "" {
		t.Fatal("wrong answer accepted")
	}
	if got := app.checkGuess(ctx, "channel", "1", "king geedorah"); got == "" {
		t.Fatal("correct answer rejected")
	}
	if got := app.checkGuess(ctx, "channel", "2", "king geedorah"); got != "" {
		t.Fatal("second winner allowed")
	}
	var wins int
	if err := app.store.db.QueryRow("SELECT wins FROM game_scores WHERE discord_id='1'").Scan(&wins); err != nil || wins != 1 {
		t.Fatalf("wins %d err %v", wins, err)
	}
}

func TestReceiptAndGraphImages(t *testing.T) {
	app := testApp(t, func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected request") })
	item := listen{Timestamp: 1700000000}
	item.Metadata.Artist = "Artist"
	item.Metadata.Track = "Track"
	if err := app.store.saveListens(context.Background(), "cat", []listen{item}); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"receipt", "graph"} {
		reply := app.visualCommand(context.Background(), "cat", command, "")
		if len(reply.files) != 1 {
			t.Fatalf("no image: %+v", reply)
		}
		config, err := png.DecodeConfig(bytes.NewReader(reply.files[0].data))
		if err != nil || config.Width != 720 {
			t.Fatalf("invalid image: %+v %v", config, err)
		}
	}
}

func TestRegistryFitsDiscordLimits(t *testing.T) {
	definitions := allCommands()
	if len(slashCommands()) > 100 {
		t.Fatalf("%d slash commands exceeds Discord limit", len(slashCommands()))
	}
	seen := map[string]bool{}
	for _, definition := range definitions {
		if seen[definition.name] {
			t.Errorf("duplicate %s", definition.name)
		}
		seen[definition.name] = true
		if len(definition.description) > 100 {
			t.Errorf("description too long: %s", definition.name)
		}
	}
}
