package application

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

func (a *application) libraryEntity(ctx context.Context, username, command, argument string) commandReply {
	req, err := parseEntityRequest(entityCommandKind(command), argument)
	if err != nil {
		return entityFailure(err)
	}
	return a.libraryEntityRequest(ctx, username, command, req)
}

func (a *application) libraryEntityRequest(ctx context.Context, username, command string, req entityRequest) commandReply {
	selected, err := a.selectEntity(ctx, username, req)
	if err != nil {
		return entityFailure(err)
	}
	if command == "artisttracks" || command == "artistalbums" || command == "albumtracks" {
		target := "track"
		if command == "artistalbums" {
			target = "album"
		}
		where, args := selected.predicate(username)
		rows, err := a.store.db.QueryContext(ctx, `SELECT `+target+`,COUNT(*) plays FROM effective_listens WHERE `+where+` AND `+target+`<>'' GROUP BY lower(artist),lower(`+target+`) ORDER BY plays DESC,lower(`+target+`) LIMIT 20`, args...)
		if err != nil {
			return storageFailure(err)
		}
		defer rows.Close()
		var lines []string
		for rows.Next() {
			var name string
			var plays int
			if err = rows.Scan(&name, &plays); err != nil {
				return storageFailure(err)
			}
			lines = append(lines, fmt.Sprintf("%d. %s — **%d cached plays**", len(lines)+1, shortText(name, 120), plays))
		}
		if err = rows.Err(); err != nil {
			return storageFailure(err)
		}
		if len(lines) == 0 {
			return commandReply{content: "No matching listens in cached history for that entity and period."}
		}
		return analyticsEmbed(selected.title(), strings.Join(lines, "\n"))
	}
	return a.entitySummary(ctx, username, selected)
}

func (a *application) streakHistory(ctx context.Context, username, argument string) commandReply {
	query := `WITH previous AS(SELECT artist,listened_at,LAG(artist) OVER(ORDER BY listened_at,artist,track) prev FROM effective_listens WHERE username=?),
		grouped AS(SELECT *,SUM(CASE WHEN artist=prev THEN 0 ELSE 1 END) OVER(ORDER BY listened_at,artist) grp FROM previous)
		SELECT artist,COUNT(*) n,MIN(listened_at),MAX(listened_at) FROM grouped GROUP BY grp,artist HAVING COUNT(*)>=2 ORDER BY MAX(listened_at) DESC LIMIT 15`
	rows, err := a.store.db.QueryContext(ctx, query, username)
	if err != nil {
		return storageFailure(err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var artist string
		var count, first, last int64
		if err = rows.Scan(&artist, &count, &first, &last); err != nil {
			return storageFailure(err)
		}
		lines = append(lines, fmt.Sprintf("%s — **%d plays** • <t:%d:d>–<t:%d:d>", shortText(artist, 100), count, first, last))
	}
	if err = rows.Err(); err != nil {
		return storageFailure(err)
	}
	return analyticsEmbed("Artist streak history", strings.Join(lines, "\n"))
}

func (a *application) recapHistory(ctx context.Context, username, command, argument string) commandReply {
	if argument == "" {
		argument = strconv.Itoa(time.Now().Year())
	}
	period, err := parsePeriod(argument, time.Now())
	if err != nil {
		return commandReply{content: err.Error()}
	}
	query := `SELECT strftime('%Y-%m',listened_at,'unixepoch'),COUNT(*),COUNT(DISTINCT artist),COALESCE(SUM(duration_ms),0) FROM effective_listens WHERE username=? AND listened_at>=? AND listened_at<? GROUP BY 1 ORDER BY 1 LIMIT 24`
	rows, err := a.store.db.QueryContext(ctx, query, username, period.from, period.to)
	if err != nil {
		return storageFailure(err)
	}
	var lines []string
	for rows.Next() {
		var month string
		var plays, artists, duration int64
		if err = rows.Scan(&month, &plays, &artists, &duration); err != nil {
			break
		}
		lines = append(lines, fmt.Sprintf("**%s**: %d plays • %d artists • %.1fh", month, plays, artists, float64(duration)/3600000))
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return storageFailure(err)
	}
	if command == "recap" {
		for _, top := range []string{"topartists", "topalbums", "toptracks"} {
			reply := a.topHistory(ctx, username, top, argument)
			if len(reply.embeds) > 0 {
				description := reply.embeds[0].Description
				parts := strings.Split(description, "\n")
				if len(parts) > 4 {
					parts = parts[:4]
				}
				lines = append(lines, strings.Join(parts, "\n"))
			}
		}
	}
	return analyticsEmbed(command+" • "+username+" • "+period.label, strings.Join(lines, "\n"))
}

func (a *application) artistNumeric(ctx context.Context, username, command, argument string) commandReply {
	parts := strings.SplitN(argument, "|", 2)
	if len(parts) != 2 {
		return commandReply{content: "Use Artist | Target number."}
	}
	artist := strings.TrimSpace(parts[0])
	target, err := strconv.ParseInt(strings.TrimSpace(parts[1]), 10, 64)
	if err != nil || target < 1 {
		return commandReply{content: "Choose a positive target number."}
	}
	var count, first, last int64
	err = a.store.db.QueryRowContext(ctx, `SELECT COUNT(*),COALESCE(MIN(listened_at),0),COALESCE(MAX(listened_at),0) FROM effective_listens WHERE username=? AND lower(artist)=lower(?)`, username, artist).Scan(&count, &first, &last)
	if err != nil {
		return storageFailure(err)
	}
	if command == "artistmilestone" {
		if target > count {
			return commandReply{content: "That artist milestone is beyond your cached history."}
		}
		var track string
		var timestamp int64
		if err = a.store.db.QueryRowContext(ctx, `SELECT track,listened_at FROM effective_listens WHERE username=? AND lower(artist)=lower(?) ORDER BY listened_at LIMIT 1 OFFSET ?`, username, artist, target-1).Scan(&track, &timestamp); err != nil {
			return storageFailure(err)
		}
		return analyticsEmbed(fmt.Sprintf("%s • play #%d", shortText(artist, 120), target), shortText(track, 200)+fmt.Sprintf("\n<t:%d:f>", timestamp))
	}
	if count < 2 || last <= first || target <= count {
		return commandReply{content: "Choose a target above the cached artist plays; at least two dated plays are required."}
	}
	rate := float64(count-1) / float64(last-first)
	seconds := float64(target-count) / rate
	if seconds > float64(100*365*86400) {
		return commandReply{content: "That target is more than 100 years away at your cached pace."}
	}
	return analyticsEmbed("Artist pace • "+shortText(artist, 150), fmt.Sprintf("%.2f plays/day\nTarget %d: <t:%d:f>", rate*86400, target, time.Now().Unix()+int64(seconds)))
}
