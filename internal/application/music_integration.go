package application

import (
	"context"
	"fmt"
	"strings"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/cache"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/gateway"
)

// Parent wiring (helpers are inert until called):
//
// Before constructing gateway options, when ENABLE_MUSIC_SCROBBLING == "true",
// set intents = musicIntents(intents). Append app.musicClientOptions() to the
// disgo.New options only in that branch. Compose membershipIntents with this
// updated slice, rather than overriding the music intents later.
//
// Before OpenGateway, call app.startMusicIntegration(ctx, musicIntegrationConfig{
// Enabled: os.Getenv("ENABLE_MUSIC_SCROBBLING") == "true",
// BotIDs: os.Getenv("MUSIC_BOT_IDS"),
// MessageContent: os.Getenv("ENABLE_MESSAGE_CONTENT") == "true",
// }); handle the error and defer the returned stop BEFORE deferring client.Close,
// so Discord closes before the worker stops. Always stop before closing storage.
// Enable Message Content Intent in the Discord developer portal too: unmentioned
// third-party bot embeds require it. Only sono-music/v1 producers are supported.
//
// Add musicCommands to allCommands' groups. Route music-scrobbling in execute
// after disabled-command checks, before linked-account lookup:
// return a.musicScrobblingCommand(ctx, id, argument).
// In slashFields, return musicSlashFields(command) when non-nil. The existing
// structuredSlashArgument/joinSlashFields handles its single action field.
// Ensure acceptsOptions("music-scrobbling") is true and register slash commands.
// Readiness below is local configuration/worker readiness, not gateway health.
type musicIntegrationConfig struct {
	Enabled, MessageContent bool
	BotIDs                  string
}

func musicIntents(intents []gateway.Intents) []gateway.Intents {
	result := append([]gateway.Intents(nil), intents...)
	return append(result, gateway.IntentGuilds, gateway.IntentGuildMessages, gateway.IntentGuildVoiceStates, gateway.IntentMessageContent)
}

func (a *application) musicClientOptions() []bot.ConfigOpt {
	// Install only the voice cache, preserving all other configured cache flags.
	voices := cache.NewVoiceStateCache(cache.NewGroupedCache[discord.VoiceState](cache.FlagVoiceStates, cache.FlagVoiceStates, cache.PolicyAll[discord.VoiceState]))
	return []bot.ConfigOpt{
		bot.WithCacheConfigOpts(cache.WithVoiceStateCache(voices)),
		bot.WithEventListenerFunc(a.onMusicMessage),
		bot.WithEventListenerFunc(a.onMusicVoiceStateUpdate),
	}
}

func (a *application) startMusicIntegration(ctx context.Context, config musicIntegrationConfig) (func(), error) {
	if !config.Enabled {
		return func() {}, nil
	}
	if a.store == nil || a.store.db == nil || a.music == nil || strings.TrimSpace(a.music.secret) == "" {
		return nil, fmt.Errorf("music scrobbling requires storage and SONOSPHERE_SHARED_SECRET")
	}
	if !config.MessageContent {
		return nil, fmt.Errorf("music scrobbling requires ENABLE_MESSAGE_CONTENT=true and the Discord portal intent")
	}
	if strings.TrimSpace(strings.ReplaceAll(config.BotIDs, ",", "")) == "" {
		return nil, fmt.Errorf("music scrobbling requires an explicit MUSIC_BOT_IDS allowlist")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return a.startMusicScrobbling(ctx, config.BotIDs)
}

func (a *application) musicReadiness() string {
	if a.music == nil || strings.TrimSpace(a.music.secret) == "" {
		return "missing SONOSPHERE_SHARED_SECRET"
	}
	value, ok := musicScrobblers.Load(a)
	if !ok {
		return "worker not started (operator must wire and enable integration)"
	}
	s := value.(*musicScrobbler)
	if s.ctx.Err() != nil {
		return "worker stopped"
	}
	if len(s.trusted) == 0 {
		return "no trusted bot IDs configured"
	}
	return "worker ready; gateway delivery and producer compatibility not verified"
}

var musicCommands = []commandDefinition{
	{"music-scrobbling", "Opt in to verified music-bot scrobbling, disable it, or check status."},
}

func musicSlashFields(command string) []slashField {
	if command != "music-scrobbling" {
		return nil
	}
	return []slashField{field("action", "Enable, disable, or check music-bot scrobbling", false, "enable", "disable", "status")}
}
