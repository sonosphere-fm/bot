package application

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"runtime/debug"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/omit"
	api "sono-bot/internal/sonosphere"
)

type application struct {
	store *accountStore
	music *sonosphere
}

type commandReply struct {
	flags      discord.MessageFlags
	content    string
	embeds     []discord.Embed
	files      []generatedFile
	components []discord.LayoutComponent
}

var commandDescriptions = []struct{ name, description string }{
	{"ping", "Check whether the bot is online."},
	{"login", "Securely link your Sonosphere account through its authorization page."},
	{"fm", "Show your currently playing track or latest scrobble."},
	{"lastfm", "Show your linked Sonosphere profile."},
	{"remove", "Delete your saved account link from this bot."},
	{"import", "Store Spotify or Apple Music history locally; manage or delete imports."},
	{"importmodify", "Edit imported metadata: [preview] artist|album|track rename OLD | NEW, or delete NAME."},
}

func slashCommands() []discord.ApplicationCommandCreate {
	definitions := commandSpecs()
	commands := make([]discord.ApplicationCommandCreate, 0, len(definitions))
	for _, definition := range definitions {
		// These informational helpers remain text-only to respect Discord's 100-command cap.
		if definition.textOnly {
			continue
		}
		command := discord.SlashCommandCreate{Name: definition.name, Description: definition.description}
		command.Options = definition.options
		command.IntegrationTypes = []discord.ApplicationIntegrationType{discord.ApplicationIntegrationTypeGuildInstall, discord.ApplicationIntegrationTypeUserInstall}
		command.Contexts = []discord.InteractionContextType{discord.InteractionContextTypeGuild, discord.InteractionContextTypeBotDM, discord.InteractionContextTypePrivateChannel}
		if definition.guildOnly {
			command.IntegrationTypes = []discord.ApplicationIntegrationType{discord.ApplicationIntegrationTypeGuildInstall}
			command.Contexts = []discord.InteractionContextType{discord.InteractionContextTypeGuild}
		}
		if definition.managerOnly {
			permissions := discord.PermissionManageGuild | discord.PermissionBanMembers
			command.DefaultMemberPermissions = omit.NewPtr(permissions)
		}
		if supportsUser(definition.name) {
			command.Options = append(command.Options, discord.ApplicationCommandOptionString{Name: "user", Description: "Discord mention/ID or sono:username"})
		}
		if definition.name != "login" && definition.name != "remove" && definition.name != "connect" && definition.name != "disconnect" {
			command.Options = append(command.Options, discord.ApplicationCommandOptionBool{Name: "private", Description: "Only you can see this response"})
		}
		commands = append(commands, command)
	}
	return commands
}

func knownCommand(name string) bool {
	for _, definition := range allCommands() {
		if definition.name == name {
			return true
		}
	}
	if isPostingCommand(name) {
		return true
	}
	if isFeaturedCommand(name) {
		return true
	}
	if isLinkCommand(name) {
		return true
	}
	if isGameCommand(name) {
		return true
	}
	if isCrownCommand(name) {
		return true
	}
	if isSessionCommand(name) {
		return true
	}
	if isVisualCommand(name) {
		return true
	}
	if isGuildCommand(name) {
		return true
	}
	if isHistoryCommand(name) {
		return true
	}
	if isSocialCommand(name) {
		return true
	}
	for _, definition := range commandDescriptions {
		if definition.name == name {
			return true
		}
	}
	return false
}

func (a *application) execute(ctx context.Context, id, command, argument string) (reply commandReply) {
	start := time.Now()
	defer func() {
		if failure := recover(); failure != nil {
			slog.Error("command panic", "command", command, "stack", string(debug.Stack()))
			reply = commandReply{content: "Something went wrong. Please try again."}
		}
		slog.Debug("command completed", "command", command, "duration", time.Since(start), "canceled", ctx.Err() != nil)
	}()
	return a.dispatchCommand(ctx, id, command, argument)
}

func (a *application) dispatchCommand(ctx context.Context, id, command, argument string) commandReply {
	ctx = a.customizationContext(ctx)
	if reason := a.commandRestriction(ctx, command); reason != "" {
		return commandReply{content: reason}
	}
	if reply, handled := a.mergedCommand(ctx, id, command, argument); handled {
		return reply
	}
	if command == "importmodify" {
		if private, _ := ctx.Value(privateResponseKey{}).(bool); !private {
			return commandReply{content: "Use /importmodify so import edits stay private."}
		}
		return a.editImports(ctx, id, argument)
	}
	caller, _ := ctx.Value(commandContextKey{}).(commandContext)
	if isCustomizationCommand(command) {
		return a.customization(ctx, id, command, argument)
	}
	if caller.channel != "" && command != "togglecommand" && (a.store.preference(ctx, "channel:"+caller.channel, "disabled:all") == "off" || a.store.preference(ctx, "channel:"+caller.channel, "disabled:"+command) == "off") {
		return commandReply{content: "This command is disabled in this channel."}
	}
	if command == "importmode" || command == "importdebug" {
		if private, _ := ctx.Value(privateResponseKey{}).(bool); !private {
			return commandReply{content: "Use the private slash command to manage imports."}
		}
		if command == "importmode" {
			return a.importMode(ctx, id, argument)
		}
		return a.importDebug(ctx, id, argument)
	}
	if isServerFeaturedCommand(command) {
		return a.serverFeatured(ctx, command, argument)
	}
	if command == "crownseeder" || command == "killallseededcrowns" || command == "crownhistory" {
		return a.seedCrowns(ctx, id, command, argument)
	}
	if isPostingCommand(command) {
		return a.postingCommand(ctx, command, argument)
	}
	if caller.guild != "" && command != "toggleservercommand" && a.store.preference(ctx, "guild:"+caller.guild, "disabled:"+command) == "off" {
		return commandReply{content: "This command is disabled in this server."}
	}
	if reply, handled := a.membershipCommand(ctx, command); handled {
		return reply
	}
	if command == "settings" {
		return a.settingsOverview(ctx, id, argument)
	}
	if command == "fmsettings" || command == "mode" {
		return a.fmSettingsCommand(ctx, id, command, argument)
	}
	if command == "music-scrobbling" {
		return a.musicScrobblingCommand(ctx, id, argument)
	}
	if reply, handled := a.dispatchSpotifyCommand(ctx, id, command, argument); handled {
		return reply
	}
	if command == "discogs" || command == "collection" {
		return a.discogsCommand(ctx, id, "", command, argument)
	}
	if isFeaturedCommand(command) {
		return a.featuredCommand(ctx, command)
	}
	if isGuildCommand(command) {
		return a.guildCommand(ctx, "", command, argument)
	}
	if isCrownCommand(command) {
		return a.crownCommand(ctx, id, command, argument)
	}
	if command == "ping" {
		return commandReply{content: "Pong!"}
	}
	if command == "import" {
		if private, _ := ctx.Value(privateResponseKey{}).(bool); !private {
			return commandReply{content: "Use /import privately with a file attachment."}
		}
		return a.importHistory(ctx, id, argument)
	}
	if isSessionCommand(command) {
		if private, _ := ctx.Value(privateResponseKey{}).(bool); command == "connect" && !private {
			return commandReply{content: "Use the slash version of this command so authorization responses stay private."}
		}
		return a.sessionCommand(ctx, id, command, argument)
	}
	if command == "login" {
		if private, _ := ctx.Value(privateResponseKey{}).(bool); !private {
			return commandReply{content: "Use /login to authorize Sonosphere in a private response."}
		}
		return a.login(ctx, id, "")
	}
	if command == "remove" {
		removed, err := a.store.remove(ctx, id)
		if err != nil {
			return storageFailure(err)
		}
		if !removed {
			return commandReply{content: "You don't have an account linked. Use `/login username` to connect one."}
		}
		return commandReply{content: "Your saved account link has been deleted. Your Sonosphere account is unchanged."}
	}
	if command == "help" || command == "info" || command == "status" {
		return a.socialCommand(ctx, id, "", command, argument)
	}
	if argument == "help" {
		return a.socialCommand(ctx, id, "", "help", command)
	}
	if command == "outofsync" || command == "frequently-asked" {
		return a.linkCommand(ctx, "", command, argument)
	}

	username, err := a.store.username(ctx, id)
	if selected, _ := ctx.Value(selectedUserKey{}).(string); selected != "" && supportsUser(command) {
		username, err = a.resolveUser(ctx, selected)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return commandReply{content: "Link your Sonosphere account through authorization with `/login`."}
	}
	if err != nil {
		return storageFailure(err)
	}
	if command == "lastfm" {
		return commandReply{content: "Your linked Sonosphere profile: " + profileURL(username)}
	}
	if command == "judge" {
		return a.judge(ctx, username, argument)
	}
	if command == "countrychart" {
		return a.countryChart(ctx, username, argument)
	}
	if command == "genre" || command == "country" || command == "topgenres" || command == "topcountries" {
		return a.metadataCommand(ctx, username, command, argument)
	}
	if isLinkCommand(command) {
		return a.linkCommand(ctx, username, command, argument)
	}
	if isGameCommand(command) {
		return a.gameCommand(ctx, id, username, command, argument)
	}
	if isVisualCommand(command) {
		return a.visualCommand(ctx, username, command, argument)
	}
	if isHistoryCommand(command) {
		return a.historyCommand(ctx, username, command, argument)
	}
	if isSocialCommand(command) {
		return a.socialCommand(ctx, id, username, command, argument)
	}
	return a.applyFMAccent(ctx, id, "fm", a.fmWithOptions(ctx, id, username, argument))
}

func (a *application) login(ctx context.Context, id, input string) commandReply {
	return a.sessionCommand(ctx, id, "connect", "")
}

func validUsername(username string) bool {
	if len(username) == 0 || len(username) > 256 {
		return false
	}
	for _, char := range username {
		if unicode.IsSpace(char) || unicode.IsControl(char) {
			return false
		}
	}
	return true
}

func profileURL(username string) string {
	return "https://sonosphere.fm/user/" + url.PathEscape(username)
}

func (a *application) nowPlaying(ctx context.Context, username string) commandReply {
	tracks, err := a.music.recent(ctx, username)
	if err != nil {
		return apiFailure(err)
	}
	if len(tracks) == 0 {
		return commandReply{content: "No listening history found for " + profileURL(username) + ". Scrobble a track and try again."}
	}
	embed := trackEmbed(username, tracks[0])
	if embed.Image != nil {
		if color, ok := a.music.artworkColor(ctx, embed.Image.URL); ok {
			embed = embed.WithColor(color)
		}
	}
	return commandReply{embeds: []discord.Embed{embed}}
}

func trackEmbed(username string, track recentTrack) discord.Embed {
	status := "Latest scrobble"
	if track.Attr.NowPlaying == "true" {
		status = "Now playing"
	}
	embed := discord.NewEmbed().
		WithTitle(status+" — "+username).
		WithURL(profileURL(username)).
		WithColor(0xD51007).
		AddField("Track", embedText(track.Name), false).
		AddField("Artist", embedText(track.Artist.Name), true)
	if track.Album.Name != "" {
		embed = embed.AddField("Album", embedText(track.Album.Name), true)
	}
	for i := len(track.Images) - 1; i >= 0; i-- {
		if safeImageURL(track.Images[i].URL) {
			embed = embed.WithImage(track.Images[i].URL)
			break
		}
	}
	if track.Attr.NowPlaying != "true" {
		if unix, err := strconv.ParseInt(track.Date.Unix, 10, 64); err == nil {
			embed = embed.WithTimestamp(time.Unix(unix, 0)).WithFooterText("Scrobbled")
		}
	}
	return embed
}

func embedText(value string) string {
	if value == "" {
		return "Unknown"
	}
	value = strings.NewReplacer("\\", "\\\\", "*", "\\*", "_", "\\_", "`", "\\`", "|", "\\|").Replace(value)
	runes := []rune(value)
	if len(runes) > 900 {
		value = string(runes[:899]) + "…"
	}
	return value
}

func safeImageURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != "" && len(raw) <= 2048
}

func apiFailure(err error) commandReply {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return commandReply{content: "Sonosphere took too long to respond. Try again."}
	}
	var sharedError *api.APIError
	if errors.As(err, &sharedError) {
		err = &sonosphereError{Code: sharedError.Code}
	}
	var apiError *sonosphereError
	if errors.As(err, &apiError) {
		switch apiError.Code {
		case 6:
			return commandReply{content: "Sonosphere couldn't find that. Check the name and try again."}
		case 4, 9:
			return commandReply{content: "Your authorization expired. Reconnect with /connect."}
		case 17:
			return commandReply{content: "That Sonosphere user's recent tracks are private."}
		case 10, 26:
			return commandReply{content: "The bot's Sonosphere API key is invalid or suspended. Please contact the bot operator."}
		case 29:
			return commandReply{content: "Sonosphere is rate-limiting requests. Please try again in a minute."}
		}
	}
	slog.Warn("Sonosphere request failed", "error", err)
	return commandReply{content: "Sonosphere is unavailable or busy right now. Please try again shortly."}
}

func storageFailure(err error) commandReply {
	slog.Error("account database operation failed", "error", err)
	return commandReply{content: "I couldn't access the account database. Please try again shortly."}
}

func parseMention(content, botID string) (string, string, bool) {
	fields := strings.Fields(content)
	if len(fields) < 2 || (fields[0] != "<@"+botID+">" && fields[0] != "<@!"+botID+">") {
		return "", "", false
	}
	name := strings.ToLower(fields[1])
	if canonical, ok := commandAliases[name]; ok {
		name = canonical
	}
	return name, strings.Join(fields[2:], " "), knownCommand(name)
}

var commandAliases = map[string]string{
	"r": "recent", "sr": "search", "find": "search", "p": "plays", "u": "update", "stats": "profile", "lfm": "lastfm",
	"ta": "topartists", "artists": "topartists", "tab": "topalbums", "tt": "toptracks", "ap": "artistplays", "abp": "albumplays", "tp": "trackplays",
	"str": "streak", "dd": "discoverydate", "last": "lastlistened", "d": "discoveries", "pc": "pace", "ms": "milestone", "o": "overview",
	"f": "friends", "friendsfm": "friends", "addfriends": "addfriend", "removefriends": "removefriend", "t": "taste", "md": "mode",
	"gwk": "globalwhoknows", "gw": "globalwhoknows", "gwka": "globalwhoknowsalbum", "gwa": "globalwhoknowsalbum", "gwkt": "globalwhoknowstrack", "gwt": "globalwhoknowstrack",
	"fwk": "friendwhoknows", "fw": "friendwhoknows", "fwkab": "friendwhoknowsalbum", "fwa": "friendwhoknowsalbum", "fwkt": "friendwhoknowstrack", "fwt": "friendwhoknowstrack",
	"wk": "whoknows", "w": "whoknows", "wkab": "whoknowsalbum", "wa": "whoknowsalbum", "wktr": "whoknowstrack", "wt": "whoknowstrack", "mb": "members", "sa": "serverartists", "st": "servertracks", "sblb": "scrobbleleaderboard", "tlb": "timeleaderboard",
	"a": "artist", "ab": "album", "tr": "track", "ao": "artistoverview", "at": "artisttracks", "aa": "artistalbums", "abt": "albumtracks", "td": "trackdetails", "strs": "streakhistory", "agaps": "albumgaps", "tgaps": "trackgaps",
}

func (a *application) onMessageCreate(event *events.MessageCreate) {
	if event.Message.Author.Bot || event.Message.WebhookID != nil {
		return
	}
	content := event.Message.Content
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	caller := commandContext{id: event.Message.Author.ID.String(), channel: event.ChannelID.String()}
	if event.GuildID != nil {
		caller.guild = event.GuildID.String()
	}
	if event.Message.Member != nil {
		caller.roles = []string{}
		for _, role := range event.Message.Member.RoleIDs {
			caller.roles = append(caller.roles, role.String())
		}
		permissions := event.Client().Caches.MemberPermissions(*event.Message.Member)
		caller.manager = canManage(permissions)
	}
	ctx = context.WithValue(ctx, commandContextKey{}, caller)
	ctx = context.WithValue(ctx, clientContextKey{}, event.Client())
	if err := a.observeGuildActivity(ctx, caller.guild, caller.id); err != nil {
		slog.Warn("record guild activity", "error", err)
	}
	guess := content
	for _, mention := range []string{"<@" + event.Client().ID().String() + ">", "<@!" + event.Client().ID().String() + ">"} {
		if strings.HasPrefix(guess, mention) {
			guess = strings.TrimSpace(strings.TrimPrefix(guess, mention))
			if len(guess) >= 6 && strings.EqualFold(guess[:6], "guess ") {
				guess = strings.TrimSpace(guess[6:])
			}
			break
		}
	}
	if result := a.checkGuess(ctx, caller.channel, caller.id, guess); result != "" {
		if _, err := event.Client().Rest.CreateMessage(event.ChannelID, discord.NewMessageCreate().WithEmbeds(noticeEmbed(result)).WithAllowedMentions(&discord.AllowedMentions{})); err != nil {
			slog.Error("send game result", "error", err)
		}
		return
	}
	prefix := a.store.preference(ctx, "guild:"+caller.guild, "prefix")
	if prefix == "" {
		prefix = envDefault("SONOSBOT_PREFIX", ".")
	}
	if strings.HasPrefix(content, prefix) {
		content = "<@" + event.Client().ID().String() + "> " + strings.TrimPrefix(content, prefix)
	}
	command, argument, ok := a.parseCustomizedMention(ctx, caller, content, event.Client().ID().String())
	if !ok {
		return
	}
	if command == "refreshmembers" || isVisualCommand(command) || command == "countrychart" {
		var stop context.CancelFunc
		ctx, stop = context.WithTimeout(context.WithoutCancel(ctx), commandTimeout(command))
		defer stop()
	}
	if err := a.observeBotActivity(ctx, caller.id); err != nil {
		slog.Warn("record bot activity", "error", err)
	}
	stopTyping := keepTyping(ctx, event.Client().Rest, event.ChannelID)
	defer stopTyping()
	if argument == "" && event.Message.ReferencedMessage != nil && event.Message.ReferencedMessage.Author.ID == event.Client().ID() {
		for _, embed := range event.Message.ReferencedMessage.Embeds {
			for _, field := range embed.Fields {
				if field.Name == "Artist" && (strings.HasPrefix(command, "artist") || strings.Contains(command, "whoknows")) {
					argument = field.Value
				}
				if field.Name == "Album" && (strings.HasPrefix(command, "album") || command == "whoknowsalbum") {
					argument = field.Value
				}
				if field.Name == "Track" && (strings.HasPrefix(command, "track") || command == "whoknowstrack") {
					argument = field.Value
				}
			}
		}
	}
	reply := a.execute(ctx, event.Message.Author.ID.String(), command, argument)
	react := fmReactionReply(command, false, reply)
	reply = a.prepareReply(ctx, caller.id, reply)
	message := discord.NewMessageCreate().WithContent(reply.content).WithEmbeds(reply.embeds...)
	message = message.WithComponents(reply.components...)
	message = message.WithFlags(reply.flags)
	for _, file := range reply.files {
		message = message.AddFile(file.name, "Generated listening statistics", bytes.NewReader(file.data))
	}
	message = message.WithAllowedMentions(&discord.AllowedMentions{})
	if sent, err := event.Client().Rest.CreateMessage(event.ChannelID, message); err != nil {
		slog.Error("send mention response", "command", command, "error", err)
	} else if react {
		a.addFMReactions(ctx, event.Client(), caller, sent.ID)
	}
}

func (a *application) onCommand(event *events.ApplicationCommandInteractionCreate) {
	if event.Data.Type() != discord.ApplicationCommandTypeSlash {
		return
	}
	data := event.SlashCommandInteractionData()
	name := data.CommandName()
	if !knownCommand(name) {
		return
	}
	private := spotifyRequiresPrivate(name) || name == "live" || name == "login" || name == "remove" || name == "lastfm" || name == "import" || name == "importmodify" || name == "importmode" || name == "importdebug" || isSessionCommand(name) || data.Bool("private")
	if err := event.DeferCreateMessage(private); err != nil {
		slog.Error("defer slash response", "error", err)
		return
	}
	argument := structuredSlashArgument(name, data)
	ctx, cancel := context.WithTimeout(context.Background(), commandTimeout(name))
	defer cancel()
	ctx = context.WithValue(ctx, privateResponseKey{}, private)
	if supportsUser(name) {
		ctx = context.WithValue(ctx, selectedUserKey{}, data.String("user"))
	}
	if name == "import" {
		attachment := data.Attachment("file")
		if attachment.URL != "" {
			ctx = context.WithValue(ctx, attachmentContextKey{}, importAttachment{URL: attachment.URL, Filename: attachment.Filename})
		}
	}
	caller := commandContext{id: event.User().ID.String(), channel: event.Channel().ID().String()}
	if event.GuildID() != nil {
		caller.guild = event.GuildID().String()
	}
	if event.Member() != nil {
		caller.roles = []string{}
		for _, role := range event.Member().RoleIDs {
			caller.roles = append(caller.roles, role.String())
		}
		caller.manager = canManage(event.Member().Permissions)
	}
	ctx = context.WithValue(ctx, commandContextKey{}, caller)
	ctx = context.WithValue(ctx, clientContextKey{}, event.Client())
	if err := a.observeBotActivity(ctx, caller.id); err != nil {
		slog.Warn("record bot activity", "error", err)
	}
	var reply commandReply
	if problem := validateSlashFields(name, data); problem != "" {
		reply = commandReply{content: problem}
	} else {
		reply = a.execute(ctx, event.User().ID.String(), name, argument)
	}
	react := fmReactionReply(name, private, reply)
	reply = a.prepareReply(ctx, caller.id, reply)
	message := discord.NewMessageUpdate().WithContent(reply.content).WithEmbeds(reply.embeds...)
	message = message.WithComponents(reply.components...)
	message = message.WithFlags(reply.flags)
	for _, file := range reply.files {
		message = message.AddFile(file.name, "Generated listening statistics", bytes.NewReader(file.data))
	}
	message = message.WithAllowedMentions(&discord.AllowedMentions{})
	sent, err := event.Client().Rest.UpdateInteractionResponse(event.ApplicationID(), event.Token(), message)
	if err != nil {
		slog.Error("send slash response", "command", name, "error", fmt.Errorf("update interaction: %w", err))
	} else if react {
		a.addFMReactions(ctx, event.Client(), caller, sent.ID)
	}
}
