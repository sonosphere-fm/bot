package application

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"image"
	"image/png"
	"math/rand/v2"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/image/draw"
)

const gameLifetime = 10 * time.Minute
const maxGameHints = 80

var gameCommands = []struct{ name, description string }{
	{"jumble", "Guess a jumbled artist from your cached library; options: hint, reshuffle, stop, stats."},
	{"pixel", "Guess a pixelated album cover; options: hint, stop, stats."},
}

func isGameCommand(name string) bool {
	for _, item := range gameCommands {
		if item.name == name {
			return true
		}
	}
	return false
}

func normalizedAnswer(input string) string {
	var result strings.Builder
	for _, r := range strings.ToLower(input) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r) {
			result.WriteRune(r)
		}
	}
	return result.String()
}

var albumEditionSuffix = regexp.MustCompile(`(?i)\s*(?:[-–—:]\s*)?(?:[\[(]\s*)?(?:(?:\d{4}\s+)?remaster(?:ed)?(?:\s+\d{4})?|(?:\d+(?:st|nd|rd|th)?\s+)?anniversary(?:\s+edition)?|(?:super\s+)?deluxe(?:\s+edition)?|expanded(?:\s+edition)?|special\s+edition|bonus\s+(?:tracks?|edition))(?:\s*[\])])?\s*$`)

func albumAnswer(input string) string {
	input = strings.TrimSpace(input)
	for {
		stripped := strings.TrimSpace(albumEditionSuffix.ReplaceAllString(input, ""))
		if stripped == input || stripped == "" {
			break
		}
		input = stripped
	}
	return normalizedAnswer(input)
}

func matchesGameAnswer(kind, answer, guess string) bool {
	if len(guess) > 4096 || normalizedAnswer(answer) == "" {
		return false
	}
	if normalizedAnswer(answer) == normalizedAnswer(guess) {
		return true
	}
	return kind == "pixel" && albumAnswer(answer) != "" && albumAnswer(answer) == albumAnswer(guess)
}

func (a *application) gameCommand(ctx context.Context, id, username, command, argument string) commandReply {
	argument = strings.ToLower(strings.TrimSpace(argument))
	if !isGameCommand(command) {
		return commandReply{content: "Unknown game."}
	}
	if argument != "" && argument != "stats" && argument != "stop" && argument != "hint" && argument != "reshuffle" {
		return commandReply{content: "Use hint, reshuffle (jumble only), stop, or stats."}
	}
	caller, _ := ctx.Value(commandContextKey{}).(commandContext)
	if caller.channel == "" {
		return commandReply{content: "Games require a Discord channel."}
	}
	if argument == "stats" {
		var wins int
		err := a.store.db.QueryRowContext(ctx, "SELECT wins FROM game_scores WHERE discord_id=? AND kind=?", id, command).Scan(&wins)
		if err != nil && err != sql.ErrNoRows {
			return storageFailure(err)
		}
		return commandReply{content: fmt.Sprintf("You have won %d %s games.", wins, command)}
	}
	var answer, kind, artist, cover string
	var hints int
	var started int64
	err := a.store.db.QueryRowContext(ctx, "SELECT answer,kind,artist,cover,hints,started_at FROM games WHERE channel_id=?", caller.channel).Scan(&answer, &kind, &artist, &cover, &hints, &started)
	if err != nil && err != sql.ErrNoRows {
		return storageFailure(err)
	}
	now := time.Now().Unix()
	active := err == nil && started <= now && started > now-int64(gameLifetime/time.Second)
	if err == nil && !active {
		if _, err = a.store.db.ExecContext(ctx, "DELETE FROM games WHERE channel_id=? AND started_at=?", caller.channel, started); err != nil {
			return storageFailure(err)
		}
	}
	if argument == "stop" {
		if active && kind != command {
			return commandReply{content: "Use /" + kind + " stop to end the active game."}
		}
		_, err = a.store.db.ExecContext(ctx, "DELETE FROM games WHERE channel_id=?", caller.channel)
		if err != nil {
			return storageFailure(err)
		}
		if !active {
			return commandReply{content: "No active game."}
		}
		return commandReply{content: "Game ended. The answer was **" + shortText(answer, 150) + "**."}
	}
	if active {
		if kind != command {
			return commandReply{content: "A " + kind + " game is active. Use /" + kind + " hint or /" + kind + " stop."}
		}
		if argument == "reshuffle" && kind != "jumble" {
			return commandReply{content: "Reshuffle is only available for jumble games."}
		}
		if argument != "hint" && argument != "reshuffle" {
			return commandReply{content: "A game is already active. Guess in the channel or use hint/stop."}
		}
		if argument == "hint" {
			hints = min(maxGameHints, max(0, hints)+1)
			if _, err = a.store.db.ExecContext(ctx, "UPDATE games SET hints=? WHERE channel_id=? AND started_at=?", hints, caller.channel, started); err != nil {
				return storageFailure(err)
			}
		}
		return a.renderGame(ctx, kind, answer, cover, hints)
	}
	if argument == "hint" || argument == "reshuffle" {
		return commandReply{content: "No active game. Start one with /" + command + "."}
	}
	field := "artist"
	if command == "pixel" {
		return a.startPixel(ctx, caller.channel, username)
	}
	err = a.store.db.QueryRowContext(ctx, `SELECT `+field+`,artist FROM effective_listens WHERE username=? AND length(`+field+`) BETWEEN 1 AND 150 GROUP BY artist,`+field+` ORDER BY random() LIMIT 1`, username).Scan(&answer, &artist)
	if err == sql.ErrNoRows {
		return commandReply{content: "Run /update first to cache your music library."}
	}
	if err != nil {
		return storageFailure(err)
	}
	if normalizedAnswer(answer) == "" {
		return commandReply{content: "The selected name has no guessable letters or digits. Try again."}
	}
	reply := a.renderGame(ctx, command, answer, cover, 0)
	if command == "jumble" && !strings.HasPrefix(reply.content, "Guess the artist:") {
		return reply
	}
	result, err := a.store.db.ExecContext(ctx, `INSERT INTO games(channel_id,answer,kind,artist,cover,hints,started_at) VALUES(?,?,?,?,?,0,?) ON CONFLICT(channel_id) DO NOTHING`, caller.channel, answer, command, artist, cover, time.Now().Unix())
	if err != nil {
		return storageFailure(err)
	}
	if inserted, _ := result.RowsAffected(); inserted == 0 {
		return commandReply{content: "A game is already active. Guess in the channel or use hint/stop."}
	}
	return reply
}

func (a *application) startPixel(ctx context.Context, channel, username string) commandReply {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	rows, err := a.store.db.QueryContext(ctx, `SELECT album,artist FROM effective_listens WHERE username=? AND length(trim(album)) BETWEEN 1 AND 150 GROUP BY artist,album ORDER BY random() LIMIT 12`, username)
	if err != nil {
		return storageFailure(err)
	}
	type candidate struct{ album, artist string }
	var albums []candidate
	for rows.Next() {
		var item candidate
		if err = rows.Scan(&item.album, &item.artist); err != nil {
			rows.Close()
			return storageFailure(err)
		}
		albums = append(albums, item)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return storageFailure(err)
	}
	if len(albums) == 0 {
		return commandReply{content: "No albums in your cached history yet. Run /update to sync your library."}
	}
	for _, item := range albums {
		if ctx.Err() != nil {
			break
		}
		if normalizedAnswer(item.album) == "" {
			continue
		}
		cover := a.music.albumCover(ctx, item.artist, item.album)
		if cover == "" {
			continue
		}
		reply := a.renderGame(ctx, "pixel", item.album, cover, 0)
		if len(reply.files) == 0 {
			continue
		}
		result, err := a.store.db.ExecContext(ctx, `INSERT INTO games(channel_id,answer,kind,artist,cover,hints,started_at) VALUES(?,?,'pixel',?,?,0,?) ON CONFLICT(channel_id) DO NOTHING`, channel, item.album, item.artist, cover, time.Now().Unix())
		if err != nil {
			return storageFailure(err)
		}
		if inserted, _ := result.RowsAffected(); inserted == 0 {
			return commandReply{content: "A game is already active. Guess in the channel or use hint/stop."}
		}
		return reply
	}
	return commandReply{content: "Couldn't find a downloadable cover among the sampled albums. Sonosphere may not have artwork for these releases; try again for another selection."}
}

func (a *application) renderGame(ctx context.Context, kind, answer, cover string, hints int) commandReply {
	if !isGameCommand(kind) || utf8.RuneCountInString(answer) > 150 || normalizedAnswer(answer) == "" {
		return commandReply{content: "This name cannot be used for a game. Try another."}
	}
	hints = min(maxGameHints, max(0, hints))
	letters := []rune(answer)
	if kind == "jumble" {
		// Keep combining marks attached to their base character when shuffling.
		var clusters []string
		for _, r := range letters {
			if unicode.IsMark(r) && len(clusters) > 0 {
				clusters[len(clusters)-1] += string(r)
			} else {
				clusters = append(clusters, string(r))
			}
		}
		shuffled := append([]string(nil), clusters...)
		rand.Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
		if normalizedAnswer(strings.Join(shuffled, "")) == normalizedAnswer(answer) {
			first := -1
			for i, cluster := range shuffled {
				if normalizedAnswer(cluster) != "" {
					first = i
					break
				}
			}
			for i := 1; i < len(shuffled); i++ {
				if first >= 0 && normalizedAnswer(shuffled[i]) != "" && normalizedAnswer(shuffled[first]) != normalizedAnswer(shuffled[i]) {
					shuffled[first], shuffled[i] = shuffled[i], shuffled[first]
					break
				}
			}
		}
		if normalizedAnswer(strings.Join(shuffled, "")) == normalizedAnswer(answer) {
			return commandReply{content: "This artist name cannot be scrambled. Try another."}
		}
		clue := ""
		if hints > 0 {
			clue = "\nStarts with: " + embedText(strings.Join(clusters[:min(len(clusters), hints)], ""))
		}
		return commandReply{content: "Guess the artist: **" + embedText(strings.Join(shuffled, "")) + "**" + clue}
	}
	original := a.music.downloadCover(ctx, cover)
	if original == nil {
		return commandReply{content: "Could not load the cover. Use /pixel stop to end this game."}
	}
	size := min(80, 6+hints*8)
	small := image.NewRGBA(image.Rect(0, 0, size, size))
	draw.NearestNeighbor.Scale(small, small.Bounds(), original, original.Bounds(), draw.Src, nil)
	large := image.NewRGBA(image.Rect(0, 0, 480, 480))
	draw.NearestNeighbor.Scale(large, large.Bounds(), small, small.Bounds(), draw.Src, nil)
	var output bytes.Buffer
	if err := png.Encode(&output, large); err != nil {
		return commandReply{content: "Could not render game image."}
	}
	return commandReply{content: "Guess the album!", files: []generatedFile{{name: "pixel.png", data: output.Bytes()}}}
}

func (a *application) checkGuess(ctx context.Context, channel, id, guess string) string {
	tx, err := a.store.db.BeginTx(ctx, nil)
	if err != nil {
		return ""
	}
	defer tx.Rollback()
	var answer, kind string
	var started int64
	if err = tx.QueryRowContext(ctx, "SELECT answer,kind,started_at FROM games WHERE channel_id=?", channel).Scan(&answer, &kind, &started); err != nil {
		return ""
	}
	now := time.Now().Unix()
	if started > now || started <= now-int64(gameLifetime/time.Second) {
		if _, err = tx.ExecContext(ctx, "DELETE FROM games WHERE channel_id=?", channel); err == nil {
			_ = tx.Commit()
		}
		return ""
	}
	if !matchesGameAnswer(kind, answer, guess) {
		return ""
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM games WHERE channel_id=?", channel); err != nil {
		return ""
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO game_scores(discord_id,kind,wins) VALUES(?,?,1) ON CONFLICT(discord_id,kind) DO UPDATE SET wins=wins+1`, id, kind); err != nil {
		return ""
	}
	if err = tx.Commit(); err != nil {
		return ""
	}
	return "Correct! **" + shortText(answer, 150) + "** — winner: <@" + id + ">"
}
