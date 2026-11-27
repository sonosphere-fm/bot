package application

import (
	"context"
	"strings"
	"testing"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/snowflake/v2"
)

func TestMembershipIntegrationIntentsAndListeners(t *testing.T) {
	input := []gateway.Intents{gateway.IntentGuildMessages, gateway.IntentMessageContent}
	intents := membershipIntents(input)
	var combined gateway.Intents
	for _, intent := range intents {
		combined |= intent
	}
	want := gateway.IntentGuildMessages | gateway.IntentMessageContent | gateway.IntentGuilds | gateway.IntentGuildMembers
	if combined != want || len(input) != 2 {
		t.Fatalf("intents=%v input=%v", intents, input)
	}
	a := membershipApp(t)
	if len(a.membershipClientOptions()) != 4 {
		t.Fatal("expected join, update, member leave and guild leave listeners")
	}
}

func TestMembershipIntegrationCommandContext(t *testing.T) {
	a := membershipApp(t)
	if _, handled := a.membershipCommand(context.Background(), "members"); handled {
		t.Fatal("unrelated command intercepted")
	}
	api := membershipAPI{get: func(_ snowflake.ID, _ int, _ snowflake.ID) ([]discord.Member, error) {
		return []discord.Member{membershipUser(7, 8)}, nil
	}}
	ctx := context.WithValue(membershipManager(), clientContextKey{}, &bot.Client{Rest: api})
	reply, handled := a.membershipCommand(ctx, "refreshmembers")
	if !handled || !strings.Contains(reply.content, "Refreshed 1") {
		t.Fatalf("handled=%t reply=%+v", handled, reply)
	}
	membershipCount(t, a, `SELECT COUNT(*) FROM guild_members WHERE guild_id='42' AND discord_id='7'`, 1)
	reply, _ = a.membershipCommand(context.Background(), "refreshmembers")
	if !strings.Contains(reply.content, "only available in a server") {
		t.Fatal(reply.content)
	}
}

func TestMembershipIntegrationActivitySeparation(t *testing.T) {
	a := membershipApp(t)
	ctx := context.WithValue(context.Background(), commandContextKey{}, commandContext{guild: "42", id: "7", roles: []string{"8"}})
	if err := a.observeGuildActivity(ctx, "42", "7"); err != nil {
		t.Fatal(err)
	}
	membershipCount(t, a, `SELECT COUNT(*) FROM guild_members WHERE active_at>0`, 1)
	if got := a.store.preference(ctx, "7", "bot-active"); got != "" {
		t.Fatalf("ordinary message marked bot activity: %q", got)
	}
	if got := a.store.preference(ctx, "member:42:7", "roles"); got != "8" {
		t.Fatal(got)
	}
	ctx = context.WithValue(ctx, commandContextKey{}, commandContext{guild: "42", id: "7", roles: []string{}})
	if err := a.observeGuildActivity(ctx, "42", "7"); err != nil {
		t.Fatal(err)
	}
	if got := a.store.preference(ctx, "member:42:7", "roles"); got != "" {
		t.Fatal("empty role list did not clear stale roles")
	}
	if err := a.observeBotActivity(ctx, "9"); err != nil {
		t.Fatal(err)
	}
	if got := a.store.preference(ctx, "9", "bot-active"); got == "" {
		t.Fatal("DM command activity was lost")
	}
	membershipCount(t, a, `SELECT COUNT(*) FROM guild_members WHERE discord_id='9'`, 0)
}

func TestMembershipIntegrationActivityRollback(t *testing.T) {
	a := membershipApp(t)
	membershipExec(t, a, `CREATE TRIGGER fail_roles BEFORE INSERT ON preferences BEGIN SELECT RAISE(ABORT,'roles failed'); END`)
	ctx := context.WithValue(context.Background(), commandContextKey{}, commandContext{guild: "42", id: "7", roles: []string{"8"}})
	if err := a.observeGuildActivity(ctx, "42", "7"); err == nil {
		t.Fatal("expected storage error")
	}
	membershipCount(t, a, `SELECT COUNT(*) FROM guild_members`, 0)
}
