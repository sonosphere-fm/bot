package application

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
)

func customizationTestApp(t *testing.T) (*application, context.Context, commandContext) {
	t.Helper()
	app := testApp(t, nil)
	caller := commandContext{id: "10", guild: "20", channel: "30", roles: []string{"40"}}
	return app, context.WithValue(context.Background(), commandContextKey{}, caller), caller
}

func saveCustomizationPreference(t *testing.T, app *application, owner, key, value string) {
	t.Helper()
	if err := app.store.setPreference(context.Background(), owner, key, value); err != nil {
		t.Fatal(err)
	}
}

func TestCustomizationShortcutExpansion(t *testing.T) {
	app, ctx, caller := customizationTestApp(t)
	if reply := app.customization(ctx, caller.id, "shortcuts", "Mix=ta weekly"); reply.content != "Shortcut saved." {
		t.Fatal(reply.content)
	}
	saveCustomizationPreference(t, app, "guild:20", "shortcut:mix", "toptracks monthly")
	saveCustomizationPreference(t, app, "guild:20", "shortcut:server", "ping")
	for _, tc := range []struct {
		input, command, argument string
		ok                       bool
	}{
		{"<@99> MIX 12", "topartists", "weekly 12", true},
		{"<@!99> server", "ping", "", true},
		{"<@99> ta monthly", "topartists", "monthly", true},
		{"<@99> missing", "missing", "", false},
		{"<@98> mix", "", "", false},
	} {
		command, argument, ok := app.parseCustomizedMention(ctx, caller, tc.input, "99")
		if command != tc.command || argument != tc.argument || ok != tc.ok {
			t.Errorf("%s: got %q %q %v", tc.input, command, argument, ok)
		}
	}
	for _, argument := range []string{"fm=ping", "ta=ping", "nested=mix"} {
		if got := app.customization(ctx, caller.id, "shortcuts", argument); got.content == "Shortcut saved." {
			t.Errorf("accepted collision or chained shortcut: %s", argument)
		}
	}
	saveCustomizationPreference(t, app, caller.id, "shortcut:ping", "fm")
	if command, _, _ := app.expandShortcut(ctx, caller, "ping", ""); command != "ping" {
		t.Fatal("stored shortcut shadowed builtin")
	}
	app.customization(ctx, caller.id, "shortcuts", "delete MIX")
	if command, argument, _ := app.expandShortcut(ctx, caller, "mix", "5"); command != "toptracks" || argument != "monthly 5" {
		t.Fatalf("server fallback after deletion: %s %s", command, argument)
	}
}

func TestCustomizationDelegatedManagementAndRestrictions(t *testing.T) {
	app, ctx, caller := customizationTestApp(t)
	if got := app.customization(ctx, caller.id, "serverreactions", "👍"); !strings.Contains(got.content, "permissions") {
		t.Fatal("nonmanager wrote server settings")
	}
	saveCustomizationPreference(t, app, "guild:20", "botmanagementroles", "140")
	if enriched, _ := app.customizationContext(ctx).Value(commandContextKey{}).(commandContext); enriched.manager {
		t.Fatal("role matched by substring")
	}
	saveCustomizationPreference(t, app, "guild:20", "botmanagementroles", "40")
	if enriched, _ := app.customizationContext(ctx).Value(commandContextKey{}).(commandContext); !enriched.manager {
		t.Fatal("delegated role not promoted")
	}
	if caller.manager {
		t.Fatal("original caller mutated")
	}
	if got := app.customization(ctx, caller.id, "serverreactions", "👍"); !strings.Contains(got.content, "saved") {
		t.Fatal(got.content)
	}
	if got := app.customization(ctx, caller.id, "togglecommand", "TA OFF"); !strings.Contains(got.content, "saved") {
		t.Fatal(got.content)
	}
	if app.commandRestriction(ctx, "ta") == "" {
		t.Fatal("alias bypassed disabled canonical command")
	}
	app.customization(ctx, caller.id, "togglecommand", "all off")
	for _, command := range []string{"accent", "shortcuts", "ping", "importmodify"} {
		if app.commandRestriction(ctx, command) == "" {
			t.Errorf("%s bypassed all-off", command)
		}
	}
	if got := app.customization(ctx, caller.id, "accent", "#abcdef"); !strings.Contains(got.content, "disabled") {
		t.Fatal("customization dispatched before restriction")
	}
	if got := app.customization(ctx, caller.id, "togglecommand", "all on"); !strings.Contains(got.content, "saved") {
		t.Fatal("manager cannot recover channel:", got.content)
	}
	saveCustomizationPreference(t, app, "guild:20", "disabled:serverreactions", "off")
	if got := app.customization(ctx, caller.id, "serverreactions", "🔥"); !strings.Contains(got.content, "disabled in this server") {
		t.Fatal(got.content)
	}
	caller.guild = ""
	caller.manager = false
	dm := context.WithValue(context.Background(), commandContextKey{}, caller)
	if enriched, _ := app.customizationContext(dm).Value(commandContextKey{}).(commandContext); enriched.manager {
		t.Fatal("DM inherited guild roles")
	}
}

func TestCustomizationAccentAndReactionEligibility(t *testing.T) {
	app, ctx, caller := customizationTestApp(t)
	reply := commandReply{embeds: []discord.Embed{trackEmbed("listener", recentTrack{})}}
	for _, value := range []string{"#AbCDef", "000000"} {
		if got := app.customization(ctx, caller.id, "accent", value); got.content != "Accent color saved." {
			t.Fatal(got.content)
		}
		got := app.applyFMAccent(ctx, caller.id, "fm", reply)
		want := 0xabcdef
		if value == "000000" {
			want = 1
		}
		if got.embeds[0].Color != want || reply.embeds[0].Color != 0xD51007 {
			t.Fatal("accent not applied or input reply mutated")
		}
		if got := app.applyFMAccent(ctx, caller.id, "artist", reply); got.embeds[0].Color != 0xD51007 {
			t.Fatal("accent affected non-fm")
		}
	}
	app.customization(ctx, caller.id, "accent", "AUTO")
	if got := app.applyFMAccent(ctx, caller.id, "fm", reply); got.embeds[0].Color != reply.embeds[0].Color {
		t.Fatal("auto replaced artwork accent")
	}
	if !fmReactionReply("fm", false, reply) || fmReactionReply("fm", true, reply) || fmReactionReply("artist", false, reply) {
		t.Fatal("FM reaction eligibility incorrect")
	}
	for _, failure := range []commandReply{{content: "No listening history found for " + profileURL("listener")}, analyticsEmbed("No listening history", "empty"), {content: "disabled"}} {
		if fmReactionReply("fm", false, failure) {
			t.Fatal("reaction eligible for failure")
		}
	}
	if !fmReactionReply("fm", false, commandReply{content: "Track — Artist\n" + profileURL("listener")}) {
		t.Fatal("text fm not reaction eligible")
	}
}

func TestCustomizationReactionDelivery(t *testing.T) {
	app, ctx, caller := customizationTestApp(t)
	saveCustomizationPreference(t, app, "guild:20", "reactions", "👍 <:dance:123> <a:dance:123>")
	var got []string
	app.deliverFMReactions(ctx, caller, 50, func(channel, message snowflake.ID, emoji string) error {
		if channel != 30 || message != 50 {
			t.Fatal("wrong delivery destination")
		}
		got = append(got, emoji)
		return errors.New("permission denied")
	})
	if !reflect.DeepEqual(got, []string{"👍", "dance:123"}) {
		t.Fatalf("normalized/deduplicated delivery: %v", got)
	}
	app.customization(ctx, caller.id, "userreactions", "🔥")
	if got := app.fmReactions(ctx, caller); !reflect.DeepEqual(got, []string{"🔥"}) {
		t.Fatal(got)
	}
	app.customization(ctx, caller.id, "userreactions", "clear")
	if got := app.fmReactions(ctx, caller); !reflect.DeepEqual(got, []string{"👍", "dance:123"}) {
		t.Fatal(got)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	called := false
	add := func(snowflake.ID, snowflake.ID, string) error { called = true; return nil }
	app.deliverFMReactions(cancelled, caller, 50, add)
	caller.channel = "invalid"
	app.deliverFMReactions(ctx, caller, 50, add)
	if called {
		t.Fatal("delivered cancelled or invalid-channel reaction")
	}
}
