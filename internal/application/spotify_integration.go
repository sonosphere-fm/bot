package application

import (
	"context"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
)

// Parent wiring:
//   - Load with loadSpotifyIntegrationConfig(os.Getenv); never log the config.
//   - Start with app.startSpotifyIntegration(ctx, config), defer stop before
//     closing storage, and mount server.Handler at the redirect URI path when
//     SPOTIFY_LISTEN_ADDRESS is empty. The OAuth callback must be browser reachable.
//   - Register spotifyIntegrationCommands (one slot), delegate slashFields to
//     spotifySlashFields, and allow options on spotifyremote. Existing generic
//     joinSlashFields preserves action + argument, including token whitespace.
//   - Force ephemeral deferral using spotifyRequiresPrivate(name), set the real
//     caller's commandContext and privateResponseKey, and invoke dispatchSpotifyCommand
//     after disabled-command checks but before linked Sonosphere account lookup.
//     The dispatcher never manufactures private/caller context. Do not log arguments.
//   - Legacy names in spotifyRemoteCommands are optional text aliases, not extra
//     slash registrations. No selected-user/target option is supported.
type spotifyIntegrationConfig struct {
	Enabled bool
	Remote  SpotifyRemoteConfig
}

// getenv is injected so tests and callers can supply only these named settings;
// this helper never opens .env or inspects unrelated environment variables.
// OAuth is optional for manually supplied tokens, but client ID and redirect URI
// must be provided together. The key is standard padded base64 of exactly 32 bytes.
func loadSpotifyIntegrationConfig(getenv func(string) string) (spotifyIntegrationConfig, error) {
	var config spotifyIntegrationConfig
	if getenv == nil {
		return config, errors.New("Spotify environment lookup is required")
	}
	switch strings.TrimSpace(getenv("ENABLE_SPOTIFY_REMOTE")) {
	case "", "false":
		return config, nil
	case "true":
		config.Enabled = true
	default:
		return config, errors.New("ENABLE_SPOTIFY_REMOTE must be true or false")
	}

	key, err := base64.StdEncoding.Strict().DecodeString(strings.TrimSpace(getenv("SPOTIFY_ENCRYPTION_KEY")))
	if err != nil || len(key) != 32 {
		return config, errors.New("SPOTIFY_ENCRYPTION_KEY must be standard base64 encoding of 32 bytes")
	}
	config.Remote.EncryptionKey = key
	config.Remote.ClientID = strings.TrimSpace(getenv("SPOTIFY_CLIENT_ID"))
	config.Remote.RedirectURI = strings.TrimSpace(getenv("SPOTIFY_REDIRECT_URI"))
	config.Remote.ListenAddress = strings.TrimSpace(getenv("SPOTIFY_LISTEN_ADDRESS"))
	if (config.Remote.ClientID == "") != (config.Remote.RedirectURI == "") {
		return config, errors.New("SPOTIFY_CLIENT_ID and SPOTIFY_REDIRECT_URI must be set together")
	}
	if config.Remote.RedirectURI != "" {
		u, err := url.Parse(config.Remote.RedirectURI)
		if err != nil || !spotifySafeURL(config.Remote.RedirectURI) || u.Path == "" || u.RawQuery != "" {
			return config, errors.New("SPOTIFY_REDIRECT_URI requires HTTPS (or loopback HTTP), a path, and no query or fragment")
		}
	}
	if config.Remote.ListenAddress != "" {
		if _, _, err := net.SplitHostPort(config.Remote.ListenAddress); err != nil {
			return config, errors.New("SPOTIFY_LISTEN_ADDRESS must be a host:port address")
		}
		if config.Remote.RedirectURI == "" {
			return config, errors.New("SPOTIFY_LISTEN_ADDRESS requires SPOTIFY_REDIRECT_URI")
		}
	}
	return config, nil
}

// The returned stop is idempotent and waits for callback shutdown and removal of
// the store registration. In mounted mode the parent owns its HTTP server.
func (a *application) startSpotifyIntegration(ctx context.Context, config spotifyIntegrationConfig) (*http.Server, func(), error) {
	if !config.Enabled {
		return nil, func() {}, nil
	}
	config.Remote.Store = a.store
	child, cancel := context.WithCancel(ctx)
	remote, server, err := startSpotifyRemote(child, config.Remote)
	if err != nil {
		cancel()
		return nil, nil, err
	}
	stop := func() {
		cancel()
		<-remote.done
	}
	return server, stop, nil
}

var spotifyIntegrationCommands = []commandDefinition{
	{"spotifyremote", "Privately connect Spotify and control your playback or saved tracks."},
}

func spotifySlashFields(command string) []slashField {
	if command != "spotifyremote" {
		return nil
	}
	return []slashField{
		field("action", "Connection or playback action", true,
			"status", "connect", "disconnect", "play", "queue", "pause", "skip", "previous", "like", "unlike"),
		field("track", "Track URL or search text", false),
	}
}

func spotifyRequiresPrivate(command string) bool {
	return command == "spotifyremote" || isSpotifyRemoteCommand(command)
}

// The bool says whether this command belongs to Spotify, including invalid
// spotifyremote actions. Parent routing must not fall through on handled errors.
func (a *application) dispatchSpotifyCommand(ctx context.Context, owner, command, argument string) (commandReply, bool) {
	if !spotifyRequiresPrivate(command) {
		return commandReply{}, false
	}
	if command == "spotifyremote" {
		action, rest, _ := strings.Cut(strings.TrimSpace(argument), " ")
		if action == "connect" || action == "disconnect" || action == "status" {
			rest = action
			action = "remote"
			if rest == "status" {
				rest = ""
			}
		}
		command, argument = action, strings.TrimSpace(rest)
		if !isSpotifyRemoteCommand(command) {
			return commandReply{content: "Choose a Spotify action: remote, play, queue, pause, skip, previous, like, unlike."}, true
		}
	}
	return a.spotifyCommand(ctx, owner, command, argument), true
}
