package application

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestSpotifyIntegrationNamedEnvironment(t *testing.T) {
	key := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))
	valid := map[string]string{
		"ENABLE_SPOTIFY_REMOTE": "true", "SPOTIFY_ENCRYPTION_KEY": key,
		"SPOTIFY_CLIENT_ID": "client", "SPOTIFY_REDIRECT_URI": "https://example.test/spotify/callback",
		"SPOTIFY_LISTEN_ADDRESS": "127.0.0.1:0",
	}
	allowed := map[string]bool{}
	for name := range valid {
		allowed[name] = true
	}
	lookup := func(name string) string {
		if !allowed[name] {
			t.Fatalf("unexpected environment lookup %s", name)
		}
		return valid[name]
	}
	config, err := loadSpotifyIntegrationConfig(lookup)
	if err != nil || !config.Enabled || len(config.Remote.EncryptionKey) != 32 || config.Remote.ListenAddress != "127.0.0.1:0" {
		t.Fatalf("valid environment rejected: %v", err)
	}
	for name, bad := range map[string]string{
		"ENABLE_SPOTIFY_REMOTE":  "yes",
		"SPOTIFY_ENCRYPTION_KEY": "private-invalid-key",
		"SPOTIFY_CLIENT_ID":      "",
		"SPOTIFY_REDIRECT_URI":   "http://example.test/callback",
		"SPOTIFY_LISTEN_ADDRESS": "bad-address",
	} {
		t.Run(name, func(t *testing.T) {
			original := valid[name]
			valid[name] = bad
			defer func() { valid[name] = original }()
			_, err := loadSpotifyIntegrationConfig(lookup)
			if err == nil || strings.Contains(err.Error(), "private-invalid-key") {
				t.Fatal("invalid config accepted or value leaked")
			}
		})
	}
	config, err = loadSpotifyIntegrationConfig(func(name string) string {
		if name != "ENABLE_SPOTIFY_REMOTE" {
			t.Fatal("disabled integration read credentials")
		}
		return "false"
	})
	if err != nil || config.Enabled {
		t.Fatal("disabled config failed")
	}
	if _, err := loadSpotifyIntegrationConfig(nil); err == nil {
		t.Fatal("nil lookup accepted")
	}
}

func TestSpotifyIntegrationDispatchOwnerAndPrivacy(t *testing.T) {
	app, remote, _ := spotifyTestApp(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/me" || r.Header.Get("Authorization") != "Bearer private-token" {
			t.Error("unexpected request")
		}
		fmt.Fprint(w, `{"id":"account"}`)
	})
	for _, ctx := range []context.Context{context.Background(), spotifyTestContext("other")} {
		reply, handled := app.dispatchSpotifyCommand(ctx, "owner", "spotifyremote", "remote token private-token")
		if !handled || !strings.Contains(reply.content, "explicit caller") {
			t.Fatal("dispatch bypassed identity/privacy guard")
		}
	}
	ctx := spotifyTestContext("owner")
	reply, handled := app.dispatchSpotifyCommand(ctx, "owner", "spotifyremote", "remote token private-token")
	if !handled || !strings.Contains(reply.content, "connected") || strings.Contains(reply.content, "private-token") {
		t.Fatal(reply.content)
	}
	var token spotifyToken
	if err := remote.load(ctx, "owner", spotifyCredentialName, &token); err != nil || token.Access != "private-token" {
		t.Fatal("dispatch lost argument or owner")
	}
	if err := remote.load(ctx, "other", spotifyCredentialName, &token); err == nil {
		t.Fatal("dispatch saved credentials to another owner")
	}
	if _, handled := app.dispatchSpotifyCommand(ctx, "owner", "fm", ""); handled {
		t.Fatal("unrelated command claimed")
	}
	if reply, handled := app.dispatchSpotifyCommand(ctx, "owner", "spotifyremote", "token private-token"); !handled || strings.Contains(reply.content, "private-token") {
		t.Fatal("unknown action leaked input or fell through")
	}
	for _, command := range spotifyRemoteCommands {
		if !spotifyRequiresPrivate(command.name) {
			t.Fatalf("alias %s is public", command.name)
		}
	}
}

func TestSpotifyIntegrationSingleSlotSchema(t *testing.T) {
	if len(spotifyIntegrationCommands) != 1 || spotifyIntegrationCommands[0].name != "spotifyremote" {
		t.Fatal("Spotify uses more than one slash slot")
	}
	fields := spotifySlashFields("spotifyremote")
	if len(fields) != 2 || fields[0].name != "action" || !fields[0].required || fields[1].name != "track" || fields[1].required {
		t.Fatal("invalid native action/argument schema")
	}
	if len(fields[0].choices) != 10 {
		t.Fatal("missing Spotify actions")
	}
	if fields[0].choices[0] != "status" || fields[0].choices[1] != "connect" || fields[0].choices[2] != "disconnect" {
		t.Fatal("connection operations must be native choices")
	}
	if spotifySlashFields("fm") != nil || !spotifyRequiresPrivate("spotifyremote") || spotifyRequiresPrivate("fm") {
		t.Fatal("schema/privacy helper claimed unrelated command")
	}
}

func TestSpotifyIntegrationLifecycleStopAndRestart(t *testing.T) {
	app, original, _ := spotifyTestApp(t, func(w http.ResponseWriter, r *http.Request) {})
	// Retire the fixture's registration so this test can own lifecycle startup.
	spotifyRemotes.CompareAndDelete(app.store, original)
	config := spotifyIntegrationConfig{Enabled: true, Remote: SpotifyRemoteConfig{
		EncryptionKey: []byte("0123456789abcdef0123456789abcdef"),
		ClientID:      "client", RedirectURI: "http://127.0.0.1/callback", ListenAddress: "127.0.0.1:0",
	}}
	for i := 0; i < 2; i++ {
		server, stop, err := app.startSpotifyIntegration(context.Background(), config)
		if err != nil {
			t.Fatal(err)
		}
		if server == nil || server.Addr == "" {
			t.Fatal("callback listener not started")
		}
		if _, _, err := app.startSpotifyIntegration(context.Background(), config); err == nil {
			t.Fatal("duplicate start accepted")
		}
		stop()
		stop()
		if _, ok := spotifyRemotes.Load(app.store); ok {
			t.Fatal("stop returned before unregistering")
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := app.startSpotifyIntegration(ctx, config); err == nil {
		t.Fatal("canceled startup accepted")
	}
	server, stop, err := app.startSpotifyIntegration(ctx, spotifyIntegrationConfig{})
	if err != nil || server != nil || stop == nil {
		t.Fatal("disabled lifecycle failed")
	}
	stop()
}
