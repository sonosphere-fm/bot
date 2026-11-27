package application

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"
)

var crownCommands = []struct{ name, description string }{
	{"crown", "Claim an artist crown for the top cached eligible listener."},
	{"crowns", "Show an observed server member's artist crowns."},
	{"crownleaderboard", "Rank server members by artist crowns held."},
	{"crownthreshold", "Set the minimum artist plays needed for crowns."},
	{"crownblock", "Block a Discord member from earning crowns."},
	{"crownblockedmembers", "List members blocked from crowns."},
	{"killcrown", "Remove an artist crown and its history."},
	{"killallcrowns", "Remove all crowns and crown history in this server."},
	{"removeusercrowns", "Remove crowns held by a Sonosphere username."},
	{"togglecrowns", "Enable or disable server crowns."},
}

func isCrownCommand(name string) bool {
	for _, item := range crownCommands {
		if item.name == name {
			return true
		}
	}
	return false
}

func (a *application) crownCommand(ctx context.Context, id, command, argument string) commandReply {
	caller, _ := ctx.Value(commandContextKey{}).(commandContext)
	if caller.guild == "" {
		return commandReply{content: "Crowns are only available in servers."}
	}
	owner := "guild:" + caller.guild
	if command != "crown" && command != "crowns" && command != "crownleaderboard" && command != "crownblockedmembers" {
		if !caller.manager {
			return commandReply{content: "Server management permissions are required."}
		}
		return a.manageCrowns(ctx, caller.guild, command, argument)
	}
	if command == "crown" {
		if a.store.preference(ctx, owner, "crowns") == "off" {
			return commandReply{content: "Crowns are disabled in this server."}
		}
		if argument == "" {
			return commandReply{content: "Provide the artist name."}
		}
		threshold := 30
		if n, err := strconv.Atoi(a.store.preference(ctx, owner, "crownthreshold")); err == nil && n > 0 {
			threshold = n
		}
		eligible, err := a.eligibleUsers(ctx, caller.guild, true)
		if err != nil {
			return storageFailure(err)
		}
		if len(eligible) == 0 {
			return commandReply{content: "No eligible crown listeners observed."}
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(eligible)), ",")
		query := `SELECT username,COUNT(*) plays FROM effective_listens WHERE lower(artist)=lower(?) AND username IN(` + placeholders + `) GROUP BY username HAVING COUNT(*)>=? ORDER BY plays DESC,username LIMIT 1`
		args := []any{argument}
		for _, name := range eligible {
			args = append(args, name)
		}
		args = append(args, threshold)
		var winner string
		var plays int
		err = a.store.db.QueryRowContext(ctx, query, args...).Scan(&winner, &plays)
		if err == sql.ErrNoRows {
			return commandReply{content: fmt.Sprintf("No eligible cached listener has the required %d plays.", threshold)}
		}
		if err != nil {
			return storageFailure(err)
		}
		tx, err := a.store.db.BeginTx(ctx, nil)
		if err != nil {
			return storageFailure(err)
		}
		defer tx.Rollback()
		artist := strings.ToLower(argument)
		var previous string
		err = tx.QueryRowContext(ctx, "SELECT username FROM crowns WHERE guild_id=? AND artist=?", caller.guild, artist).Scan(&previous)
		if err != nil && err != sql.ErrNoRows {
			return storageFailure(err)
		}
		now := time.Now().Unix()
		if previous != winner {
			_, err = tx.ExecContext(ctx, "INSERT INTO crown_history VALUES(?,?,?,?,?,?)", caller.guild, artist, winner, previous, plays, now)
			if err != nil {
				return storageFailure(err)
			}
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO crowns VALUES(?,?,?,?,?) ON CONFLICT(guild_id,artist) DO UPDATE SET username=excluded.username,plays=excluded.plays,claimed_at=CASE WHEN crowns.username=excluded.username THEN crowns.claimed_at ELSE excluded.claimed_at END`, caller.guild, artist, winner, plays, now)
		if err != nil {
			return storageFailure(err)
		}
		if err = tx.Commit(); err != nil {
			return storageFailure(err)
		}
		return analyticsEmbed("Artist crown • "+shortText(argument, 150), fmt.Sprintf("♛ **%s** — **%d** cached plays\nRanked across observed, eligible linked members.", shortText(winner, 70), plays))
	}
	query := "SELECT artist,plays FROM crowns WHERE guild_id=? AND username=? ORDER BY plays DESC LIMIT 30"
	username, err := a.store.username(ctx, id)
	if err != nil {
		return storageFailure(err)
	}
	if argument != "" {
		username = argument
	}
	args := []any{caller.guild, username}
	if command == "crownleaderboard" {
		query = "SELECT username,COUNT(*) n FROM crowns WHERE guild_id=? GROUP BY username ORDER BY n DESC LIMIT 30"
		args = []any{caller.guild}
	}
	if command == "crownblockedmembers" {
		query = "SELECT substr(name,14),1 FROM preferences WHERE owner=? AND name LIKE 'crownblocked:%' AND value='true'"
		args = []any{owner}
	}
	rows, err := a.store.db.QueryContext(ctx, query, args...)
	if err != nil {
		return storageFailure(err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var name string
		var value int
		if err = rows.Scan(&name, &value); err != nil {
			return storageFailure(err)
		}
		lines = append(lines, fmt.Sprintf("%s — **%d**", shortText(name, 130), value))
	}
	if err = rows.Err(); err != nil {
		return storageFailure(err)
	}
	if len(lines) == 0 {
		return commandReply{content: "No crowns or matching entries yet."}
	}
	return analyticsEmbed(command, strings.Join(lines, "\n"))
}

func (a *application) manageCrowns(ctx context.Context, guild, command, argument string) commandReply {
	owner := "guild:" + guild
	if command == "crownthreshold" {
		n, err := strconv.Atoi(argument)
		if err != nil || n < 1 {
			return commandReply{content: "Provide a positive minimum playcount."}
		}
		if err = a.store.setPreference(ctx, owner, "crownthreshold", argument); err != nil {
			return storageFailure(err)
		}
		return commandReply{content: "Crown threshold saved."}
	}
	if command == "crownblock" {
		id := strings.Trim(argument, "<@!>")
		if id == "" || strings.Trim(id, "0123456789") != "" {
			return commandReply{content: "Provide a Discord member ID or mention."}
		}
		if err := a.store.setPreference(ctx, owner, "crownblocked:"+id, "true"); err != nil {
			return storageFailure(err)
		}
		return commandReply{content: "Member blocked from future crown claims."}
	}
	if command == "togglecrowns" {
		if argument != "on" && argument != "off" {
			return commandReply{content: "Choose on or off. Turning crowns off deletes current crowns."}
		}
		if err := a.store.setPreference(ctx, owner, "crowns", argument); err != nil {
			return storageFailure(err)
		}
		if argument == "on" {
			return commandReply{content: "Crowns enabled."}
		}
	}
	tx, err := a.store.db.BeginTx(ctx, nil)
	if err != nil {
		return storageFailure(err)
	}
	defer tx.Rollback()
	filter := "guild_id=?"
	args := []any{guild}
	if command == "killcrown" {
		if argument == "" {
			return commandReply{content: "Provide an artist name."}
		}
		filter += " AND artist=lower(?)"
		args = append(args, argument)
	}
	if command == "removeusercrowns" {
		if argument == "" {
			return commandReply{content: "Provide a Sonosphere username."}
		}
		filter += " AND username=?"
		args = append(args, argument)
	}
	for _, table := range []string{"crowns", "crown_history"} {
		if _, err = tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE "+filter, args...); err != nil {
			return storageFailure(err)
		}
	}
	if err = tx.Commit(); err != nil {
		return storageFailure(err)
	}
	return commandReply{content: "Matching crowns and history removed."}
}
