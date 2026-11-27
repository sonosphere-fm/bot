package application

import (
	"context"
	"strings"
	"testing"

	"github.com/disgoorg/disgo"
	"github.com/disgoorg/disgo/gateway"
)

func TestMusicIntegrationConfigurationAndLifecycle(t *testing.T) {
	a, _, _, _, _ := musicTestSetup(t)
	a.music = newSonosphere("test-key")
	a.music.secret = "test-secret"
	for _, config := range []musicIntegrationConfig{
		{Enabled: true, BotIDs: "2"},
		{Enabled: true, MessageContent: true},
		{Enabled: true, MessageContent: true, BotIDs: " , "},
		{Enabled: true, MessageContent: true, BotIDs: "2,invalid"},
		{Enabled: true, MessageContent: true, BotIDs: "0"},
	} {
		if stop, err := a.startMusicIntegration(context.Background(), config); err == nil {
			stop()
			t.Fatalf("unsafe config accepted: %+v", config)
		}
		if _, ok := musicScrobblers.Load(a); ok {
			t.Fatal("invalid config left worker running")
		}
	}
	stop, err := a.startMusicIntegration(context.Background(), musicIntegrationConfig{})
	if err != nil {
		t.Fatal(err)
	}
	stop()
	if !strings.Contains(a.musicReadiness(), "not started") {
		t.Fatal(a.musicReadiness())
	}
	config := musicIntegrationConfig{Enabled: true, MessageContent: true, BotIDs: "2, 3"}
	stop, err = a.startMusicIntegration(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	if !strings.Contains(a.musicReadiness(), "worker ready") {
		t.Fatal(a.musicReadiness())
	}
	stop()
	stop()
	if !strings.Contains(a.musicReadiness(), "not started") {
		t.Fatal(a.musicReadiness())
	}
	a.music.secret = ""
	if _, err = a.startMusicIntegration(context.Background(), config); err == nil {
		t.Fatal("unsigned integration accepted")
	}
	if !strings.Contains(a.musicReadiness(), "SHARED_SECRET") {
		t.Fatal(a.musicReadiness())
	}
}

func TestMusicClientOptionsPreserveIntentsAndCacheVoice(t *testing.T) {
	a, _, _, _, _ := musicTestSetup(t)
	intents := []gateway.Intents{gateway.IntentDirectMessages}
	var combined gateway.Intents
	for _, intent := range musicIntents(intents) {
		combined |= intent
	}
	for _, required := range []gateway.Intents{gateway.IntentDirectMessages, gateway.IntentGuildMessages, gateway.IntentGuildVoiceStates, gateway.IntentMessageContent} {
		if combined&required == 0 {
			t.Fatalf("missing intent %v", required)
		}
	}
	client, err := disgo.New("MTIz.test.test", a.musicClientOptions()...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close(context.Background()) })
	_, _, _, voices, _ := musicTestSetup(t)
	state, _ := voices.VoiceState(10, 1)
	client.Caches.AddVoiceState(state)
	if _, ok := client.Caches.VoiceState(10, 1); !ok {
		t.Fatal("music options did not enable voice state cache")
	}
	fields := musicSlashFields("music-scrobbling")
	if len(fields) != 1 || fields[0].name != "action" || fields[0].required || strings.Join(fields[0].choices, ",") != "enable,disable,status" {
		t.Fatalf("unexpected native fields: %+v", fields)
	}
	if musicSlashFields("other") != nil {
		t.Fatal("music fields override unrelated command")
	}
}
