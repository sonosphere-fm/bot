package application

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

func TestCrownClaims(t *testing.T) {
	app := testApp(t, func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected request") })
	ctx := context.WithValue(context.Background(), commandContextKey{}, commandContext{guild: "guild", id: "1", manager: true})
	for _, account := range []struct {
		id, name string
		count    int
	}{{"1", "cat", 31}, {"2", "other", 35}, {"3", "outsider", 100}} {
		if err := app.store.link(ctx, account.id, account.name); err != nil {
			t.Fatal(err)
		}
		if account.id != "3" {
			app.observeMember(ctx, "guild", account.id)
		}
		var items []listen
		for i := 0; i < account.count; i++ {
			item := listen{Timestamp: int64(1700000000 + i)}
			item.Metadata.Artist = "Artist"
			item.Metadata.Track = "Track"
			items = append(items, item)
		}
		if err := app.store.saveListens(ctx, account.name, items); err != nil {
			t.Fatal(err)
		}
	}
	if reply := app.execute(ctx, "1", "crown", "Artist"); len(reply.embeds) != 1 || !strings.Contains(reply.embeds[0].Description, "other") {
		t.Fatalf("wrong winner %+v", reply)
	}
	app.execute(ctx, "1", "crownblock", "2")
	if reply := app.execute(ctx, "1", "crown", "Artist"); len(reply.embeds) != 1 || !strings.Contains(reply.embeds[0].Description, "cat") {
		t.Fatalf("blocked winner retained %+v", reply)
	}
	var changes int
	if err := app.store.db.QueryRow("SELECT COUNT(*) FROM crown_history").Scan(&changes); err != nil || changes != 2 {
		t.Fatalf("history=%d err=%v", changes, err)
	}
	app.execute(ctx, "1", "togglecrowns", "off")
	if reply := app.execute(ctx, "1", "crown", "Artist"); !strings.Contains(reply.content, "disabled") {
		t.Fatal("disabled crowns allowed claim")
	}
}
