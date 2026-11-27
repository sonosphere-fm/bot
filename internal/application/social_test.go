package application

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

func TestSocialAndGuildIsolation(t *testing.T) {
	app := testApp(t, func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected network request") })
	ctx := context.Background()
	for _, account := range []struct{ id, name string }{{"1", "cat"}, {"2", "other"}, {"3", "outsider"}} {
		if err := app.store.link(ctx, account.id, account.name); err != nil {
			t.Fatal(err)
		}
		item := listen{Timestamp: 1700000000}
		item.Metadata.Artist = "Artist"
		item.Metadata.Track = "Song"
		item.Metadata.Album = "Album"
		if err := app.store.saveListens(ctx, account.name, []listen{item}); err != nil {
			t.Fatal(err)
		}
	}
	app.observeMember(ctx, "guild", "1")
	app.observeMember(ctx, "guild", "2")
	_, err := app.store.db.Exec("INSERT INTO friends(owner,username) VALUES('1','other')")
	if err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"friends", "taste", "friendwhoknows", "globalwhoknows"} {
		arg := "Artist"
		if command == "taste" {
			arg = "other"
		}
		reply := app.socialCommand(ctx, "1", "cat", command, arg)
		if len(reply.embeds) != 1 {
			t.Fatalf("%s: %+v", command, reply)
		}
	}
	ctx = context.WithValue(ctx, commandContextKey{}, commandContext{guild: "guild", id: "1"})
	if reply := app.execute(ctx, "1", "block", "2"); !strings.Contains(reply.content, "need Manage") {
		t.Fatalf("permission bypass: %+v", reply)
	}
	for _, command := range []string{"whoknows", "whoknowsalbum", "whoknowstrack", "members", "serverartists", "serveralbums", "servertracks", "scrobbleleaderboard", "timeleaderboard"} {
		arg := ""
		if strings.HasPrefix(command, "whoknows") {
			arg = "Artist"
			if command == "whoknowsalbum" {
				arg = "Album"
			}
			if command == "whoknowstrack" {
				arg = "Song"
			}
		}
		reply := app.execute(ctx, "1", command, arg)
		if len(reply.embeds) != 1 || strings.Contains(reply.embeds[0].Description, "outsider") {
			t.Fatalf("guild isolation %s: %+v", command, reply)
		}
	}
	ctx = context.WithValue(ctx, commandContextKey{}, commandContext{guild: "guild", id: "1", manager: true})
	app.execute(ctx, "1", "block", "2")
	reply := app.execute(ctx, "1", "whoknows", "Artist")
	if strings.Contains(reply.embeds[0].Description, "other") {
		t.Fatal("blocked listener visible")
	}
	app.execute(ctx, "1", "toggleservercommand", "plays off")
	if reply := app.execute(ctx, "1", "plays", ""); !strings.Contains(reply.content, "disabled") {
		t.Fatal("disabled command executed")
	}
}

func TestLibraryCommands(t *testing.T) {
	app := testApp(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"recenttracks":{"track":[{"name":"Song","artist":{"#text":"Artist"},"album":{"#text":"Album"}}]}}`))
	})
	ctx := context.Background()
	var items []listen
	for i := 0; i < 3; i++ {
		item := listen{Timestamp: 1700000000 + int64(i)}
		item.Metadata.Artist = "Artist"
		item.Metadata.Album = "Album"
		item.Metadata.Track = "Song"
		items = append(items, item)
	}
	if err := app.store.saveListens(ctx, "cat", items); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"album", "track", "artisttracks", "artistalbums", "albumtracks", "trackdetails", "streakhistory", "year", "recap", "albumgaps", "trackgaps"} {
		arg := ""
		if command == "year" || command == "recap" {
			arg = "2023"
		}
		reply := app.historyCommand(ctx, "cat", command, arg)
		if len(reply.embeds) != 1 {
			t.Errorf("%s: %+v", command, reply)
		}
	}
}
