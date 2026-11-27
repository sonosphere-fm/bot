package application

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
)

var historyCommands = []struct{ name, description string }{
	{"artist", "Cached artist statistics; defaults to the artist you last played."},
	{"album", "Cached album statistics; defaults to your latest album."},
	{"track", "Cached track statistics; defaults to your latest track."},
	{"artistoverview", "Cached artist statistics and discovery date."},
	{"artistpace", "Estimate an artist play target: Artist | Target."},
	{"artistmilestone", "Show a numbered artist play: Artist | Number."},
	{"artisttracks", "Top cached tracks by an artist."},
	{"artistalbums", "Top cached albums by an artist."},
	{"albumtracks", "Top cached tracks on an album."},
	{"trackdetails", "Cached track metadata and listening duration."},
	{"streakhistory", "Past consecutive artist listening streaks."},
	{"year", "Monthly cached listening summary for a calendar year."},
	{"recap", "Cached artists, albums, tracks and listening time for a period."},
	{"albumgaps", "Largest breaks between cached listens to albums."},
	{"trackgaps", "Largest breaks between cached listens to tracks."},
	{"update", "Sync listening history into the local cache; repeat to resume full history."},
	{"recent", "Show cached recent plays; optional artist filter."},
	{"search", "Search cached tracks, artists and albums."},
	{"plays", "Count cached scrobbles for a period."},
	{"topartists", "Your top artists for a period."},
	{"topalbums", "Your top albums for a period."},
	{"toptracks", "Your top tracks for a period."},
	{"profile", "Your cached listening statistics."},
	{"artistplays", "Cached plays for an artist."},
	{"albumplays", "Cached plays for an album."},
	{"trackplays", "Cached plays for a track."},
	{"streak", "Your current artist, album and track streaks."},
	{"discoverydate", "First cached listen matching an artist, album or track."},
	{"lastlistened", "Most recent cached listen matching an artist, album or track."},
	{"discoveries", "Artists first discovered within a period."},
	{"gaps", "Largest gaps between listens to artists."},
	{"overview", "Top artist, album and track from the last four days."},
	{"pace", "Estimate when you will reach a scrobble target."},
	{"milestone", "Show the track at a scrobble number."},
}

func isHistoryCommand(name string) bool {
	for _, command := range historyCommands {
		if command.name == name {
			return true
		}
	}
	return false
}

func analyticsEmbed(title, description string) commandReply {
	return commandReply{embeds: []discord.Embed{discord.NewEmbed().WithTitle(title).WithDescription(description).WithColor(0x6E80E8).WithFooterText("Cached history only; counts and dates may be partial • /update status for sync progress")}}
}

func (a *application) historyCommand(ctx context.Context, username, command, argument string) commandReply {
	if command == "recent" || command == "search" || command == "topartists" || command == "topalbums" || command == "toptracks" {
		return a.historyBrowse(ctx, username, command, argument)
	}
	if command == "artist" || command == "artistoverview" {
		return a.liveArtist(ctx, username, argument)
	}
	if command == "update" {
		return a.queueHistory(ctx, username, argument)
	}
	var count int
	if err := a.store.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM effective_listens WHERE username=?", username).Scan(&count); err != nil {
		return storageFailure(err)
	}
	if count == 0 {
		return commandReply{content: "Your listening cache is empty. Run `/update` once to start a full background sync. Artist information is available immediately with `/artist`."}
	}
	switch command {
	case "artistpace", "artistmilestone":
		return a.artistNumeric(ctx, username, command, argument)
	case "artist", "album", "track", "artistoverview", "artisttracks", "artistalbums", "albumtracks", "trackdetails":
		return a.libraryEntity(ctx, username, command, argument)
	case "streakhistory":
		return a.streakHistory(ctx, username, argument)
	case "year", "recap":
		return a.recapHistory(ctx, username, command, argument)
	case "recent", "search":
		return a.recentHistory(ctx, username, command, argument)
	case "topartists", "topalbums", "toptracks", "plays", "profile", "overview":
		return a.topHistory(ctx, username, command, argument)
	case "artistplays", "albumplays", "trackplays", "discoverydate", "lastlistened":
		return a.entityHistory(ctx, username, command, argument)
	case "streak":
		return a.streak(ctx, username)
	case "discoveries", "gaps", "albumgaps", "trackgaps":
		return a.discoveryHistory(ctx, username, command, argument)
	case "pace", "milestone":
		return a.numericHistory(ctx, username, command, argument)
	}
	return commandReply{content: "Unknown history command."}
}

func (a *application) recentHistory(ctx context.Context, username, command, argument string) commandReply {
	query := `SELECT artist,album,track,listened_at FROM effective_listens WHERE username=?`
	args := []any{username}
	if argument != "" {
		query += " AND (instr(lower(artist),lower(?))>0"
		args = append(args, argument)
		if command == "search" {
			query += " OR instr(lower(album),lower(?))>0 OR instr(lower(track),lower(?))>0"
			args = append(args, argument, argument)
		}
		query += ")"
	}
	rows, err := a.store.db.QueryContext(ctx, query+" ORDER BY listened_at DESC LIMIT 15", args...)
	if err != nil {
		return storageFailure(err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var artist, album, track string
		var timestamp int64
		if err := rows.Scan(&artist, &album, &track, &timestamp); err != nil {
			return storageFailure(err)
		}
		lines = append(lines, fmt.Sprintf("%s — %s\n<t:%d:R>", shortText(artist, 70), shortText(track, 100), timestamp))
	}
	if err := rows.Err(); err != nil {
		return storageFailure(err)
	}
	return analyticsEmbed(command+" • "+username, strings.Join(lines, "\n\n"))
}

func shortText(value string, limit int) string {
	runes := []rune(embedText(value))
	if len(runes) > limit {
		return string(runes[:limit]) + "…"
	}
	return string(runes)
}

func (a *application) topHistory(ctx context.Context, username, command, argument string) commandReply {
	period, err := parsePeriod(argument, time.Now())
	if err != nil {
		return commandReply{content: err.Error()}
	}
	if command == "overview" {
		period.from = time.Now().AddDate(0, 0, -4).Unix()
		period.label = "last four days"
	}
	if command == "plays" || command == "profile" {
		var plays, artists, albums, tracks, duration int64
		err = a.store.db.QueryRowContext(ctx, `SELECT COUNT(*),COUNT(DISTINCT artist),COUNT(DISTINCT artist||char(0)||album),
			COUNT(DISTINCT artist||char(0)||track),COALESCE(SUM(duration_ms),0) FROM effective_listens WHERE username=? AND listened_at>=? AND listened_at<?`, username, period.from, period.to).Scan(&plays, &artists, &albums, &tracks, &duration)
		if err != nil {
			return storageFailure(err)
		}
		return analyticsEmbed(username+" • "+period.label, fmt.Sprintf("**%d plays**\n%d artists • %d albums • %d tracks\nKnown listening time: %.1f hours", plays, artists, albums, tracks, float64(duration)/3600000))
	}
	kinds := []string{"artist"}
	if command == "topalbums" {
		kinds = []string{"album"}
	}
	if command == "toptracks" {
		kinds = []string{"track"}
	}
	if command == "overview" {
		kinds = []string{"artist", "album", "track"}
	}
	var sections []string
	for _, kind := range kinds {
		group := "artist"
		label := "artist"
		if kind != "artist" {
			group = "artist," + kind
			label = "artist || ' — ' || " + kind
		}
		query := `SELECT ` + label + `,COUNT(*) AS plays FROM effective_listens WHERE username=? AND listened_at>=? AND listened_at<? AND ` + kind + `<>'' GROUP BY ` + group + ` ORDER BY plays DESC,` + kind + ` LIMIT 15`
		rows, err := a.store.db.QueryContext(ctx, query, username, period.from, period.to)
		if err != nil {
			return storageFailure(err)
		}
		var lines []string
		for rows.Next() {
			var name string
			var count int
			if err = rows.Scan(&name, &count); err != nil {
				break
			}
			lines = append(lines, fmt.Sprintf("**%d.** %s — **%d** plays", len(lines)+1, shortText(name, 150), count))
		}
		if err == nil {
			err = rows.Err()
		}
		rows.Close()
		if err != nil {
			return storageFailure(err)
		}
		sections = append(sections, "**"+kind+"**\n"+strings.Join(lines, "\n"))
	}
	return analyticsEmbed(username+" • "+period.label, strings.Join(sections, "\n\n"))
}

func (a *application) entityHistory(ctx context.Context, username, command, argument string) commandReply {
	return a.entityHistoryResolved(ctx, username, command, argument)
}

func (a *application) streak(ctx context.Context, username string) commandReply {
	rows, err := a.store.db.QueryContext(ctx, "SELECT artist,album,track FROM effective_listens WHERE username=? ORDER BY listened_at DESC", username)
	if err != nil {
		return storageFailure(err)
	}
	defer rows.Close()
	var initial [3]string
	var counts [3]int
	var stopped [3]bool
	n := 0
	for rows.Next() {
		var values [3]string
		if err = rows.Scan(&values[0], &values[1], &values[2]); err != nil {
			return storageFailure(err)
		}
		if n == 0 {
			initial = values
		}
		n++
		for i, value := range values {
			if !stopped[i] && strings.EqualFold(value, initial[i]) && (i == 0 || strings.EqualFold(values[0], initial[0])) {
				counts[i]++
			} else {
				stopped[i] = true
			}
		}
		if stopped[0] && stopped[1] && stopped[2] {
			break
		}
	}
	if err = rows.Err(); err != nil {
		return storageFailure(err)
	}
	return analyticsEmbed("Current streak • "+username, fmt.Sprintf("Artist: %s — **%d**\nAlbum: %s — **%d**\nTrack: %s — **%d**", shortText(initial[0], 100), counts[0], shortText(initial[1], 100), counts[1], shortText(initial[2], 100), counts[2]))
}

func (a *application) discoveryHistory(ctx context.Context, username, command, argument string) commandReply {
	period, err := parsePeriod(argument, time.Now())
	if err != nil {
		return commandReply{content: err.Error()}
	}
	query := `SELECT artist,MIN(listened_at) AS value,COUNT(*) FROM effective_listens WHERE username=? GROUP BY artist HAVING value>=? AND value<? ORDER BY value DESC LIMIT 15`
	args := []any{username, period.from, period.to}
	if strings.HasSuffix(command, "gaps") {
		entity := "artist"
		if command == "albumgaps" {
			entity = "artist||' — '||album"
		}
		if command == "trackgaps" {
			entity = "artist||' — '||track"
		}
		query = `WITH history AS (SELECT ` + entity + ` AS entity,listened_at-LAG(listened_at) OVER(PARTITION BY ` + entity + ` ORDER BY listened_at) AS gap FROM effective_listens WHERE username=?) SELECT entity,MAX(gap),COUNT(*) FROM history GROUP BY entity HAVING MAX(gap)>0 ORDER BY MAX(gap) DESC LIMIT 15`
		args = []any{username}
	}
	rows, err := a.store.db.QueryContext(ctx, query, args...)
	if err != nil {
		return storageFailure(err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var artist string
		var value, count int64
		if err = rows.Scan(&artist, &value, &count); err != nil {
			return storageFailure(err)
		}
		detail := fmt.Sprintf("<t:%d:d> • %d plays", value, count)
		if strings.HasSuffix(command, "gaps") {
			detail = fmt.Sprintf("%.1f days", float64(value)/86400)
		}
		lines = append(lines, shortText(artist, 100)+" — "+detail)
	}
	if err = rows.Err(); err != nil {
		return storageFailure(err)
	}
	return analyticsEmbed(command+" • "+username, strings.Join(lines, "\n"))
}

func (a *application) numericHistory(ctx context.Context, username, command, argument string) commandReply {
	var count int64
	var first, last int64
	err := a.store.db.QueryRowContext(ctx, `SELECT COUNT(*),MIN(listened_at),MAX(listened_at) FROM effective_listens WHERE username=?`, username).Scan(&count, &first, &last)
	if err != nil {
		return storageFailure(err)
	}
	target, err := strconv.ParseInt(argument, 10, 64)
	if argument == "" {
		target = (count/1000 + 1) * 1000
		if command == "milestone" {
			target = count / 1000 * 1000
		}
	}
	if (err != nil && argument != "") || target < 1 {
		return commandReply{content: "Provide a positive scrobble number."}
	}
	if command == "milestone" {
		if target > count {
			return commandReply{content: "That milestone is beyond your cached listening history."}
		}
		var artist, track string
		var timestamp int64
		err = a.store.db.QueryRowContext(ctx, `SELECT artist,track,listened_at FROM effective_listens WHERE username=? ORDER BY listened_at,artist,track LIMIT 1 OFFSET ?`, username, target-1).Scan(&artist, &track, &timestamp)
		if err != nil {
			return storageFailure(err)
		}
		return analyticsEmbed(fmt.Sprintf("Scrobble #%d", target), shortText(artist, 100)+" — "+shortText(track, 150)+fmt.Sprintf("\n<t:%d:f>", timestamp))
	}
	if count < 2 || last <= first || target <= count {
		return commandReply{content: "Choose a target above your cached playcount; at least two dated listens are required."}
	}
	rate := float64(count-1) / float64(last-first)
	seconds := float64(target-count) / rate
	if seconds > float64(100*365*86400) {
		return commandReply{content: "At this pace, that target is more than 100 years away."}
	}
	return analyticsEmbed("Listening pace • "+username, fmt.Sprintf("%.1f plays/day\nTarget **%d**: <t:%d:f>", rate*86400, target, time.Now().Unix()+int64(seconds)))
}
