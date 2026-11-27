package application

import (
	"testing"

	"github.com/disgoorg/disgo/discord"
)

func TestSlashCommandsHaveNamedOptions(t *testing.T) {
	for _, raw := range slashCommands() {
		command := raw.(discord.SlashCommandCreate)
		optional := false
		for _, rawOption := range command.Options {
			if rawOption.OptionName() == "options" {
				t.Fatalf("%s still exposes raw text options", command.Name)
			}
			required := false
			switch option := rawOption.(type) {
			case discord.ApplicationCommandOptionString:
				required = option.Required
			case discord.ApplicationCommandOptionInt:
				required = option.Required
			}
			if required && optional {
				t.Fatalf("%s has required option after optional", command.Name)
			}
			if !required {
				optional = true
			}
		}
	}
	options := structuredSlashOptions("toggleservercommand")
	if len(options) != 2 || options[0].OptionName() != "command-name" || options[1].OptionName() != "status" {
		t.Fatalf("wrong toggle fields: %+v", options)
	}
	status := options[1].(discord.ApplicationCommandOptionString)
	if !status.Required || len(status.Choices) != 2 {
		t.Fatal("status must be a required dropdown")
	}
}

func TestSlashArgumentsAdaptToCommandHandlers(t *testing.T) {
	for _, test := range []struct {
		command string
		values  map[string]string
		want    string
	}{
		{"toggleservercommand", map[string]string{"command-name": "pixel", "status": "off"}, "pixel off"},
		{"scrobble", map[string]string{"artist": "Yung Lean", "track": "Ginseng Strip 2002", "album": "Unknown Death 2002"}, "Yung Lean | Ginseng Strip 2002 | Unknown Death 2002"},
		{"chart", map[string]string{"size": "5x5", "period": "monthly"}, "5x5 monthly"},
		{"importmodify", map[string]string{"entity": "artist", "action": "rename", "name": "Old Artist", "replacement": "New Artist", "preview": "yes"}, "preview artist rename Old Artist | New Artist"},
	} {
		if got := joinSlashFields(test.command, test.values); got != test.want {
			t.Errorf("%s: got %q want %q", test.command, got, test.want)
		}
	}
}
