package application

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/disgoorg/disgo"
	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
	"github.com/joho/godotenv"
)

func Run() error {
	slog.Info("starting Sono Bot")
	if err := godotenv.Load(); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("load .env: %w", err)
	}
	if os.Getenv("SONOSBOT_DEBUG") == "true" {
		slog.SetLogLoggerLevel(slog.LevelDebug)
	}

	token := strings.TrimSpace(os.Getenv("DISCORD_TOKEN"))
	if token == "" {
		return fmt.Errorf("DISCORD_TOKEN must be set to your bot token")
	}
	key := strings.TrimSpace(os.Getenv("SONOSPHERE_API_KEY"))
	if key == "" {
		return fmt.Errorf("SONOSPHERE_API_KEY must be set to your Sonosphere API key")
	}
	path := os.Getenv("DATABASE_PATH")
	if path == "" {
		path = envDefault("SONOSBOT_DB", "sono-bot.db")
	}
	store, err := openStore(path)
	if err != nil {
		return err
	}
	defer store.db.Close()
	slog.Info("account database opened")
	if err = store.ensureImportModes(context.Background()); err != nil {
		return fmt.Errorf("initialize import modes: %w", err)
	}
	app := &application{store: store, music: newSonosphere(key)}
	// This deployment's high-limit Sonosphere key does not need the old 4 rps cap.
	app.music.requestInterval = 20 * time.Millisecond
	if value := os.Getenv("SONOSPHERE_REQUEST_INTERVAL_MS"); value != "" {
		ms, parseErr := strconv.Atoi(value)
		if parseErr != nil || ms < 0 || ms > 60000 {
			return fmt.Errorf("SONOSPHERE_REQUEST_INTERVAL_MS must be between 0 and 60000")
		}
		app.music.requestInterval = time.Duration(ms) * time.Millisecond
	}
	app.music.secret = os.Getenv("SONOSPHERE_SHARED_SECRET")
	merged, err := app.startMerged()
	if err != nil {
		return fmt.Errorf("initialize merged command system: %w", err)
	}
	defer mergedBots.Delete(app)
	if email := strings.TrimSpace(os.Getenv("LRC_RED_CONTACT_EMAIL")); email != "" {
		app.music.lyricsIdentity = "SonoBot/1.0 (https://sonosphere.fm; " + email + ")"
	}
	intents := []gateway.Intents{gateway.IntentGuilds, gateway.IntentGuildMessages, gateway.IntentDirectMessages}
	if os.Getenv("ENABLE_MESSAGE_CONTENT") == "true" || os.Getenv("SONOSBOT_TEXT_COMMANDS") == "true" {
		intents = append(intents, gateway.IntentMessageContent)
	}
	musicEnabled := os.Getenv("ENABLE_MUSIC_SCROBBLING") == "true"
	if musicEnabled {
		intents = musicIntents(intents)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	spotifyConfig, err := loadSpotifyIntegrationConfig(os.Getenv)
	if err != nil {
		return err
	}
	if spotifyConfig.Enabled && spotifyConfig.Remote.RedirectURI != "" && spotifyConfig.Remote.ListenAddress == "" {
		return fmt.Errorf("SPOTIFY_LISTEN_ADDRESS is required to expose the OAuth callback in this executable")
	}
	_, stopSpotify, err := app.startSpotifyIntegration(ctx, spotifyConfig)
	if err != nil {
		return err
	}
	defer stopSpotify()

	slog.Info("initializing Discord client")
	opts := []bot.ConfigOpt{
		bot.WithGatewayConfigOpts(gateway.WithIntents(intents...)),
		bot.WithEventListenerFunc(app.onMessageCreate),
		bot.WithEventListenerFunc(app.onCommand),
		bot.WithEventListenerFunc(app.onComponent),
	}
	if os.Getenv("ENABLE_GUILD_MEMBERS") == "true" || os.Getenv("SONOSBOT_MEMBERS_INTENT") == "true" {
		opts = append(opts, bot.WithGatewayConfigOpts(gateway.WithIntents(membershipIntents(intents)...)))
		opts = append(opts, app.membershipClientOptions()...)
	}
	if musicEnabled {
		opts = append(opts, app.musicClientOptions()...)
	}
	client, err := disgo.New(token, opts...)
	if err != nil {
		return fmt.Errorf("create client: %w", err)
	}
	merged.Client = client
	stopMusic, err := app.startMusicIntegration(ctx, musicIntegrationConfig{Enabled: musicEnabled, MessageContent: os.Getenv("ENABLE_MESSAGE_CONTENT") == "true", BotIDs: os.Getenv("MUSIC_BOT_IDS")})
	if err != nil {
		client.Close(context.Background())
		return err
	}
	defer stopMusic()
	defer client.Close(context.Background())

	commands := slashCommands()
	if os.Getenv("SKIP_COMMAND_REGISTRATION") != "true" {
		slog.Info("bulk registering slash commands in one Discord request", "count", len(commands))
		registrationCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		if guild := os.Getenv("SONOSBOT_DEV_GUILD_ID"); guild != "" {
			id, parseErr := snowflake.Parse(guild)
			if parseErr != nil {
				return fmt.Errorf("invalid SONOSBOT_DEV_GUILD_ID: %w", parseErr)
			}
			_, err = client.Rest.SetGuildCommands(client.ApplicationID, id, commands, rest.WithCtx(registrationCtx))
		} else {
			_, err = client.Rest.SetGlobalCommands(client.ApplicationID, commands, rest.WithCtx(registrationCtx))
		}
		if err != nil {
			return fmt.Errorf("bulk register slash commands: %w", err)
		}
		cancel()
		slog.Info("slash command registration complete")
	} else {
		slog.Info("skipping slash command registration; existing Discord commands will be used")
	}

	slog.Info("connecting to Discord gateway")
	connectCtx, cancelConnect := context.WithTimeout(ctx, 30*time.Second)
	defer cancelConnect()
	if err = client.OpenGateway(connectCtx); err != nil {
		return fmt.Errorf("connect to Discord: %w", err)
	}
	backgroundDone := make(chan struct{})
	syncDone := make(chan struct{})
	indexDone := make(chan struct{})
	go func() { defer close(indexDone); app.mergedIndexer(ctx) }()
	go func() { defer close(syncDone); app.syncWorker(ctx) }()
	go func() { defer close(backgroundDone); app.refreshLoop(ctx, client) }()
	slog.Info("bot is running; use /login to link Sonosphere, then /fm; press Ctrl+C to stop")
	<-ctx.Done()
	<-backgroundDone
	<-syncDone
	<-indexDone
	return nil
}
