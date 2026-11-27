package application

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"
)

func TestQueuedHistoryRemovalDuringFetch(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	a := testApp(t, func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		select {
		case <-release:
			serveHistory(w, r, historyFixture(2))
		case <-r.Context().Done():
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	removalExec(t, a.store, `INSERT INTO accounts VALUES('1',' Cat ');
		INSERT INTO history_jobs VALUES('cat',1,'')`)
	synced := make(chan error, 1)
	go func() { synced <- a.syncQueuedHistory(ctx, "cat") }()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	removed := make(chan error, 1)
	go func() {
		ok, err := a.store.remove(ctx, "1")
		if err == nil && !ok {
			err = fmt.Errorf("account was not removed")
		}
		removed <- err
	}()
	// Observe removal waiting on the worker's lock, including spelling variants.
	for {
		historyLocks.Lock()
		entry := historyLocks.entries[historyLockKey{a.store.db, "cat"}]
		waiting := entry != nil && entry.refs == 2
		historyLocks.Unlock()
		if waiting {
			break
		}
		select {
		case err := <-removed:
			t.Fatalf("removal did not wait for worker: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(time.Millisecond):
		}
	}
	close(release)
	if err := <-synced; err != nil {
		t.Fatal(err)
	}
	if err := <-removed; err != nil {
		t.Fatal(err)
	}
	// A second stale invocation must not recreate either data or queue state.
	if err := a.syncQueuedHistory(ctx, "cat"); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"listens", "sync_state", "history_catchup", "history_jobs"} {
		removalCount(t, a.store, "SELECT COUNT(*) FROM "+table, 0)
	}
}
