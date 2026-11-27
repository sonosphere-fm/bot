package application

import (
	"sort"
	"time"

	"github.com/disgoorg/disgo/discord"
)

// commandSpec is the shared presentation and registration contract. The legacy
// handler groups contribute descriptions; all consumers use this merged view.
type commandSpec struct {
	name, description                string
	aliases                          []string
	category                         int
	textOnly, guildOnly, managerOnly bool
	options                          []discord.ApplicationCommandOption
	timeout                          time.Duration
}

func commandSpecs() []commandSpec {
	definitions := allCommands()
	specs := make([]commandSpec, 0, len(definitions))
	for _, definition := range definitions {
		spec := commandSpec{
			name: definition.name, description: definition.description,
			category: helpCategory(definition.name), textOnly: textOnly(definition.name),
			options: structuredSlashOptions(definition.name), timeout: commandTimeout(definition.name),
		}
		for alias, target := range commandAliases {
			if target == spec.name {
				spec.aliases = append(spec.aliases, alias)
			}
		}
		sort.Strings(spec.aliases)
		spec.guildOnly = isGuildCommand(spec.name) || isCrownCommand(spec.name) || isServerFeaturedCommand(spec.name) || spec.name == "refreshmembers" || spec.name == "serversettings" || spec.name == "whoknowsgenre" || spec.name == "crownseeder" || spec.name == "killallseededcrowns" || spec.name == "crownhistory"
		switch spec.name {
		case "prefix", "block", "unblock", "toggleservercommand", "allowedroles", "blockedroles", "crownroles", "fmbotactivitythreshold", "serveractivitythreshold", "crownactivitythreshold", "refreshmembers", "crownthreshold", "crownblock", "killcrown", "killallcrowns", "removeusercrowns", "togglecrowns", "crownseeder", "killallseededcrowns", "serverfeatured", "addwebhook", "testwebhook", "autoposter", "botmanagementroles", "servershortcuts", "serverreactions":
			spec.managerOnly, spec.guildOnly = true, true
		}
		specs = append(specs, spec)
	}
	return specs
}
