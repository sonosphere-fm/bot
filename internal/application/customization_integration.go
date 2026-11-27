package application

import (
	"context"
	"os"
	"strconv"
	"strings"
)

func customizationCommandName(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	if canonical, ok := commandAliases[name]; ok {
		return canonical
	}
	return name
}

// expandShortcut is text-only. Built-in commands and aliases take precedence;
// personal shortcuts take precedence over server shortcuts. Expansions are one hop.
func (a *application) expandShortcut(ctx context.Context, caller commandContext, name, argument string) (string, string, bool) {
	name = customizationCommandName(name)
	if knownCommand(name) {
		return name, argument, true
	}
	expansion := a.store.preference(ctx, caller.id, "shortcut:"+name)
	if expansion == "" && caller.guild != "" {
		expansion = a.store.preference(ctx, "guild:"+caller.guild, "shortcut:"+name)
	}
	fields := strings.Fields(expansion)
	if len(fields) == 0 {
		return name, argument, false
	}
	target := customizationCommandName(fields[0])
	if !knownCommand(target) {
		return name, argument, false
	}
	arguments := strings.TrimSpace(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(expansion), fields[0])) + " " + argument)
	return target, arguments, true
}

// parseCustomizedMention must run before rejecting unknown text commands.
func (a *application) parseCustomizedMention(ctx context.Context, caller commandContext, content, botID string) (string, string, bool) {
	fields := strings.Fields(content)
	if len(fields) < 2 || (fields[0] != "<@"+botID+">" && fields[0] != "<@!"+botID+">") {
		return "", "", false
	}
	return a.expandShortcut(ctx, caller, fields[1], strings.Join(fields[2:], " "))
}

func (a *application) customizationContext(ctx context.Context) context.Context {
	caller, _ := ctx.Value(commandContextKey{}).(commandContext)
	for _, id := range strings.Fields(strings.ReplaceAll(os.Getenv("SONOSBOT_OWNER_IDS"), ",", " ")) {
		if id == caller.id {
			caller.manager = true
			return context.WithValue(ctx, commandContextKey{}, caller)
		}
	}
	if caller.manager || caller.guild == "" {
		return ctx
	}
	allowed := strings.Fields(a.store.preference(ctx, "guild:"+caller.guild, "botmanagementroles"))
	for _, role := range caller.roles {
		for _, permitted := range allowed {
			if role == permitted {
				caller.manager = true
				return context.WithValue(ctx, commandContextKey{}, caller)
			}
		}
	}
	return ctx
}

// commandRestriction runs before all execute dispatch, including customization
// and import commands. Recovery commands still enforce their own manager checks.
func (a *application) commandRestriction(ctx context.Context, command string) string {
	caller, _ := ctx.Value(commandContextKey{}).(commandContext)
	command = customizationCommandName(command)
	if caller.channel != "" && command != "togglecommand" {
		owner := "channel:" + caller.channel
		if a.store.preference(ctx, owner, "disabled:all") == "off" || a.store.preference(ctx, owner, "disabled:"+command) == "off" {
			return "This command is disabled in this channel."
		}
	}
	if caller.guild != "" && command != "toggleservercommand" && a.store.preference(ctx, "guild:"+caller.guild, "disabled:"+command) == "off" {
		return "This command is disabled in this server."
	}
	return ""
}

// applyFMAccent runs on the rendered fm reply before prepareReply. Auto leaves
// the renderer's artwork-derived color intact; error/text replies stay untouched.
func (a *application) applyFMAccent(ctx context.Context, owner, command string, reply commandReply) commandReply {
	if command != "fm" || len(reply.embeds) == 0 {
		return reply
	}
	value := strings.TrimPrefix(a.store.preference(ctx, owner, "accent"), "#")
	color, err := strconv.ParseUint(value, 16, 24)
	if err != nil || len(value) != 6 {
		return reply
	}
	reply.embeds = append(reply.embeds[:0:0], reply.embeds...)
	for i := range reply.embeds {
		reply.embeds[i].Color = max(1, int(color))
	}
	return reply
}

func fmReactionReply(command string, private bool, reply commandReply) bool {
	// Test the raw reply, before prepareReply turns failures into notice embeds.
	if command != "fm" || private {
		return false
	}
	for _, embed := range reply.embeds {
		if strings.HasPrefix(embed.Title, "Now playing — ") || strings.HasPrefix(embed.Title, "Latest scrobble — ") {
			return true
		}
	}
	return strings.Contains(reply.content, " — ") && strings.Contains(reply.content, "\nhttps://sonosphere.fm/user/")
}
