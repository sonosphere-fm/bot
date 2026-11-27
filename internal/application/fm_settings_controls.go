package application

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/disgoorg/disgo/discord"
)

var fmButtonNames = []string{"profile", "spotify", "applemusic", "youtube", "genius"}

func fmSettingsSlashFields() []slashField {
	fields := []slashField{
		field("layout", "Saved FM layout", false, "embedfull", "embedmini", "embedtiny", "textmini"),
		field("tracks", "Recent tracks to display", false, "1", "2"),
		field("cover", "Artwork policy", false, "animated", "still"),
		field("footer", "Footer display", false, "default", "off", "custom"),
		field("message", "Custom message (up to 500 characters)", false),
		field("custom-footer", "Custom footer text (up to 256 characters)", false),
		field("clear-message", "Remove saved custom message", false, "yes"),
	}
	for _, name := range fmButtonNames {
		fields = append(fields, field("button-"+name, "Show the "+name+" button", false, "on", "off"))
	}
	return fields
}

func fmSettingsMenus(owner string, options fmOptions) []discord.LayoutComponent {
	var rows []discord.LayoutComponent
	for _, setting := range []string{"layout", "tracks", "cover", "footer", "buttons"} {
		values := []string{}
		current := ""
		switch setting {
		case "layout":
			values = []string{"embedfull", "embedmini", "embedtiny", "textmini"}
			current = options.Layout
		case "tracks":
			values = []string{"1", "2"}
			if options.Tracks == 2 {
				current = "2"
			} else {
				current = "1"
			}
		case "cover":
			values = []string{"animated", "still"}
			current = options.Cover
		case "footer":
			values = []string{"default", "off"}
			current = options.Footer
		case "buttons":
			values = fmButtonNames
		}
		menu := discord.NewStringSelectMenu("fmsetting:"+owner+":"+setting, "Choose "+setting)
		for _, value := range values {
			selected := value == current
			if setting == "buttons" {
				for _, button := range options.Buttons {
					if value == button {
						selected = true
					}
				}
			}
			menu = menu.AddOptions(discord.NewStringSelectMenuOption(value, value).WithDefault(selected))
		}
		if setting == "buttons" {
			menu = menu.WithMinValues(0).WithMaxValues(5)
		}
		rows = append(rows, discord.NewActionRow(menu))
	}
	return rows
}

func (a *application) saveFMSettingsFields(ctx context.Context, id, raw string) commandReply {
	var values map[string]string
	if json.Unmarshal([]byte(raw), &values) != nil {
		return commandReply{content: "Invalid settings request."}
	}
	options, err := a.store.fmPreferences(ctx, id)
	if err != nil {
		return storageFailure(err)
	}
	for _, key := range []string{"layout", "tracks", "cover", "message", "footer"} {
		value, ok := values[key]
		if !ok {
			continue
		}
		if key == "footer" && value == "custom" {
			value = values["custom-footer"]
			if value == "" {
				return commandReply{content: "Provide custom-footer text when selecting Custom."}
			}
		}
		if err = setFMOption(&options, key, value); err != nil {
			return commandReply{content: err.Error()}
		}
	}
	if value := values["custom-footer"]; value != "" {
		if err = setFMOption(&options, "footer", value); err != nil {
			return commandReply{content: err.Error()}
		}
	}
	if values["clear-message"] == "yes" {
		options.Message = ""
	}
	selected := map[string]bool{}
	for _, name := range options.Buttons {
		selected[name] = true
	}
	for _, name := range fmButtonNames {
		switch values["button-"+name] {
		case "on":
			selected[name] = true
		case "off":
			delete(selected, name)
		}
	}
	options.Buttons = nil
	for _, name := range fmButtonNames {
		if selected[name] {
			options.Buttons = append(options.Buttons, name)
		}
	}
	data, err := json.Marshal(options)
	if err != nil {
		return storageFailure(err)
	}
	if err = a.store.setPreference(ctx, id, "fm-options", string(data)); err != nil {
		return storageFailure(err)
	}
	return a.fmSettingsOverview(ctx, id)
}

func (a *application) selectFMSetting(ctx context.Context, owner, setting string, values []string) commandReply {
	value := strings.Join(values, ",")
	if setting == "buttons" && value == "" {
		value = "off"
	}
	if err := a.store.setFMPreference(ctx, owner, setting, value); err != nil {
		return commandReply{content: err.Error()}
	}
	return a.fmSettingsOverview(ctx, owner)
}
