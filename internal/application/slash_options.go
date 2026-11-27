package application

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/disgoorg/disgo/discord"
)

type slashField struct {
	name, description string
	required          bool
	choices           []string
	number            bool
}

func field(name, description string, required bool, choices ...string) slashField {
	return slashField{name: name, description: description, required: required, choices: choices}
}

func slashFields(command string) []slashField {
	if command == "live" {
		return []slashField{
			field("command", "API-backed command name, e.g. profile, recap, similar or genre", true),
			field("arguments", "Command arguments, e.g. monthly sp:username", false),
		}
	}
	if fields := spotifySlashFields(command); fields != nil {
		return fields
	}
	switch command {
	case "autoposter":
		return []slashField{field("action", "Schedule, preview now, or remove", true, "schedule", "now", "off"), field("frequency", "Calendar frequency", false, "weekly", "monthly"), field("kind", "Ranking to post", false, "artists", "albums", "tracks")}
	case "artistplays", "artisttracks":
		return []slashField{field("artist", "Artist name", false), field("period", "Listening period", false)}
	case "album", "albumplays", "albumtracks":
		return []slashField{field("album", "Album title", false), field("artist", "Album artist (disambiguates matching titles)", false), field("period", "Listening period", false)}
	case "track", "trackplays":
		return []slashField{field("track", "Track title", false), field("artist", "Track artist (disambiguates matching titles)", false), field("period", "Listening period", false)}
	}
	if fields := musicSlashFields(command); fields != nil {
		return fields
	}
	if fields := settingsUIFields(command); fields != nil {
		return fields
	}
	switch command {
	case "countrychart":
		return []slashField{field("period", "Listening period", false), field("theme", "Map palette", false, "dark", "light", "ocean", "synthwave")}
	case "judge":
		return []slashField{field("style", "Tone", false, "balanced", "compliment", "roast"), field("language", "Response language", false, "en", "fr", "es", "de", "it", "pt", "ja", "ko", "zh", "ru")}
	case "discogs":
		return []slashField{field("action", "Collection account action", false, "set", "unlink", "status", "value"), field("username", "Public Discogs username (for set)", false), field("status", "Collection value display", false, "on", "off")}
	case "collection":
		return []slashField{field("artist", "Filter by artist", false), field("title", "Filter by release title", false), field("format", "Release format", false, "Vinyl", "CD", "Cassette", "File", "DVD", "Box Set")}
	case "fm":
		fields := []slashField{field("layout", "Layout for this response", false, "embedfull", "embedmini", "embedtiny", "textmini"), field("tracks", "Number of recent tracks", false, "1", "2"), field("cover", "Artwork animation policy", false, "still", "animated"), field("footer", "Footer visibility", false, "default", "off"), field("message", "Custom message", false)}
		for _, name := range fmButtonNames {
			fields = append(fields, field("button-"+name, "Show "+name+" button", false, "on", "off"))
		}
		return fields
	case "login":
		return nil
	case "toggleservercommand":
		return []slashField{field("command-name", "Command to enable or disable", true), field("status", "Enable or disable this command", true, "on", "off")}
	case "love", "unlove", "lyrics":
		return []slashField{field("artist", "Artist name (omit both fields for your latest track)", false), field("track", "Track title", false)}
	case "scrobble":
		return []slashField{field("artist", "Artist name", true), field("track", "Track title", true), field("album", "Album title", false)}
	case "cover":
		return []slashField{field("artist", "Album artist (omit both fields for your latest album)", false), field("album", "Album title", false)}
	case "chart", "artistchart":
		return []slashField{field("size", "Grid size", false, "3x3", "4x4", "5x5", "6x6", "7x7", "8x8", "9x9", "10x10", "15x15"), field("period", "Listening period or calendar year", false)}
	case "import":
		return []slashField{field("action", "Import format or management action", true, "spotify", "applemusic", "manage", "delete")}
	case "importmodify":
		return []slashField{field("entity", "Metadata to edit", true, "artist", "album", "track"), field("action", "Rename or delete matching imported entries", true, "rename", "delete"), field("name", "Current exact name", true), field("replacement", "New name (required for rename)", false), field("preview", "Preview without applying changes", false, "yes", "no")}
	case "importmode":
		return []slashField{field("mode", "How imports combine with Sonosphere history", false, "sonosphere-only", "full", "until-scrobbling", "smart")}
	case "jumble", "pixel":
		return []slashField{field("action", "Start a game or manage the active game", false, "hint", "stop", "stats", "reshuffle")}
	case "update":
		return []slashField{field("action", "Queue full sync or view its progress", false, "full", "status")}
	case "privacy":
		return []slashField{field("visibility", "Global WhoKnows visibility", false, "public", "private")}
	case "mode":
		return []slashField{field("layout", "Now-playing layout", false, "embedfull", "embedmini", "textfull", "oneline")}
	case "togglecrowns":
		return []slashField{field("status", "Enable or disable crowns", true, "on", "off")}
	case "localization":
		return []slashField{field("timezone", "IANA timezone, for example Europe/Paris", false)}
	case "prefix":
		return []slashField{field("prefix", "New server text-command prefix", true)}
	case "allowedroles", "blockedroles", "crownroles":
		return []slashField{field("roles", "Space-separated role IDs, or clear", true)}
	case "block", "unblock", "crownblock":
		return []slashField{field("member", "Discord member mention or ID", true)}
	case "addfriend", "removefriend", "taste", "removeusercrowns":
		return []slashField{field("username", "Sonosphere username", true)}
	case "crowns":
		return []slashField{field("member", "Discord member mention or ID", false)}
	case "affinity":
		return []slashField{field("period", "Similarity window", false, "recent", "alltime")}
	case "help":
		return []slashField{field("command-name", "Command to learn about", false)}
	case "loved":
		return []slashField{{name: "page", description: "Page number", number: true}}
	case "pace", "milestone", "crownthreshold":
		return []slashField{{name: "number", description: "Target or play number", number: true, required: true}}
	case "fmbotactivitythreshold", "serveractivitythreshold", "crownactivitythreshold":
		return []slashField{{name: "days", description: "Activity window in days; 0 disables", number: true, required: true}}
	case "year":
		return []slashField{{name: "year", description: "Calendar year", number: true}}
	case "recent", "search", "topartists", "topalbums", "toptracks":
		fields := []slashField{}
		if command == "recent" {
			fields = append(fields, field("artist", "Filter by artist", false))
		}
		if command == "search" {
			fields = append(fields, field("query", "Search library", false))
		}
		return append(fields, field("period", "Listening period or calendar year", false), slashField{name: "page", description: "Result page", number: true})
	case "discoverydate", "lastlistened", "spotify", "applemusic", "youtube", "genius":
		return []slashField{field("query", "Artist, album or track to find", false)}
	case "artist", "artistplays", "artisttracks", "crown", "killcrown", "globalwhoknows", "friendwhoknows", "whoknows":
		return []slashField{field("artist", "Artist name; omit for your latest artist", false)}
	case "album", "albumplays", "albumtracks", "whoknowsalbum", "globalwhoknowsalbum", "friendwhoknowsalbum":
		return []slashField{field("album", "Album title; omit for your latest album", false)}
	case "track", "trackplays", "whoknowstrack", "globalwhoknowstrack", "friendwhoknowstrack":
		return []slashField{field("track", "Track title; omit for your latest track", false)}
	case "plays", "profile", "recap", "discoveries", "gaps", "receipt", "iceberg", "serverartists", "serveralbums", "servertracks", "scrobbleleaderboard", "timeleaderboard":
		return []slashField{field("period", "weekly, monthly, yearly, alltime, or a calendar year", false)}
	}
	return nil
}

func structuredSlashOptions(command string) []discord.ApplicationCommandOption {
	var options []discord.ApplicationCommandOption
	for _, f := range slashFields(command) {
		if f.number {
			minimum := 0
			options = append(options, discord.ApplicationCommandOptionInt{Name: f.name, Description: f.description, Required: f.required, MinValue: &minimum})
			continue
		}
		option := discord.ApplicationCommandOptionString{Name: f.name, Description: f.description, Required: f.required}
		if f.name == "period" && len(f.choices) == 0 {
			f.choices = []string{"weekly", "monthly", "quarterly", "half", "yearly", "alltime"}
		}
		for _, choice := range f.choices {
			option.Choices = append(option.Choices, discord.ApplicationCommandOptionChoiceString{Name: choice, Value: choice})
		}
		options = append(options, option)
	}
	if command == "import" {
		options = append(options, discord.ApplicationCommandOptionAttachment{Name: "file", Description: "History JSON, CSV or ZIP"})
	}
	return options
}

func structuredSlashArgument(command string, data discord.SlashCommandInteractionData) string {
	values := map[string]string{}
	for _, f := range slashFields(command) {
		if f.number {
			if _, ok := data.Options[f.name]; ok {
				values[f.name] = strconv.Itoa(data.Int(f.name))
			}
		} else {
			values[f.name] = data.String(f.name)
		}
	}
	return joinSlashFields(command, values)
}

func joinSlashFields(command string, values map[string]string) string {
	if command == "live" {
		return strings.TrimSpace(values["command"] + " " + values["arguments"])
	}
	if command == "autoposter" {
		if values["action"] != "schedule" {
			return values["action"]
		}
		return values["frequency"] + " " + values["kind"]
	}
	switch command {
	case "artistplays", "artisttracks":
		if values["period"] != "" {
			return values["artist"] + " | " + values["period"]
		}
		return values["artist"]
	case "album", "albumplays", "albumtracks", "track", "trackplays":
		name := values["album"]
		if name == "" {
			name = values["track"]
		}
		if values["artist"] != "" {
			name = values["artist"] + " | " + name
		}
		if values["period"] != "" {
			name += " | " + values["period"]
		}
		return name
	}
	if command == "judge" {
		result := values["style"]
		if values["language"] != "" {
			result += " language " + values["language"]
		}
		return strings.TrimSpace(result)
	}
	if command == "collection" {
		var parts []string
		for _, key := range []string{"artist", "title", "format"} {
			if values[key] != "" {
				parts = append(parts, key+":"+values[key])
			}
		}
		return strings.Join(parts, " | ")
	}
	if command == "recent" || command == "search" || command == "topartists" || command == "topalbums" || command == "toptracks" {
		page, _ := strconv.Atoi(values["page"])
		query := values["query"]
		if command == "recent" {
			query = values["artist"]
		}
		return serializeHistoryBrowseArgument(query, values["period"], page)
	}
	if command == "fmsettings" {
		if len(values) == 0 {
			return ""
		}
		filtered := map[string]string{}
		for key, value := range values {
			if value != "" {
				filtered[key] = value
			}
		}
		if len(filtered) == 0 {
			return ""
		}
		data, _ := json.Marshal(filtered)
		return "json:" + string(data)
	}
	if command == "fm" {
		var parts []string
		for _, key := range []string{"layout", "tracks", "cover"} {
			if values[key] != "" {
				parts = append(parts, key+"="+values[key])
			}
		}
		var buttons []string
		changed := false
		for _, name := range fmButtonNames {
			if values["button-"+name] != "" {
				changed = true
			}
			if values["button-"+name] == "on" {
				buttons = append(buttons, name)
			}
		}
		if changed {
			value := strings.Join(buttons, ",")
			if value == "" {
				value = "off"
			}
			parts = append(parts, "buttons="+value)
		}
		if values["footer"] != "" {
			parts = append(parts, "footer="+values["footer"])
		}
		if values["message"] != "" {
			parts = append(parts, "--", values["message"])
		}
		return strings.Join(parts, " ")
	}
	if command == "importmodify" {
		result := values["entity"] + " " + values["action"] + " " + values["name"]
		if values["action"] == "rename" {
			result += " | " + values["replacement"]
		}
		if values["preview"] == "yes" {
			result = "preview " + result
		}
		return result
	}
	separator := " "
	if command == "love" || command == "unlove" || command == "scrobble" || command == "lyrics" || command == "cover" {
		separator = " | "
	}
	var parts []string
	for _, f := range slashFields(command) {
		if value := values[f.name]; value != "" {
			parts = append(parts, value)
		}
	}
	return strings.Join(parts, separator)
}

func validateSlashFields(command string, data discord.SlashCommandInteractionData) string {
	if command == "autoposter" && data.String("action") == "schedule" && (data.String("frequency") == "" || data.String("kind") == "") {
		return "Choose a frequency and ranking kind to schedule a post."
	}
	if reason := validateSettingsUIFields(command, data.String("setting"), data.String("value")); reason != "" {
		return reason
	}
	if command == "love" || command == "unlove" || command == "lyrics" || command == "cover" {
		entity := "track"
		if command == "cover" {
			entity = "album"
		}
		if (data.String("artist") == "") != (data.String(entity) == "") {
			return "Provide both artist and " + entity + ", or omit both to use your latest listen."
		}
	}
	if command == "importmodify" && data.String("action") == "rename" && strings.TrimSpace(data.String("replacement")) == "" {
		return "Provide a replacement name when renaming imported metadata."
	}
	if command == "pixel" && data.String("action") == "reshuffle" {
		return "Reshuffle is only available for jumble."
	}
	return ""
}
