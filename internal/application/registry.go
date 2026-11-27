package application

type commandDefinition = struct{ name, description string }

func allCommands() []commandDefinition {
	groups := [][]commandDefinition{commandDescriptions, historyCommands, socialCommands, guildCommands, visualCommands, sessionCommands, crownCommands, gameCommands, linkCommands, featuredCommands, customizationCommands}
	var definitions []commandDefinition
	definitions = append(definitions, settingsUICommands...)
	definitions = append(definitions, membershipCommands...)
	definitions = append(definitions, musicCommands...)
	definitions = append(definitions, spotifyIntegrationCommands...)
	definitions = append(definitions, []commandDefinition{
		{"similar", "Discover similar artists and see which ones you already know."},
		{"whoknowsgenre", "Rank this server's listeners of a genre."},
		{"sonosphere", "Show a Sonosphere profile link."},
		{"serversettings", "Show server bot settings."},
		{"live", "Use API-backed commands: live COMMAND [options]."},
	}...)
	definitions = append(definitions, []commandDefinition{{"countrychart", "Draw your listening countries on a world map."}, {"judge", "Get a configured AI perspective on your cached taste."}, {"discogs", "Link or manage your public Discogs collection."}, {"collection", "Browse a public Discogs record collection."}}...)
	for _, group := range groups {
		definitions = append(definitions, group...)
	}
	definitions = append(definitions, postingCommands...)
	definitions = append(definitions, serverFeaturedCommands...)
	definitions = append(definitions, []commandDefinition{
		{"crownseeder", "Seed artist crowns from eligible server listeners."},
		{"killallseededcrowns", "Remove automatically seeded crowns in this server."},
		{"crownhistory", "Show ownership history for an artist crown."},
		{"genre", "Show Sonosphere tags for an artist."},
		{"country", "Show an artist's MusicBrainz country."},
		{"topgenres", "Top Sonosphere artist tags, weighted by cached plays."},
		{"topcountries", "Top MusicBrainz artist countries, weighted by cached plays."},
		{"importmode", "Choose sonosphere-only, full, until-scrobbling or smart import merging."},
		{"importdebug", "Inspect your imported history and merge diagnostics."},
	}...)
	return definitions
}

func acceptsOptions(name string) bool {
	return name != "ping" && name != "login" && name != "fm" && name != "lastfm" && name != "remove"
}

func textOnly(name string) bool {
	if name == "live" {
		return false
	}
	if name == "similar" || name == "whoknowsgenre" || name == "sonosphere" || name == "serversettings" || name == "lastfm" {
		return true
	}
	if name == "autoposter" {
		return false
	}
	if name == "genre" || name == "country" || name == "topgenres" || name == "topcountries" || name == "crownseeder" || name == "killallseededcrowns" || name == "crownhistory" || isServerFeaturedCommand(name) || name == "importdebug" {
		return true
	}
	switch name {
	case "artistoverview", "trackdetails", "albumgaps", "trackgaps", "streakhistory", "artistalbums":
		return true
	case "info", "status", "outofsync", "frequently-asked", "graph", "crownblockedmembers", "shortcuts", "servershortcuts", "userreactions", "serverreactions", "accent", "togglecommand", "botmanagementroles", "addwebhook", "testwebhook", "autoposter", "artistpace", "artistmilestone", "rateyourmusic":
		return true
	case "removeallfriends", "killallcrowns":
		return true
	case "featuredlog", "crownleaderboard", "blockedmembers", "settings", "crownroles", "killcrown", "removeusercrowns", "remove":
		return true
	}
	return false
}

func supportsUser(name string) bool {
	return name == "fm" || name == "lastfm" || (isHistoryCommand(name) && name != "update") || isVisualCommand(name) || isLinkCommand(name)
}
