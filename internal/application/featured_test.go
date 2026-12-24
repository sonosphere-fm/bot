package application

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"testing"
	"time"
)

func TestRotateFeaturedPicksAnEligibleListener(t *testing.T) {
	app := testApp(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("album") != "Fresh" {
			t.Errorf("wrong album requested: %s", r.URL.RawQuery)
		}
		fmt.Fprint(w, `{"album":{"image":[{"size":"extralarge","#text":"https://img.test/cover.jpg"}]}}`)
	})
	ctx := context.Background()
	now := time.Now()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := app.store.db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	listener := func(name string, active time.Time, albums ...string) {
		t.Helper()
		exec("INSERT INTO accounts(discord_id,username) VALUES(?,?)", "id-"+name, name)
		exec("INSERT INTO preferences(owner,name,value) VALUES(?,'bot-active',?)", "id-"+name, strconv.FormatInt(active.Unix(), 10))
		for i, album := range albums {
			exec("INSERT INTO listens(username,listened_at,artist,album,track) VALUES(?,?,'Artist',?,'Track')", name, now.Unix()-int64(i), album)
		}
	}
	featured := now.Add(-2 * time.Hour).Unix()
	listener("eligible", now, "Fresh", "Repeated", "")
	listener("no-albums", now, "")
	listener("inactive", now.Add(-48*time.Hour), "Inactive")
	listener("recent", now, "Other")

	for range 20 {
		exec("DELETE FROM featured_history")
		exec("INSERT INTO featured_history(username,artist,album,cover,selected_at) VALUES('recent','Artist','Repeated','https://img.test/old.jpg',?)", featured)
		if err := app.rotateFeatured(ctx); err != nil {
			t.Fatal(err)
		}
		var username, album string
		if err := app.store.db.QueryRowContext(ctx, "SELECT username,album FROM featured_history ORDER BY selected_at DESC LIMIT 1").Scan(&username, &album); err != nil {
			t.Fatal(err)
		}
		if username != "eligible" || album != "Fresh" {
			t.Fatalf("featured %q with %q", username, album)
		}
	}
}

func TestRotateFeaturedWithoutCandidates(t *testing.T) {
	app := testApp(t, func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") })
	if err := app.rotateFeatured(context.Background()); err != nil {
		t.Fatal(err)
	}
}
