package application

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestArtistLiveWithoutCache(t *testing.T) {
	for _, body := range []string{
		`{"artist":{"name":"Yung Lean","stats":{"userplaycount":"1234","listeners":"500","playcount":"9999"}}}`,
		`{"artist":{"name":"Yung Lean","stats":{"userplaycount":1234,"listeners":500,"playcount":9999}}}`,
	} {
		app := testApp(t, func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			if q.Get("method") != "artist.getInfo" || q.Get("username") != "cat" || q.Get("artist") != "Yung Lean" {
				t.Errorf("wrong artist request %v", q)
			}
			fmt.Fprint(w, body)
		})
		reply := app.historyCommand(context.Background(), "cat", "artist", "Yung Lean")
		if len(reply.embeds) != 1 || !strings.Contains(reply.embeds[0].Description, "1234 plays") {
			t.Fatalf("live lookup failed: %+v", reply)
		}
		if strings.Contains(reply.embeds[0].Description, "Discovered") {
			t.Fatal("unverified discovery date")
		}
	}
}

func TestArtistLiveErrors(t *testing.T) {
	for _, body := range []string{`{"error":6,"message":"not found"}`, `{}`, `invalid`} {
		app := testApp(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, body) })
		if reply := app.historyCommand(context.Background(), "cat", "artist", "missing"); reply.content == "" || len(reply.embeds) > 0 {
			t.Fatalf("invalid artist accepted %+v", reply)
		}
	}
}

func TestQueuedHistoryCompletesWithoutRepeatedCommands(t *testing.T) {
	items := historyFixture(1200)
	app := testApp(t, func(w http.ResponseWriter, r *http.Request) { serveHistory(w, r, items) })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := app.store.link(ctx, "123", "cat"); err != nil {
		t.Fatal(err)
	}
	// Cancelling the request after enqueue must not cancel the durable job.
	request, stop := context.WithCancel(ctx)
	reply := app.historyCommand(request, "cat", "update", "")
	stop()
	if !strings.Contains(reply.content, "queued/running") {
		t.Fatalf("not queued %+v", reply)
	}
	done := make(chan struct{})
	go func() { defer close(done); app.syncWorker(ctx) }()
	defer func() { cancel(); <-done }()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		state, _, err := app.store.historyState(ctx, "cat")
		var jobs int
		if err == nil && state.complete && app.store.db.QueryRow("SELECT COUNT(*) FROM history_jobs").Scan(&jobs) == nil && jobs == 0 {
			assertHistoryCount(t, app, len(items))
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("background sync did not finish")
}
