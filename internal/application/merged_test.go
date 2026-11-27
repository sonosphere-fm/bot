package application

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func mergedTestApp(t *testing.T) *application {
	t.Helper()
	a := testApp(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("method") {
		case "artist.getSimilar":
			fmt.Fprint(w, `{"similarartists":{"artist":[{"name":"Related Artist","match":"0.9"}]}}`)
		default:
			fmt.Fprint(w, `{}`)
		}
	})
	b, err := a.startMerged()
	if err != nil {
		t.Fatal(err)
	}
	b.API.BaseURL = a.music.endpoint
	b.API.HTTP = a.music.http
	t.Cleanup(func() { mergedBots.Delete(a) })
	return a
}

func TestMergedSchemaAndAccountSwitch(t *testing.T) {
	a := mergedTestApp(t)
	ctx := context.Background()
	if err := a.store.link(ctx, "123", "first"); err != nil {
		t.Fatal(err)
	}
	if err := a.syncMergedState(ctx); err != nil {
		t.Fatal(err)
	}
	b := a.mergedBot()
	oldAccount, err := b.Store.User(ctx, 123)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Store.SetArtistPlays(ctx, 123, "Old Artist", 42); err != nil {
		t.Fatal(err)
	}
	if err := a.store.link(ctx, "123", "second"); err != nil {
		t.Fatal(err)
	}
	if err := b.Store.ReplaceAccountIndex(ctx, oldAccount, nil, nil, nil); err == nil {
		t.Fatal("accepted index fetched before account switch")
	}
	if err := a.syncMergedState(ctx); err != nil {
		t.Fatal(err)
	}
	u, err := b.Store.User(ctx, 123)
	if err != nil || u.Username != "second" {
		t.Fatalf("account switch: %+v, %v", u, err)
	}
	artists, err := b.Store.UserArtists(ctx, 123, 10)
	if err != nil || len(artists) != 0 {
		t.Fatalf("old account index retained: %+v, %v", artists, err)
	}
	if _, err := a.store.db.Exec(`INSERT INTO friends VALUES('123','friend'); INSERT INTO crowns VALUES('1','Artist','second',40,1)`); err != nil {
		t.Fatal(err)
	}
	if err := a.syncMergedState(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := a.store.remove(ctx, "123"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Store.User(ctx, 123); err == nil {
		t.Fatal("removed account retained until next synchronization")
	}
	if err := b.Store.ReplaceAccountIndex(ctx, u, nil, nil, nil); err == nil {
		t.Fatal("accepted index fetched before account removal")
	}
	if err := a.syncMergedState(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Store.User(ctx, 123); err == nil {
		t.Fatal("removed account retained in imported read model")
	}
}

func TestMergedAliasesRespectRestrictions(t *testing.T) {
	a := mergedTestApp(t)
	ctx := context.WithValue(context.Background(), commandContextKey{}, commandContext{id: "123", guild: "456", channel: "789"})
	if err := a.store.setPreference(ctx, "guild:456", "disabled:whoknows", "off"); err != nil {
		t.Fatal(err)
	}
	reply := a.execute(ctx, "123", "live", "wk Artist")
	if !strings.Contains(reply.content, "disabled") {
		t.Fatalf("alias bypassed restriction: %+v", reply)
	}
	reply = a.execute(ctx, "123", "live", "ss")
	if len(reply.embeds) != 1 || !strings.Contains(strings.ToLower(reply.embeds[0].Description), "management permissions") {
		t.Fatalf("server settings bypassed manager requirement: %+v", reply)
	}
}

func TestMergedHelpResponseAndCommandCoverage(t *testing.T) {
	a := mergedTestApp(t)
	reply := a.execute(context.Background(), "123", "live", "help artist")
	if len(reply.embeds) == 0 {
		t.Fatalf("imported help response missing: %+v", reply)
	}
	if got := joinSlashFields("live", map[string]string{"command": "recap", "arguments": "monthly"}); got != "recap monthly" {
		t.Fatalf("live slash arguments: %q", got)
	}
	for _, cmd := range a.mergedBot().Commands() {
		if cmd.Run == nil {
			t.Fatalf("imported command %s has no handler", cmd.Name)
		}
	}
	t.Logf("%d original slash commands, %d imported command variants", len(slashCommands()), len(a.mergedBot().Commands()))
}
