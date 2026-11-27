package application

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

func TestQueuedHistoryFetchedBeforeRemoval(t *testing.T) {
	var requests atomic.Int32
	a := testApp(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		serveHistory(w, r, historyFixture(2))
	})
	ctx := context.Background()
	removalExec(t, a.store, `INSERT INTO accounts VALUES('1','Cat');
		INSERT INTO history_jobs VALUES('cat',1,'')`)
	names, err := a.pendingHistory(ctx)
	if err != nil || len(names) != 1 {
		t.Fatalf("pending names=%v err=%v", names, err)
	}
	if removed, err := a.store.remove(ctx, "1"); err != nil || !removed {
		t.Fatalf("remove=%v err=%v", removed, err)
	}
	if err := a.syncQueuedHistory(ctx, names[0]); err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 0 {
		t.Fatal("stale worker fetched removed account history")
	}
	for _, table := range []string{"listens", "sync_state", "history_catchup", "history_jobs"} {
		removalCount(t, a.store, "SELECT COUNT(*) FROM "+table, 0)
	}
}

func TestQueuedHistoryRequiresJobAndAccount(t *testing.T) {
	for _, fixture := range []string{
		`INSERT INTO accounts VALUES('1','cat')`,
		`INSERT INTO history_jobs VALUES('cat',1,'')`,
		`INSERT INTO accounts VALUES('1','cat'); INSERT INTO history_jobs VALUES('cat',4102444800,'')`,
	} {
		t.Run(fixture, func(t *testing.T) {
			var requests atomic.Int32
			a := testApp(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				serveHistory(w, r, historyFixture(1))
			})
			removalExec(t, a.store, fixture)
			if err := a.syncQueuedHistory(context.Background(), "cat"); err != nil {
				t.Fatal(err)
			}
			if requests.Load() != 0 {
				t.Fatal("ineligible job performed a history request")
			}
			assertHistoryCount(t, a, 0)
		})
	}
}

func TestQueuedHistorySharedAccountAndCompletion(t *testing.T) {
	a := testApp(t, func(w http.ResponseWriter, r *http.Request) {
		serveHistory(w, r, historyFixture(2))
	})
	removalExec(t, a.store, `INSERT INTO accounts VALUES('1','Cat'),('2','cat');
		INSERT INTO history_jobs VALUES('cat',1,'')`)
	ctx := context.Background()
	if _, err := a.store.remove(ctx, "1"); err != nil {
		t.Fatal(err)
	}
	if err := a.syncQueuedHistory(ctx, "cat"); err != nil {
		t.Fatal(err)
	}
	assertHistoryCount(t, a, 2)
	removalCount(t, a.store, "SELECT COUNT(*) FROM history_jobs", 0)
}

func TestQueuedHistoryYieldsAndRetries(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "yield", true: "retry"}[fail], func(t *testing.T) {
			var requests atomic.Int32
			a := testApp(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if fail {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				serveHistory(w, r, historyFixture(1200))
			})
			removalExec(t, a.store, `INSERT INTO accounts VALUES('1','cat');
				INSERT INTO history_jobs VALUES('cat',1,'old failure'),('dog',1,'')`)
			started := time.Now().Unix()
			if err := a.syncQueuedHistory(context.Background(), "cat"); err != nil {
				t.Fatal(err)
			}
			var requested int64
			var failure string
			if err := a.store.db.QueryRow("SELECT requested_at,last_error FROM history_jobs WHERE username='cat'").Scan(&requested, &failure); err != nil {
				t.Fatal(err)
			}
			if requested <= started || (failure != "") != fail {
				t.Fatalf("requested=%d started=%d failure=%q", requested, started, failure)
			}
			if fail {
				if requested < started+60 || requests.Load() != 1 {
					t.Fatalf("retry=%d requests=%d", requested, requests.Load())
				}
			} else if requests.Load() != 9 {
				t.Fatalf("slice requests=%d want=9", requests.Load())
			}
			names, err := a.pendingHistory(context.Background())
			if err != nil || len(names) == 0 || names[0] != "dog" {
				t.Fatalf("next jobs=%v err=%v", names, err)
			}
		})
	}
}
