package application

import (
	"context"
	"fmt"
	"strings"
	"unicode"

	"github.com/disgoorg/disgo/discord"
)

// settingsUICommands adds only the new command; settings and mode already exist.
var settingsUICommands = []commandDefinition{
	{"fmsettings", "Show FM preferences or set layout, tracks, message, footer, buttons or cover."},
}

// settingsUIFields can be returned from slashFields for these commands.
// Joining setting then value with a space preserves multiword message/footer values.
func settingsUIFields(command string) []slashField {
	switch command {
	case "settings":
		return []slashField{field("scope", "Personal or current server settings", false, "personal", "server")}
	case "fmsettings":
		return fmSettingsSlashFields()
	case "mode":
		return []slashField{field("layout", "FM layout (all layouts render embeds)", false, "embedfull", "embedmini", "embedtiny", "textmini", "textfull", "oneline")}
	}
	return nil
}

// Call before joining slash fields; otherwise a value-only request could be
// reinterpreted as a setting/value pair by the text argument parser.
func validateSettingsUIFields(command, setting, value string) string {
	if command == "fmsettings" && (strings.TrimSpace(setting) == "") != (strings.TrimSpace(value) == "") {
		return "Provide both setting and value, or omit both to view FM preferences."
	}
	return ""
}

// fmSettingsCommand is caller-owned and must run before linked-account lookup.
// The mode alias writes fm-options too, so it cannot leave two competing layouts.
func (a *application) fmSettingsCommand(ctx context.Context, id, command, argument string) commandReply {
	argument = strings.TrimSpace(argument)
	if command != "mode" && command != "fmsettings" {
		return analyticsEmbed("FM settings", "Unknown FM settings command.")
	}
	if argument == "" {
		return a.fmSettingsOverview(ctx, id)
	}
	if strings.HasPrefix(argument, "json:") {
		return a.saveFMSettingsFields(ctx, id, strings.TrimPrefix(argument, "json:"))
	}
	setting, value := "layout", argument
	if command == "fmsettings" {
		end := strings.IndexFunc(argument, unicode.IsSpace)
		if end < 0 {
			return analyticsEmbed("FM settings", "Provide both setting and value, for example: fmsettings tracks 2.")
		}
		setting, value = strings.ToLower(argument[:end]), strings.TrimSpace(argument[end:])
	}
	switch setting {
	case "layout", "tracks", "message", "footer", "buttons", "cover":
	default:
		return analyticsEmbed("FM settings", "Choose layout, tracks, message, footer, buttons or cover.")
	}
	if value == "" {
		return analyticsEmbed("FM settings", "Provide a value; use message clear to remove the saved message.")
	}
	if setting == "message" && value == "clear" {
		value = ""
	}
	// Validate user input separately so storage failures are never presented as usage errors.
	options, err := a.store.fmPreferences(ctx, id)
	if err != nil {
		return storageFailure(err)
	}
	if err := setFMOption(&options, setting, value); err != nil {
		return analyticsEmbed("FM settings", err.Error())
	}
	if err := a.store.setFMPreference(ctx, id, setting, value); err != nil {
		return storageFailure(err)
	}
	return a.fmSettingsOverview(ctx, id)
}

func (a *application) fmSettingsOverview(ctx context.Context, id string) commandReply {
	options, err := a.store.fmPreferences(ctx, id)
	if err != nil {
		return storageFailure(err)
	}
	embed := discord.NewEmbed().WithTitle("Personal FM settings").WithDescription(
		"Choose defaults below. `/fm` options override them for one response.\nCustom text: `/fmsettings message` or `custom-footer`.")
	embed.Fields = fmSettingsFields(options)
	return commandReply{embeds: []discord.Embed{embed}, components: fmSettingsMenus(id, options)}
}

func fmSettingsFields(options fmOptions) []discord.EmbedField {
	fields := []discord.EmbedField{
		{Name: "Layout", Value: settingsDisplay(options.Layout, "embedfull")},
		{Name: "Tracks", Value: fmt.Sprint(options.Tracks)},
		{Name: "Cover", Value: settingsDisplay(options.Cover, "animated")},
		{Name: "Footer", Value: settingsDisplay(options.Footer, "off")},
		{Name: "Buttons", Value: settingsDisplay(strings.Join(options.Buttons, ", "), "off")},
		{Name: "Message", Value: settingsDisplay(options.Message, "None")},
	}
	return compactEmbedFields(fields)
}

// settingsOverview deliberately reads a fixed allowlist, never arbitrary preference
// values: session tokens and future credentials must not appear in this response.
func (a *application) settingsOverview(ctx context.Context, id, scope string) commandReply {
	scope = strings.ToLower(strings.TrimSpace(scope))
	if scope == "" || scope == "personal" {
		return a.personalSettingsOverview(ctx, id)
	}
	if scope != "server" {
		return analyticsEmbed("Settings", "Choose personal or server, for example: settings server.")
	}
	caller, _ := ctx.Value(commandContextKey{}).(commandContext)
	if caller.guild == "" {
		return analyticsEmbed("Server settings", "This overview is only available in a server.")
	}
	if !caller.manager {
		return analyticsEmbed("Server settings", "Server management permissions are required.")
	}
	owner := "guild:" + caller.guild
	values, err := a.store.settingsUIValues(ctx, owner)
	if err != nil {
		return storageFailure(err)
	}
	reply := analyticsEmbed("Server settings", "Current server configuration. Change values with the commands named below; channel overrides are separate.")
	for _, item := range []struct{ key, fallback string }{
		{"prefix", "."}, {"reactions", "None"}, {"botmanagementroles", "None"},
		{"allowedroles", "All observed members"}, {"blockedroles", "None"}, {"crownroles", "All eligible members"},
		{"fmbotactivitythreshold", "0 (disabled)"}, {"serveractivitythreshold", "0 (disabled)"},
		{"crownactivitythreshold", "0 (disabled)"}, {"crowns", "on"}, {"crownthreshold", "30"},
	} {
		reply.embeds[0] = reply.embeds[0].AddField(item.key, settingsDisplay(values[item.key], item.fallback), true)
	}
	return a.settingsUICounts(ctx, reply, owner)
}

func (a *application) personalSettingsOverview(ctx context.Context, id string) commandReply {
	options, err := a.store.fmPreferences(ctx, id)
	if err != nil {
		return storageFailure(err)
	}
	values, err := a.store.settingsUIValues(ctx, id)
	if err != nil {
		return storageFailure(err)
	}
	reply := analyticsEmbed("Personal settings", "Use fmsettings for all FM options, localization for timezone, privacy for global WhoKnows visibility, accent for color, userreactions for reactions, and shortcuts for aliases. Use settings server for server configuration.")
	reply.embeds[0].Fields = fmSettingsFields(options)
	visibility := "public"
	if values["global-private"] == "true" {
		visibility = "private"
	}
	for _, item := range []struct{ name, value string }{
		{"Timezone", settingsDisplay(values["timezone"], "UTC")},
		{"Global WhoKnows visibility", visibility},
		{"Accent", settingsDisplay(values["accent"], "auto")},
		{"Automatic reactions", settingsDisplay(values["reactions"], "None")},
	} {
		reply.embeds[0] = reply.embeds[0].AddField(item.name, item.value, true)
	}
	return a.settingsUICounts(ctx, reply, id)
}

func (s *accountStore) settingsUIValues(ctx context.Context, owner string) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name,value FROM preferences WHERE owner=? AND name IN
		('timezone','global-private','accent','reactions','prefix','botmanagementroles',
		'allowedroles','blockedroles','crownroles','fmbotactivitythreshold','serveractivitythreshold',
		'crownactivitythreshold','crowns','crownthreshold')`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	values := make(map[string]string)
	for rows.Next() {
		var name, value string
		if err := rows.Scan(&name, &value); err != nil {
			return nil, err
		}
		values[name] = value
	}
	return values, rows.Err()
}

func (a *application) settingsUICounts(ctx context.Context, reply commandReply, owner string) commandReply {
	var shortcuts, disabled, blocked, crownBlocked int
	err := a.store.db.QueryRowContext(ctx, `SELECT
		COUNT(CASE WHEN name LIKE 'shortcut:%' THEN 1 END),
		COUNT(CASE WHEN name LIKE 'disabled:%' AND value='off' THEN 1 END),
		COUNT(CASE WHEN name LIKE 'blocked:%' AND value='true' THEN 1 END),
		COUNT(CASE WHEN name LIKE 'crownblocked:%' AND value='true' THEN 1 END)
		FROM preferences WHERE owner=?`, owner).Scan(&shortcuts, &disabled, &blocked, &crownBlocked)
	if err != nil {
		return storageFailure(err)
	}
	reply.embeds[0] = reply.embeds[0].AddField("Saved shortcuts", fmt.Sprintf("%d / 10 • use shortcuts or servershortcuts to manage", shortcuts), false)
	if strings.HasPrefix(owner, "guild:") {
		reply.embeds[0] = reply.embeds[0].AddField("Server restrictions", fmt.Sprintf("%d disabled commands • %d blocked members • %d crown-blocked members\nUse toggleservercommand, blockedmembers or crownblockedmembers to inspect/manage.", disabled, blocked, crownBlocked), false)
	}
	return reply
}

func settingsDisplay(value, fallback string) string {
	if value == "" {
		value = fallback
	}
	// Bound UTF-16 units after escaping, keeping the whole overview below 6000.
	value = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, value)
	value = embedText(value)
	if value == "" {
		return "None"
	}
	var text strings.Builder
	units := 0
	for _, r := range value {
		width := 1
		if r > 0xffff {
			width = 2
		}
		if units+width > 299 {
			return text.String() + "…"
		}
		text.WriteRune(r)
		units += width
	}
	return text.String()
}
