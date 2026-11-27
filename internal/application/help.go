package application

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/disgoorg/disgo/discord"
)

var helpCategories = []string{"Listening & discovery", "Friends & rankings", "Charts & games", "Account & integrations", "Server & management"}

func helpCategory(name string) int {
	if isVisualCommand(name) || isGameCommand(name) || name == "countrychart" {
		return 2
	}
	if isGuildCommand(name) || isCrownCommand(name) || isServerFeaturedCommand(name) || isCustomizationCommand(name) || name == "serversettings" || name == "refreshmembers" || name == "crownseeder" || name == "killallseededcrowns" || name == "crownhistory" || name == "autoposter" {
		return 4
	}
	if strings.Contains(name, "friend") || strings.Contains(name, "whoknows") || name == "taste" || name == "affinity" {
		return 1
	}
	if isSessionCommand(name) || strings.HasPrefix(name, "import") || strings.HasPrefix(name, "spotify") || name == "login" || name == "remove" || name == "settings" || name == "fmsettings" || name == "mode" || name == "localization" || name == "privacy" || name == "discogs" || name == "collection" || name == "music-scrobbling" || name == "help" || name == "info" || name == "status" || name == "ping" {
		return 3
	}
	return 0
}

func helpPanel(owner string, category, page int) commandReply {
	category = max(0, min(category, len(helpCategories)-1))
	var commands []commandSpec
	for _, command := range commandSpecs() {
		if command.category == category {
			commands = append(commands, command)
		}
	}
	sort.Slice(commands, func(i, j int) bool { return commands[i].name < commands[j].name })
	const perPage = 12
	pages := max(1, (len(commands)+perPage-1)/perPage)
	page = max(0, min(page, pages-1))
	menu := discord.NewStringSelectMenu("help:"+owner, "Choose a command category")
	for i, label := range helpCategories {
		menu = menu.AddOptions(discord.NewStringSelectMenuOption(label, strconv.Itoa(i)).WithDefault(i == category))
	}
	var lines []string
	for _, command := range commands[page*perPage : min(len(commands), (page+1)*perPage)] {
		label := "`/" + command.name + "`"
		if command.textOnly {
			label = "`" + command.name + "` · text"
		}
		lines = append(lines, label+" — "+command.description)
	}
	prefix := fmt.Sprintf("helppage:%s:%d:", owner, category)
	container := discord.NewContainer(
		discord.NewTextDisplay("## Commands"),
		discord.NewActionRow(menu),
		discord.NewTextDisplay("### "+helpCategories[category]+"\n"+strings.Join(lines, "\n")),
		discord.NewActionRow(
			discord.NewSecondaryButton("Previous", prefix+strconv.Itoa(page-1)).WithDisabled(page == 0),
			discord.NewSecondaryButton(fmt.Sprintf("%d / %d", page+1, pages), prefix+strconv.Itoa(page)).WithDisabled(true),
			discord.NewSecondaryButton("Next", prefix+strconv.Itoa(page+1)).WithDisabled(page == pages-1),
		),
		discord.NewTextDisplay(fmt.Sprintf("-# %d commands", len(commands))),
	).WithAccentColor(0x6e80e8)
	return commandReply{flags: discord.MessageFlagIsComponentsV2, components: []discord.LayoutComponent{container}}
}
