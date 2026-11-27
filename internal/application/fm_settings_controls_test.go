package application

import (
	"context"
	"net/http"
	"testing"

	"github.com/disgoorg/disgo/discord"
)

func TestFMSettingsNativeSelections(t *testing.T) {
	app := testApp(t, func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") })
	ctx := context.Background()
	reply := app.fmSettingsOverview(ctx, "123")
	if len(reply.components) != 5 {
		t.Fatal("missing settings dropdowns")
	}
	for _, command := range []string{"fm", "fmsettings"} {
		for _, f := range slashFields(command) {
			if f.name == "value" || f.name == "buttons" {
				t.Fatalf("raw choice list exposed by %s", command)
			}
			if f.name != "message" && f.name != "custom-footer" && len(f.choices) == 0 {
				t.Fatalf("%s %s lacks choices", command, f.name)
			}
		}
	}
	reply = app.selectFMSetting(ctx, "123", "buttons", []string{"spotify", "profile"})
	if len(reply.embeds) == 0 {
		t.Fatal("no refreshed settings")
	}
	options, err := app.store.fmPreferences(ctx, "123")
	if err != nil || len(options.Buttons) != 2 {
		t.Fatalf("selection not saved: %+v %v", options, err)
	}
	app.selectFMSetting(ctx, "123", "buttons", nil)
	options, _ = app.store.fmPreferences(ctx, "123")
	if len(options.Buttons) != 0 {
		t.Fatal("empty multiselect did not disable buttons")
	}
	argument := joinSlashFields("fmsettings", map[string]string{"layout": "embedtiny", "button-youtube": "on", "message": "my custom text"})
	reply = app.fmSettingsCommand(ctx, "123", "fmsettings", argument)
	options, err = app.store.fmPreferences(ctx, "123")
	if err != nil || options.Layout != "embedtiny" || options.Message != "my custom text" || len(options.Buttons) != 1 {
		t.Fatalf("structured settings not saved: %+v %v", options, err)
	}
	if len(reply.components) != 5 {
		t.Fatal("saved settings lost controls")
	}
	var _ discord.LayoutComponent = reply.components[0]
}
