package application

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
)

type commandContext struct {
	guild, id string
	channel   string
	roles     []string
	manager   bool
}
type commandContextKey struct{}
type privateResponseKey struct{}

func canManage(p discord.Permissions) bool {
	return p.Has(discord.PermissionAdministrator) || p.Has(discord.PermissionManageGuild) || p.Has(discord.PermissionBanMembers)
}

var guildCommands = []struct{ name, description string }{
	{"whoknows", "Rank this server's cached listeners of an artist."},
	{"whoknowsalbum", "Rank this server's cached listeners of an album."},
	{"whoknowstrack", "Rank this server's cached listeners of a track."},
	{"members", "List linked members observed in this server."},
	{"serverartists", "Top cached artists for this server."},
	{"serveralbums", "Top cached albums for this server."},
	{"servertracks", "Top cached tracks for this server."},
	{"scrobbleleaderboard", "Cached listening leaderboard for this server."},
	{"timeleaderboard", "Known listening-duration leaderboard for this server."},
	{"prefix", "Set this server's text-command prefix (server managers only)."},
	{"block", "Exclude a Discord user from this server's statistics."},
	{"unblock", "Restore a Discord user to server statistics."},
	{"blockedmembers", "List excluded Discord users."},
	{"toggleservercommand", "Enable or disable a command server-wide."},
	{"allowedroles", "Set roles allowed in statistics; space-separated IDs, or clear."},
	{"blockedroles", "Set roles excluded from statistics; space-separated IDs, or clear."},
	{"crownroles", "Set roles eligible for crowns; space-separated IDs, or clear."},
	{"fmbotactivitythreshold", "Hide users inactive on this bot for a number of days; 0 disables."},
	{"serveractivitythreshold", "Hide observed members inactive in this server for a number of days."},
	{"crownactivitythreshold", "Require recent observed server activity to earn crowns."},
}

func isGuildCommand(name string) bool {
	for _, item := range guildCommands {
		if item.name == name {
			return true
		}
	}
	return false
}

func (a *application) observeMember(ctx context.Context, guild, id string) {
	if guild == "" {
		return
	}
	_, err := a.store.db.ExecContext(ctx, `INSERT INTO guild_members(guild_id,discord_id,active_at) VALUES(?,?,?) ON CONFLICT(guild_id,discord_id) DO UPDATE SET active_at=excluded.active_at`, guild, id, time.Now().Unix())
	if err != nil {
		return
	}
	caller, _ := ctx.Value(commandContextKey{}).(commandContext)
	if caller.id == id && caller.roles != nil {
		_ = a.store.setPreference(ctx, "member:"+guild+":"+id, "roles", strings.Join(caller.roles, " "))
	}
	_ = a.store.setPreference(ctx, id, "bot-active", fmt.Sprint(time.Now().Unix()))
}

func (a *application) guildCommand(ctx context.Context, username, command, argument string) commandReply {
	caller, _ := ctx.Value(commandContextKey{}).(commandContext)
	if caller.guild == "" {
		return commandReply{content: "This command is only available in a server."}
	}
	owner := "guild:" + caller.guild
	if command == "allowedroles" || command == "blockedroles" || command == "crownroles" || strings.HasSuffix(command, "activitythreshold") {
		if !caller.manager {
			return commandReply{content: "Server management permissions are required."}
		}
		if strings.HasSuffix(command, "activitythreshold") {
			n, err := strconv.Atoi(argument)
			if err != nil || n < 0 || n > 3650 {
				return commandReply{content: "Provide a day count from 0 to 3650."}
			}
		} else if argument != "clear" {
			for _, role := range strings.Fields(argument) {
				if strings.Trim(role, "0123456789") != "" {
					return commandReply{content: "Provide space-separated role IDs, or clear."}
				}
			}
		} else {
			argument = ""
		}
		if err := a.store.setPreference(ctx, owner, command, argument); err != nil {
			return storageFailure(err)
		}
		return commandReply{content: "Server eligibility setting saved. Roles are updated when members invoke commands."}
	}
	switch command {
	case "prefix", "block", "unblock", "toggleservercommand":
		if !caller.manager {
			return commandReply{content: "You need Manage Server, Ban Members or Administrator to change server settings."}
		}
		if command == "prefix" {
			if argument == "" || len(argument) > 16 || strings.ContainsAny(argument, " \n\t") {
				return commandReply{content: "Choose a prefix of 1–16 characters without whitespace."}
			}
			if err := a.store.setPreference(ctx, owner, "prefix", argument); err != nil {
				return storageFailure(err)
			}
			return commandReply{content: "Server prefix saved: " + argument}
		}
		if command == "toggleservercommand" {
			parts := strings.Fields(argument)
			if len(parts) != 2 || !knownCommand(parts[0]) || (parts[1] != "on" && parts[1] != "off") {
				return commandReply{content: "Use command-name on|off."}
			}
			if err := a.store.setPreference(ctx, owner, "disabled:"+parts[0], parts[1]); err != nil {
				return storageFailure(err)
			}
			return commandReply{content: "Command setting saved."}
		}
		id := strings.Trim(argument, "<@!>")
		if id == "" || strings.Trim(id, "0123456789") != "" {
			return commandReply{content: "Provide a Discord user mention or ID."}
		}
		value := "true"
		if command == "unblock" {
			value = "false"
		}
		if err := a.store.setPreference(ctx, owner, "blocked:"+id, value); err != nil {
			return storageFailure(err)
		}
		return commandReply{content: "Server statistics visibility updated."}
	case "blockedmembers":
		rows, err := a.store.db.QueryContext(ctx, "SELECT name FROM preferences WHERE owner=? AND name LIKE 'blocked:%' AND value='true'", owner)
		if err != nil {
			return storageFailure(err)
		}
		defer rows.Close()
		var lines []string
		for rows.Next() {
			var name string
			if err = rows.Scan(&name); err != nil {
				return storageFailure(err)
			}
			lines = append(lines, strings.TrimPrefix(name, "blocked:"))
		}
		if err = rows.Err(); err != nil {
			return storageFailure(err)
		}
		return analyticsEmbed("Blocked members", strings.Join(lines, "\n"))
	}
	eligible, err := a.eligibleUsers(ctx, caller.guild, false)
	if err != nil {
		return storageFailure(err)
	}
	if len(eligible) == 0 {
		return commandReply{content: "No eligible linked members observed yet."}
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(eligible)), ",")
	filter := ` FROM accounts a WHERE a.username IN (` + placeholders + `)`
	baseArgs := make([]any, len(eligible))
	for i, name := range eligible {
		baseArgs[i] = name
	}
	if command == "members" {
		rows, err := a.store.db.QueryContext(ctx, "SELECT DISTINCT a.username"+filter+" ORDER BY a.username LIMIT 40", baseArgs...)
		if err != nil {
			return storageFailure(err)
		}
		defer rows.Close()
		var names []string
		for rows.Next() {
			var name string
			if err = rows.Scan(&name); err != nil {
				return storageFailure(err)
			}
			names = append(names, shortText(name, 60))
		}
		if err = rows.Err(); err != nil {
			return storageFailure(err)
		}
		return analyticsEmbed("Observed linked members", strings.Join(names, "\n"))
	}
	query := `WITH eligible AS(SELECT DISTINCT a.username` + filter + `) SELECT `
	args := baseArgs
	if strings.HasPrefix(command, "whoknows") {
		if argument == "" {
			return commandReply{content: "Provide an exact artist, album or track name."}
		}
		field := "artist"
		if command == "whoknowsalbum" {
			field = "album"
		}
		if command == "whoknowstrack" {
			field = "track"
		}
		query += `username,COUNT(*) plays FROM effective_listens WHERE username IN(SELECT username FROM eligible) AND lower(` + field + `)=lower(?) GROUP BY username ORDER BY plays DESC LIMIT 20`
		args = append(args, argument)
	} else if command == "scrobbleleaderboard" || command == "timeleaderboard" {
		metric := "COUNT(*)"
		if command == "timeleaderboard" {
			metric = "SUM(duration_ms)/60000"
		}
		query += `username,` + metric + ` plays FROM effective_listens WHERE username IN(SELECT username FROM eligible) GROUP BY username ORDER BY plays DESC LIMIT 20`
	} else {
		field := "artist"
		if command == "serveralbums" {
			field = "album"
		}
		if command == "servertracks" {
			field = "track"
		}
		period, err := parsePeriod(argument, time.Now())
		if err != nil {
			return commandReply{content: err.Error()}
		}
		query += field + `,COUNT(*) plays FROM effective_listens WHERE username IN(SELECT username FROM eligible) AND listened_at>=? AND listened_at<? GROUP BY ` + field + ` ORDER BY plays DESC LIMIT 20`
		args = append(args, period.from, period.to)
	}
	rows, err := a.store.db.QueryContext(ctx, query, args...)
	if err != nil {
		return storageFailure(err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var name string
		var value int64
		if err = rows.Scan(&name, &value); err != nil {
			return storageFailure(err)
		}
		lines = append(lines, fmt.Sprintf("**%d.** %s — **%d**", len(lines)+1, shortText(name, 130), value))
	}
	if err = rows.Err(); err != nil {
		return storageFailure(err)
	}
	return analyticsEmbed(command+" • observed members", strings.Join(lines, "\n"))
}
