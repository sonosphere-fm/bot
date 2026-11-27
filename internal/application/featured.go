package application

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
)

var featuredCommands = []struct{ name, description string }{
	{"featured", "Show the current globally featured listener and album."},
	{"featuredlog", "Show recent global featured selections."},
}

func isFeaturedCommand(name string) bool {
	for _, item := range featuredCommands {
		if item.name == name {
			return true
		}
	}
	return false
}

func (a *application) rotateFeatured(ctx context.Context) error {
	var last int64
	if err := a.store.db.QueryRowContext(ctx, "SELECT COALESCE(MAX(selected_at),0) FROM featured_history").Scan(&last); err != nil {
		return err
	}
	if time.Now().Unix()-last < 3600 {
		return nil
	}
	var username, artist, album string
	err := a.store.db.QueryRowContext(ctx, `SELECT a.username,l.artist,l.album FROM accounts a JOIN effective_listens l ON l.username=a.username
		WHERE l.album<>'' AND EXISTS(SELECT 1 FROM preferences p WHERE p.owner=a.discord_id AND p.name='bot-active' AND CAST(p.value AS INTEGER)>?)
		AND a.username NOT IN(SELECT username FROM featured_history ORDER BY selected_at DESC LIMIT 20)
		AND l.album NOT IN(SELECT album FROM featured_history WHERE selected_at>?)
		GROUP BY a.username,l.artist,l.album ORDER BY random() LIMIT 1`, time.Now().Add(-24*time.Hour).Unix(), time.Now().AddDate(0, 0, -14).Unix()).Scan(&username, &artist, &album)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	cover := a.music.albumCover(ctx, artist, album)
	if cover == "" {
		return nil
	}
	_, err = a.store.db.ExecContext(ctx, "INSERT INTO featured_history(username,artist,album,cover,selected_at) VALUES(?,?,?,?,?)", username, artist, album, cover, time.Now().Unix())
	return err
}

func (a *application) featuredCommand(ctx context.Context, command string) commandReply {
	if command == "featuredlog" {
		rows, err := a.store.db.QueryContext(ctx, "SELECT username,artist,album,selected_at FROM featured_history ORDER BY selected_at DESC LIMIT 20")
		if err != nil {
			return storageFailure(err)
		}
		defer rows.Close()
		var lines []string
		for rows.Next() {
			var user, artist, album string
			var timestamp int64
			if err = rows.Scan(&user, &artist, &album, &timestamp); err != nil {
				return storageFailure(err)
			}
			lines = append(lines, fmt.Sprintf("**%s** • %s — %s • <t:%d:R>", shortText(user, 50), shortText(artist, 70), shortText(album, 80), timestamp))
		}
		if err = rows.Err(); err != nil {
			return storageFailure(err)
		}
		return analyticsEmbed("Featured history", strings.Join(lines, "\n"))
	}
	var username, artist, album, cover string
	var timestamp int64
	err := a.store.db.QueryRowContext(ctx, "SELECT username,artist,album,cover,selected_at FROM featured_history ORDER BY selected_at DESC LIMIT 1").Scan(&username, &artist, &album, &cover, &timestamp)
	if err == sql.ErrNoRows {
		return commandReply{content: "No featured selection yet. Active linked listeners with cached albums and cover art are eligible for the hourly rotation."}
	}
	if err != nil {
		return storageFailure(err)
	}
	embed := discord.NewEmbed().WithTitle("Featured • " + username).WithURL(profileURL(username)).WithDescription(shortText(artist, 150) + " — " + shortText(album, 150)).WithImage(cover).WithTimestamp(time.Unix(timestamp, 0))
	return commandReply{embeds: []discord.Embed{embed}}
}
