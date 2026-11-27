package application

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

var customizationCommands = []commandDefinition{
	{"shortcuts", "List, set or remove personal text shortcuts: name=command, or delete name."},
	{"servershortcuts", "Manage server text shortcuts: name=command, or delete name."},
	{"userreactions", "Set up to five automatic fm reactions; space-separated emoji, or clear."},
	{"serverreactions", "Set up to three server fm reactions; space-separated emoji, or clear."},
	{"accent", "Set an fm accent: auto or a hexadecimal color such as #6e80e8."},
	{"togglecommand", "Set channel command access: command on|off, or all on|off."},
	{"botmanagementroles", "Set roles allowed to manage this bot: role IDs, or clear."},
}

func isCustomizationCommand(name string) bool {
	for _, item := range customizationCommands {
		if item.name == name {
			return true
		}
	}
	return false
}

func (a *application) customization(ctx context.Context, id, command, argument string) commandReply {
	ctx = a.customizationContext(ctx)
	argument = strings.TrimSpace(argument)
	if problem := a.commandRestriction(ctx, command); problem != "" {
		return commandReply{content: problem}
	}
	caller, _ := ctx.Value(commandContextKey{}).(commandContext)
	owner := id
	server := command == "servershortcuts" || command == "serverreactions" || command == "togglecommand" || command == "botmanagementroles"
	if server {
		if caller.guild == "" || !caller.manager {
			return commandReply{content: "Server management permissions are required."}
		}
		owner = "guild:" + caller.guild
	}
	if command == "shortcuts" || command == "servershortcuts" {
		return a.shortcuts(ctx, owner, argument)
	}
	if command == "accent" {
		argument = strings.ToLower(argument)
		if argument != "auto" {
			if _, err := strconv.ParseUint(strings.TrimPrefix(argument, "#"), 16, 24); err != nil || len(strings.TrimPrefix(argument, "#")) != 6 {
				return commandReply{content: "Use auto or a six-digit hexadecimal color."}
			}
		}
		if err := a.store.setPreference(ctx, owner, "accent", argument); err != nil {
			return storageFailure(err)
		}
		return commandReply{content: "Accent color saved."}
	}
	if command == "togglecommand" {
		parts := strings.Fields(argument)
		if len(parts) == 2 {
			parts[0] = customizationCommandName(parts[0])
			parts[1] = strings.ToLower(parts[1])
		}
		if caller.channel == "" {
			return commandReply{content: "Use this command in a server channel."}
		}
		if len(parts) != 2 || (parts[1] != "on" && parts[1] != "off") || (parts[0] != "all" && !knownCommand(parts[0])) {
			return commandReply{content: "Use command-name on|off, or all on|off."}
		}
		if err := a.store.setPreference(ctx, "channel:"+caller.channel, "disabled:"+parts[0], parts[1]); err != nil {
			return storageFailure(err)
		}
		return commandReply{content: "Channel command setting saved."}
	}
	if command == "botmanagementroles" {
		if argument == "clear" {
			argument = ""
		}
		for _, role := range strings.Fields(argument) {
			if strings.Trim(role, "0123456789") != "" {
				return commandReply{content: "Provide role IDs separated by spaces, or clear."}
			}
		}
		if err := a.store.setPreference(ctx, owner, command, argument); err != nil {
			return storageFailure(err)
		}
		return commandReply{content: "Bot management roles saved."}
	}
	limit := 5
	if server {
		limit = 3
	}
	if argument == "clear" {
		argument = ""
	}
	if len(strings.Fields(argument)) > limit {
		return commandReply{content: fmt.Sprintf("Choose up to %d emoji.", limit)}
	}
	if err := a.store.setPreference(ctx, owner, "reactions", argument); err != nil {
		return storageFailure(err)
	}
	return commandReply{content: "Automatic fm reactions saved. The bot needs Add Reactions permission."}
}

func (a *application) shortcuts(ctx context.Context, owner, argument string) commandReply {
	if argument == "" {
		rows, err := a.store.db.QueryContext(ctx, "SELECT name,value FROM preferences WHERE owner=? AND name LIKE 'shortcut:%' ORDER BY name", owner)
		if err != nil {
			return storageFailure(err)
		}
		defer rows.Close()
		var lines []string
		for rows.Next() {
			var name, value string
			if err = rows.Scan(&name, &value); err != nil {
				return storageFailure(err)
			}
			lines = append(lines, strings.TrimPrefix(name, "shortcut:")+" = "+value)
		}
		if err = rows.Err(); err != nil {
			return storageFailure(err)
		}
		return commandReply{content: "Text shortcuts:\n" + strings.Join(lines, "\n") + "\nSet with name=command; remove with delete name."}
	}
	if strings.HasPrefix(argument, "delete ") {
		_, err := a.store.db.ExecContext(ctx, "DELETE FROM preferences WHERE owner=? AND name=?", owner, "shortcut:"+strings.ToLower(strings.TrimSpace(strings.TrimPrefix(argument, "delete "))))
		if err != nil {
			return storageFailure(err)
		}
		return commandReply{content: "Shortcut removed."}
	}
	parts := strings.SplitN(argument, "=", 2)
	if len(parts) != 2 {
		return commandReply{content: "Use name=command, for example gm=fm."}
	}
	name, expansion := strings.ToLower(strings.TrimSpace(parts[0])), strings.TrimSpace(parts[1])
	fields := strings.Fields(expansion)
	if len(name) == 0 || len(name) > 32 || strings.ContainsAny(name, " \r\n\t") || knownCommand(customizationCommandName(name)) || len(fields) == 0 || !knownCommand(customizationCommandName(fields[0])) {
		return commandReply{content: "Choose a short name and an existing command as the expansion."}
	}
	var count int
	if err := a.store.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM preferences WHERE owner=? AND name LIKE 'shortcut:%'", owner).Scan(&count); err != nil {
		return storageFailure(err)
	}
	if count >= 10 && a.store.preference(ctx, owner, "shortcut:"+name) == "" {
		return commandReply{content: "You can save up to ten shortcuts."}
	}
	if err := a.store.setPreference(ctx, owner, "shortcut:"+name, expansion); err != nil {
		return storageFailure(err)
	}
	return commandReply{content: "Shortcut saved."}
}
