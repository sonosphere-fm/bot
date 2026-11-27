package application

import (
	"context"
	"fmt"
	"github.com/disgoorg/disgo/discord"
	"strings"
	"time"
)

var socialCommands = []struct{ name, description string }{
	{"affinity", "Rank server members by cached artist similarity: recent or alltime."},
	{"addfriend", "Add a Sonosphere username to your friends."},
	{"removefriend", "Remove a Sonosphere username from your friends."},
	{"removeallfriends", "Clear your friends list."},
	{"friends", "Show latest cached tracks from your friends."},
	{"taste", "Compare your cached artist taste with a Sonosphere user."},
	{"globalwhoknows", "Rank registered listeners of an artist using cached history."},
	{"globalwhoknowsalbum", "Rank registered listeners of an album using cached history."},
	{"globalwhoknowstrack", "Rank registered listeners of a track using cached history."},
	{"friendwhoknows", "Rank your friends by cached artist plays."},
	{"friendwhoknowsalbum", "Rank your friends by cached album plays."},
	{"friendwhoknowstrack", "Rank your friends by cached track plays."},
	{"settings", "Show saved preferences."},
	{"mode", "Set now-playing layout: embedfull, embedmini, textfull or oneline."},
	{"localization", "Set an IANA timezone, for example Europe/Paris."},
	{"privacy", "Set global WhoKnows visibility: public or private."},
	{"help", "Show available commands and usage."},
	{"info", "About Sono Bot and Sonosphere."},
	{"status", "Show cached account and listening totals."},
}

func isSocialCommand(name string) bool {
	for _, item := range socialCommands {
		if item.name == name {
			return true
		}
	}
	return false
}

func (s *accountStore) preference(ctx context.Context, owner, name string) string {
	var value string
	_ = s.db.QueryRowContext(ctx, "SELECT value FROM preferences WHERE owner=? AND name=?", owner, name).Scan(&value)
	return value
}

func (s *accountStore) setPreference(ctx context.Context, owner, name, value string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO preferences(owner,name,value) VALUES(?,?,?) ON CONFLICT(owner,name) DO UPDATE SET value=excluded.value`, owner, name, value)
	return err
}

func (a *application) socialCommand(ctx context.Context, id, username, command, argument string) commandReply {
	switch command {
	case "affinity":
		return a.affinity(ctx, username, argument)
	case "help":
		if argument != "" {
			name := customizationCommandName(argument)
			for _, item := range commandSpecs() {
				if item.name == name {
					text := "**" + item.name + "**\n" + item.description
					if len(item.aliases) > 0 {
						text += "\nAliases: `" + strings.Join(item.aliases, "`, `") + "`"
					}
					for _, option := range item.options {
						if field, ok := option.(discord.ApplicationCommandOptionString); ok {
							text += "\n`" + field.Name + "` — " + field.Description
						}
					}
					return commandReply{content: text}
				}
			}
		}
		return helpPanel(id, 0, 0)
	case "info":
		return commandReply{content: "Sono Bot • Disgo + Sonosphere\nhttps://sonosphere.fm\nPublic profiles are linked by username. Listening statistics use the local cache."}
	case "status":
		var users, listens int
		if err := a.store.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM accounts").Scan(&users); err != nil {
			return storageFailure(err)
		}
		if err := a.store.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM listens").Scan(&listens); err != nil {
			return storageFailure(err)
		}
		return commandReply{content: fmt.Sprintf("Online • %d linked accounts • %d cached listens", users, listens)}
	case "addfriend", "removefriend", "removeallfriends":
		return a.modifyFriend(ctx, id, command, argument)
	case "friends":
		return a.friends(ctx, id)
	case "taste":
		return a.taste(ctx, username, argument)
	case "mode":
		if argument == "" {
			return commandReply{content: "Choose embedfull, embedmini, textfull or oneline."}
		}
		if argument != "embedfull" && argument != "embedmini" && argument != "textfull" && argument != "oneline" {
			return commandReply{content: "Unknown layout. Choose embedfull, embedmini, textfull or oneline."}
		}
		if err := a.store.setPreference(ctx, id, "mode", argument); err != nil {
			return storageFailure(err)
		}
		return commandReply{content: "Saved now-playing layout: " + argument}
	case "localization":
		if _, err := time.LoadLocation(argument); err != nil {
			return commandReply{content: "Provide an IANA timezone such as Europe/Paris or America/New_York."}
		}
		if err := a.store.setPreference(ctx, id, "timezone", argument); err != nil {
			return storageFailure(err)
		}
		return commandReply{content: "Saved timezone: " + argument}
	case "settings":
		return commandReply{content: "Layout: " + a.store.preference(ctx, id, "mode") + "\nTimezone: " + a.store.preference(ctx, id, "timezone") + "\nUse /mode or /localization to change these."}
	case "privacy":
		if argument != "public" && argument != "private" {
			return commandReply{content: "Choose public or private for global WhoKnows visibility."}
		}
		if err := a.store.setPreference(ctx, id, "global-private", fmt.Sprint(argument == "private")); err != nil {
			return storageFailure(err)
		}
		return commandReply{content: "Global WhoKnows visibility set to " + argument + "."}
	}
	return a.whoKnows(ctx, id, command, argument)
}

func (a *application) modifyFriend(ctx context.Context, id, command, argument string) commandReply {
	if command != "removeallfriends" && len(strings.Fields(argument)) > 1 {
		var messages []string
		for _, selector := range strings.Fields(argument) {
			username, err := a.resolveUser(ctx, selector)
			if err != nil {
				messages = append(messages, "Could not resolve "+selector+".")
				continue
			}
			messages = append(messages, a.modifyFriend(ctx, id, command, username).content)
		}
		return commandReply{content: strings.Join(messages, "\n")}
	}
	if command == "removeallfriends" {
		_, err := a.store.db.ExecContext(ctx, "DELETE FROM friends WHERE owner=?", id)
		if err != nil {
			return storageFailure(err)
		}
		return commandReply{content: "Your friends list has been cleared."}
	}
	if !validUsername(argument) {
		return commandReply{content: "Provide a Sonosphere username."}
	}
	if command == "removefriend" {
		_, err := a.store.db.ExecContext(ctx, "DELETE FROM friends WHERE owner=? AND lower(username)=lower(?)", id, argument)
		if err != nil {
			return storageFailure(err)
		}
		return commandReply{content: "Removed from your friends list."}
	}
	username, err := a.music.user(ctx, argument)
	if err != nil {
		return apiFailure(err)
	}
	_, err = a.store.db.ExecContext(ctx, "INSERT OR IGNORE INTO friends(owner,username) VALUES(?,?)", id, username)
	if err != nil {
		return storageFailure(err)
	}
	return commandReply{content: "Added " + profileURL(username) + " to your friends."}
}

func (a *application) friends(ctx context.Context, id string) commandReply {
	rows, err := a.store.db.QueryContext(ctx, `SELECT f.username,COALESCE((SELECT artist||' — '||track FROM effective_listens l WHERE l.username=f.username ORDER BY listened_at DESC LIMIT 1),'No cached listens') FROM friends f WHERE owner=? ORDER BY f.username LIMIT 24`, id)
	if err != nil {
		return storageFailure(err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var username, track string
		if err = rows.Scan(&username, &track); err != nil {
			return storageFailure(err)
		}
		lines = append(lines, "**"+shortText(username, 60)+"**: "+shortText(track, 140))
	}
	if err = rows.Err(); err != nil {
		return storageFailure(err)
	}
	if len(lines) == 0 {
		return commandReply{content: "No friends yet. Use /addfriend with a Sonosphere username."}
	}
	return analyticsEmbed("Friends • latest cached listens", strings.Join(lines, "\n"))
}

func (a *application) taste(ctx context.Context, username, other string) commandReply {
	if !validUsername(other) {
		return commandReply{content: "Provide another Sonosphere username."}
	}
	rows, err := a.store.db.QueryContext(ctx, `WITH a AS(SELECT lower(artist) artist,COUNT(*) n FROM effective_listens WHERE username=? GROUP BY lower(artist)), b AS(SELECT lower(artist) artist,COUNT(*) n FROM effective_listens WHERE lower(username)=lower(?) GROUP BY lower(artist)) SELECT a.artist,a.n,b.n FROM a JOIN b USING(artist) ORDER BY MIN(a.n,b.n) DESC LIMIT 15`, username, other)
	if err != nil {
		return storageFailure(err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var artist string
		var left, right int
		if err = rows.Scan(&artist, &left, &right); err != nil {
			return storageFailure(err)
		}
		lines = append(lines, fmt.Sprintf("%s — %d / %d plays", shortText(artist, 100), left, right))
	}
	if err = rows.Err(); err != nil {
		return storageFailure(err)
	}
	if len(lines) == 0 {
		return commandReply{content: "No shared artists in cached history. Both users need synced history."}
	}
	return analyticsEmbed(username+" × "+other, strings.Join(lines, "\n"))
}

func (a *application) whoKnows(ctx context.Context, id, command, argument string) commandReply {
	if argument == "" {
		return commandReply{content: "Provide an exact artist, album or track name."}
	}
	field := "artist"
	if strings.HasSuffix(command, "album") {
		field = "album"
	}
	if strings.HasSuffix(command, "track") {
		field = "track"
	}
	query := `SELECT l.username,COUNT(*) plays FROM effective_listens l WHERE lower(` + field + `)=lower(?)`
	args := []any{argument}
	if strings.HasPrefix(command, "friend") {
		query += ` AND l.username IN(SELECT username FROM friends WHERE owner=?)`
		args = append(args, id)
	} else {
		query += ` AND l.username IN(SELECT username FROM accounts) AND NOT EXISTS(SELECT 1 FROM accounts a JOIN preferences p ON a.discord_id=p.owner WHERE a.username=l.username AND p.name='global-private' AND p.value='true')`
	}
	rows, err := a.store.db.QueryContext(ctx, query+` GROUP BY l.username ORDER BY plays DESC,l.username LIMIT 20`, args...)
	if err != nil {
		return storageFailure(err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var username string
		var plays int
		if err = rows.Scan(&username, &plays); err != nil {
			return storageFailure(err)
		}
		lines = append(lines, fmt.Sprintf("**%d.** %s — **%d** plays", len(lines)+1, shortText(username, 60), plays))
	}
	if err = rows.Err(); err != nil {
		return storageFailure(err)
	}
	if len(lines) == 0 {
		return commandReply{content: "No matching listeners in cached history."}
	}
	return analyticsEmbed("Who knows • "+shortText(argument, 150), strings.Join(lines, "\n"))
}
