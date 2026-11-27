package application

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func settingsUITestApp(t *testing.T) *application {
	t.Helper()
	store, err := openStore(filepath.Join(t.TempDir(), "settings.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.db.Close() })
	return &application{store: store}
}

func settingsUIText(reply commandReply) string {
	text := reply.content
	for _, embed := range reply.embeds {
		text += embed.Title + "\n" + embed.Description
		for _, f := range embed.Fields {
			text += "\n" + f.Name + ": " + f.Value
		}
	}
	return text
}

func TestSettingsUIFMPersistenceAndMode(t *testing.T) {
	a := settingsUITestApp(t)
	ctx := context.Background()
	for _, argument := range []string{
		"layout embedtiny", "tracks 2", "message two  spaces and words",
		"footer My custom footer", "buttons profile,spotify,youtube", "cover still",
	} {
		reply := a.fmSettingsCommand(ctx, "caller", "fmsettings", argument)
		if len(reply.embeds) != 1 || reply.embeds[0].Title != "Personal FM settings" {
			t.Fatalf("%s: %+v", argument, reply)
		}
	}
	got, err := a.store.fmPreferences(ctx, "caller")
	if err != nil || got.Tracks != 2 || got.Message != "two  spaces and words" || got.Footer != "My custom footer" || got.Cover != "still" || len(got.Buttons) != 3 {
		t.Fatalf("saved=%+v err=%v", got, err)
	}
	a.fmSettingsCommand(ctx, "caller", "mode", "textfull")
	a.fmSettingsCommand(ctx, "caller", "fmsettings", "message clear")
	got, err = a.store.fmPreferences(ctx, "caller")
	if err != nil || got.Layout != "embedfull" || got.Message != "" || got.Tracks != 2 {
		t.Fatalf("mode/clear lost preferences: %+v %v", got, err)
	}
	other, err := a.store.fmPreferences(ctx, "other")
	if err != nil || !reflect.DeepEqual(other, defaultFMOptions()) {
		t.Fatalf("owner isolation: %+v %v", other, err)
	}
}

func TestSettingsUIFMRejectsInvalidWithoutMutation(t *testing.T) {
	a := settingsUITestApp(t)
	ctx := context.Background()
	for _, argument := range []string{
		"session stolen", "mode embedmini", "tracks", "tracks 3", "cover gif",
		"buttons profile,profile", "buttons profile,unknown", "layout invalid",
		"message " + strings.Repeat("界", 501), "footer " + strings.Repeat("x", 257),
	} {
		reply := a.fmSettingsCommand(ctx, "caller", "fmsettings", argument)
		if strings.Contains(settingsUIText(reply), "Personal FM settings") {
			t.Fatalf("accepted invalid argument %q", argument)
		}
		got, err := a.store.fmPreferences(ctx, "caller")
		if err != nil || !reflect.DeepEqual(got, defaultFMOptions()) {
			t.Fatalf("invalid argument changed state: %+v %v", got, err)
		}
	}
}

func TestSettingsUIPersonalAllowlistAndDefaults(t *testing.T) {
	a := settingsUITestApp(t)
	ctx := context.Background()
	for key, value := range map[string]string{
		"session": "DO-NOT-DISPLAY", "unknown": "ALSO-HIDDEN", "mode": "oneline",
		"timezone": "Europe/Paris", "global-private": "true", "shortcut:gm": "fm",
	} {
		if err := a.store.setPreference(ctx, "caller", key, value); err != nil {
			t.Fatal(err)
		}
	}
	text := settingsUIText(a.settingsOverview(ctx, "caller", ""))
	for _, expected := range []string{"embedtiny", "Europe/Paris", "private", "auto", "1 / 10"} {
		if !strings.Contains(text, expected) {
			t.Errorf("missing %q: %s", expected, text)
		}
	}
	for _, hidden := range []string{"DO-NOT-DISPLAY", "ALSO-HIDDEN"} {
		if strings.Contains(text, hidden) {
			t.Fatalf("disclosed non-allowlisted preference: %s", text)
		}
	}
	if !strings.Contains(settingsUIText(a.settingsOverview(ctx, "other", "personal")), "UTC") {
		t.Fatal("missing timezone default")
	}
}

func TestSettingsUIServerScopeAndPermissions(t *testing.T) {
	a := settingsUITestApp(t)
	ctx := context.Background()
	if !strings.Contains(settingsUIText(a.settingsOverview(ctx, "caller", "server")), "only available in a server") {
		t.Fatal("server scope allowed in DM")
	}
	ctx = context.WithValue(ctx, commandContextKey{}, commandContext{guild: "one"})
	if !strings.Contains(settingsUIText(a.settingsOverview(ctx, "caller", "server")), "permissions are required") {
		t.Fatal("server overview allowed without management permission")
	}
	for key, value := range map[string]string{"prefix": "!", "disabled:fm": "off", "disabled:help": "on", "blocked:123": "true", "shortcut:gm": "fm"} {
		if err := a.store.setPreference(ctx, "guild:one", key, value); err != nil {
			t.Fatal(err)
		}
	}
	ctx = context.WithValue(ctx, commandContextKey{}, commandContext{guild: "one", manager: true})
	text := settingsUIText(a.settingsOverview(ctx, "caller", "server"))
	for _, expected := range []string{"prefix: !", "1 disabled commands", "1 blocked members", "1 / 10", "crownthreshold: 30"} {
		if !strings.Contains(text, expected) {
			t.Errorf("missing %q: %s", expected, text)
		}
	}
	ctx = context.WithValue(ctx, commandContextKey{}, commandContext{guild: "two", manager: true})
	if strings.Contains(settingsUIText(a.settingsOverview(ctx, "caller", "server")), "prefix: !") {
		t.Fatal("cross-server preference leak")
	}
}

func TestSettingsUIBoundsAndStorageFailures(t *testing.T) {
	a := settingsUITestApp(t)
	ctx := context.Background()
	for _, key := range []string{"timezone", "accent", "reactions"} {
		if err := a.store.setPreference(ctx, "caller", key, strings.Repeat("😀*", 2000)+"\x00"); err != nil {
			t.Fatal(err)
		}
	}
	for _, reply := range []commandReply{a.settingsOverview(ctx, "caller", "personal"), a.fmSettingsCommand(ctx, "caller", "fmsettings", "")} {
		if len(reply.embeds) != 1 || !validResponseEmbed(reply.embeds[0]) || embedTextLength(reply.embeds[0]) > 6000 {
			t.Fatalf("invalid embed: %+v", reply)
		}
	}
	if err := a.store.setPreference(ctx, "caller", "fm-options", "broken JSON"); err != nil {
		t.Fatal(err)
	}
	if reply := a.fmSettingsCommand(ctx, "caller", "fmsettings", "tracks 2"); len(reply.embeds) != 0 {
		t.Fatal("corrupt settings treated as valid or replaced")
	}
	a.store.db.Close()
	if reply := a.settingsOverview(ctx, "caller", "personal"); len(reply.embeds) != 0 || reply.content == "" {
		t.Fatalf("database error ignored: %+v", reply)
	}
}

func TestSettingsUISlashSchemaAndPairValidation(t *testing.T) {
	fields := settingsUIFields("fmsettings")
	if len(fields) != 12 || fields[0].name != "layout" || fields[1].name != "tracks" || fields[0].required || fields[1].required {
		t.Fatalf("unexpected schema: %+v", fields)
	}
	if !reflect.DeepEqual(fields[0].choices, []string{"embedfull", "embedmini", "embedtiny", "textmini"}) {
		t.Fatalf("missing FM fields: %+v", fields[0].choices)
	}
	for _, pair := range [][2]string{{"", ""}, {"message", "hello world"}} {
		if reason := validateSettingsUIFields("fmsettings", pair[0], pair[1]); reason != "" {
			t.Fatal(reason)
		}
	}
	for _, pair := range [][2]string{{"", "tracks 2"}, {"message", " "}} {
		if validateSettingsUIFields("fmsettings", pair[0], pair[1]) == "" {
			t.Fatalf("unpaired slash fields accepted: %q", pair)
		}
	}
}
