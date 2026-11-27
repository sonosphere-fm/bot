package application

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/disgoorg/disgo/discord"
)

func TestHelpBrowserListsEveryCommand(t *testing.T) {
	if len(helpCategories) > 5 {
		t.Fatal("too many categories")
	}
	var output strings.Builder
	for category := range helpCategories {
		count := 0
		for _, command := range allCommands() {
			if helpCategory(command.name) == category {
				count++
			}
		}
		for page := 0; page < max(1, (count+11)/12); page++ {
			reply := helpPanel("123", category, page)
			if !reply.flags.Has(discord.MessageFlagIsComponentsV2) || reply.content != "" || len(reply.embeds) != 0 {
				t.Fatal("help must be a Components V2-only message")
			}
			container := reply.components[0].(discord.ContainerComponent)
			text := container.Components[2].(discord.TextDisplayComponent).Content
			if discordTextLength(text) > 4000 {
				t.Fatal("help page exceeds text display limit")
			}
			if _, err := json.Marshal(discord.NewMessageCreate().WithFlags(reply.flags).WithComponents(reply.components...)); err != nil {
				t.Fatal(err)
			}
			output.WriteString(text)
		}
	}
	for _, command := range allCommands() {
		if !strings.Contains(output.String(), "`/"+command.name+"`") && !strings.Contains(output.String(), "`"+command.name+"`") {
			t.Errorf("missing command %s", command.name)
		}
	}
}
