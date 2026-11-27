package application

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestHistorySyncAndAnalytics(t *testing.T) {
	app := testApp(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/1/user/cat/listens" {
			t.Errorf("wrong history path %s", r.URL.Path)
		}
		fmt.Fprint(w, `{"payload":{"listens":[{"listened_at":1700000200,"track_metadata":{"artist_name":"Artist","release_name":"Album","track_name":"Two","additional_info":{"duration_ms":200000}}},{"listened_at":1700000100,"track_metadata":{"artist_name":"Artist","release_name":"Album","track_name":"One","additional_info":{"duration_ms":180000}}}]}}`)
	})
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		_, complete, err := app.syncHistory(ctx, "cat")
		if err != nil || !complete {
			t.Fatalf("sync complete=%v err=%v", complete, err)
		}
	}
	var count int
	if err := app.store.db.QueryRow("SELECT COUNT(*) FROM listens").Scan(&count); err != nil || count != 2 {
		t.Fatalf("dedup count=%d err=%v", count, err)
	}
	for _, command := range []string{"recent", "search", "plays", "topartists", "topalbums", "toptracks", "profile", "streak", "discoveries", "gaps", "overview"} {
		reply := app.historyCommand(ctx, "cat", command, "")
		if len(reply.embeds) != 1 {
			t.Errorf("%s failed: %+v", command, reply)
		}
	}
	for _, command := range []string{"artistplays", "discoverydate", "lastlistened"} {
		reply := app.historyCommand(ctx, "cat", command, "Artist")
		if len(reply.embeds) != 1 || !strings.Contains(reply.embeds[0].Description, "2 cached plays") {
			t.Errorf("%s: %+v", command, reply)
		}
	}
	if reply := app.historyCommand(ctx, "cat", "milestone", "1"); len(reply.embeds) != 1 || !strings.Contains(reply.embeds[0].Description, "One") {
		t.Fatalf("wrong milestone %+v", reply)
	}
}

func TestPeriodBoundaries(t *testing.T) {
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	for _, input := range []string{"w", "monthly", "quarterly", "half", "yearly", "two-year", "a", "2023", "2024-02", "Mar 2020"} {
		period, err := parsePeriod(input, now)
		if err != nil || period.from >= period.to {
			t.Errorf("period %q: %+v %v", input, period, err)
		}
	}
	period, err := parsePeriod("2024-02", now)
	if err != nil || period.to-period.from != 29*86400 {
		t.Fatal("leap-month boundaries incorrect")
	}
	if _, err := parsePeriod("garbage", now); err == nil {
		t.Fatal("invalid period accepted")
	}
}

func historyFixture(n int) []listen {
	items := make([]listen, n)
	for i := range items {
		items[i].Timestamp = int64(i + 1)
		items[i].Metadata.Artist = "Artist"
		items[i].Metadata.Track = fmt.Sprintf("Track %d", i)
	}
	return items
}

// Models the exclusive max_ts contract, including a cap that can split a second.
func serveHistory(w http.ResponseWriter, r *http.Request, items []listen) {
	before, _ := strconv.ParseInt(r.URL.Query().Get("max_ts"), 10, 64)
	items = append([]listen(nil), items...)
	sort.SliceStable(items, func(i, j int) bool { return items[i].Timestamp > items[j].Timestamp })
	page := make([]listen, 0)
	for _, item := range items {
		if before == 0 || item.Timestamp < before {
			page = append(page, item)
		}
		if len(page) == 100 {
			break
		}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"payload": map[string]any{"listens": page}})
}

func assertHistoryCount(t *testing.T, app *application, want int) {
	t.Helper()
	var got int
	if err := app.store.db.QueryRow("SELECT COUNT(*) FROM listens WHERE username='cat'").Scan(&got); err != nil || got != want {
		t.Fatalf("cached count=%d want=%d err=%v", got, want, err)
	}
}

func TestHistoryPaginationResumeAndFull(t *testing.T) {
	items := historyFixture(1200)
	app := testApp(t, func(w http.ResponseWriter, r *http.Request) { serveHistory(w, r, items) })
	n, complete, err := app.syncHistory(context.Background(), "cat")
	if err != nil || complete || n != 892 {
		t.Fatalf("first batch: %d %v %v", n, complete, err)
	}
	state, exists, err := app.store.historyState(context.Background(), "cat")
	if err != nil || !exists || state.before != 309 {
		t.Fatalf("resume state: %+v %v", state, err)
	}
	n, complete, err = app.syncHistoryFull(context.Background(), "cat")
	if err != nil || !complete || n != 308 {
		t.Fatalf("full resume: %d %v %v", n, complete, err)
	}
	assertHistoryCount(t, app, 1200)
	n, complete, err = app.syncHistory(context.Background(), "cat")
	if err != nil || !complete || n != 0 {
		t.Fatalf("idempotent sync: %d %v %v", n, complete, err)
	}
}

func TestHistoryCatchupResumeWithNewHead(t *testing.T) {
	var mu sync.Mutex
	items := historyFixture(10)
	app := testApp(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		serveHistory(w, r, items)
	})
	ctx := context.Background()
	if _, complete, err := app.syncHistory(ctx, "cat"); err != nil || !complete {
		t.Fatal(complete, err)
	}
	mu.Lock()
	items = historyFixture(1500)
	mu.Unlock()
	if _, complete, err := app.syncHistory(ctx, "cat"); err != nil || complete {
		t.Fatal(complete, err)
	}
	state, _, err := app.store.historyState(ctx, "cat")
	if err != nil || state.catchup == 0 || state.target != 10 {
		t.Fatalf("catchup not durable: %+v %v", state, err)
	}
	mu.Lock()
	items = historyFixture(2800)
	mu.Unlock()
	if _, complete, err := app.syncHistoryFull(ctx, "cat"); err != nil || !complete {
		t.Fatal(complete, err)
	}
	assertHistoryCount(t, app, 2800)
	state, _, err = app.store.historyState(ctx, "cat")
	if err != nil || state.catchup != 0 {
		t.Fatal(state, err)
	}
}

func TestHistoryFailureResume(t *testing.T) {
	items := historyFixture(350)
	fail := true
	app := testApp(t, func(w http.ResponseWriter, r *http.Request) {
		if fail && r.URL.Query().Get("max_ts") != "" {
			w.WriteHeader(503)
			return
		}
		serveHistory(w, r, items)
	})
	ctx := context.Background()
	n, complete, err := app.syncHistory(ctx, "cat")
	if err == nil || complete || n != 100 {
		t.Fatalf("failed page: %d %v %v", n, complete, err)
	}
	assertHistoryCount(t, app, 100)
	state, _, err := app.store.historyState(ctx, "cat")
	if err != nil || state.before != 251 || state.complete {
		t.Fatal(state, err)
	}
	fail = false
	if _, complete, err = app.syncHistoryFull(ctx, "cat"); err != nil || !complete {
		t.Fatal(complete, err)
	}
	assertHistoryCount(t, app, 350)
}

func TestHistoryTimestampBoundaries(t *testing.T) {
	for _, saturated := range []bool{false, true} {
		t.Run(fmt.Sprint(saturated), func(t *testing.T) {
			items := historyFixture(160)
			for i := 50; i < 65; i++ {
				items[i].Timestamp = 61
			}
			if saturated {
				for i := range items {
					items[i].Timestamp = 61
				}
			}
			app := testApp(t, func(w http.ResponseWriter, r *http.Request) { serveHistory(w, r, items) })
			_, complete, err := app.syncHistoryFull(context.Background(), "cat")
			if saturated {
				if err == nil || complete {
					t.Fatalf("saturated boundary reported success: %v %v", complete, err)
				}
				return
			}
			if err != nil || !complete {
				t.Fatal(complete, err)
			}
			assertHistoryCount(t, app, 160)
		})
	}
}

func TestHistoryMalformedPageDoesNotComplete(t *testing.T) {
	for _, body := range []string{`{}`, `{"payload":{}}`, `{"payload":{"listens":null}}`, `{"payload":{"listens":[{"listened_at":0}]}}`} {
		t.Run(body, func(t *testing.T) {
			app := testApp(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, body) })
			if _, complete, err := app.syncHistory(context.Background(), "cat"); err == nil || complete {
				t.Fatal(complete, err)
			}
			_, exists, err := app.store.historyState(context.Background(), "cat")
			if err != nil || exists {
				t.Fatalf("invalid response persisted state: %v %v", exists, err)
			}
		})
	}
}

func TestHistoryPageCommitAtomic(t *testing.T) {
	app := testApp(t, func(w http.ResponseWriter, r *http.Request) { serveHistory(w, r, historyFixture(2)) })
	_, err := app.store.db.Exec(`CREATE TRIGGER reject_state BEFORE INSERT ON sync_state BEGIN SELECT RAISE(ABORT,'state failure'); END`)
	if err != nil {
		t.Fatal(err)
	}
	n, complete, err := app.syncHistory(context.Background(), "cat")
	if err == nil || n != 0 || complete {
		t.Fatal(n, complete, err)
	}
	assertHistoryCount(t, app, 0)
}

func TestHistoryConcurrentSyncAndCancellation(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	app := testApp(t, func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(entered); <-release })
		serveHistory(w, r, historyFixture(2))
	})
	type result struct {
		n        int
		complete bool
		err      error
	}
	done := make(chan result, 2)
	run := func() {
		n, complete, err := app.syncHistory(context.Background(), "cat")
		done <- result{n, complete, err}
	}
	go run()
	<-entered
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, _, err := app.syncHistory(ctx, "cat"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("lock wait: %v", err)
	}
	go run()
	close(release)
	total := 0
	for i := 0; i < 2; i++ {
		r := <-done
		if r.err != nil || !r.complete {
			t.Fatal(r)
		}
		total += r.n
	}
	if total != 2 {
		t.Fatalf("concurrent updates inserted %d", total)
	}
	assertHistoryCount(t, app, 2)
}

func TestHistoryEmptyExactPageAndUnsortedPages(t *testing.T) {
	for _, size := range []int{0, 100, 205} {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			items := historyFixture(size)
			app := testApp(t, func(w http.ResponseWriter, r *http.Request) {
				before, _ := strconv.ParseInt(r.URL.Query().Get("max_ts"), 10, 64)
				page := make([]listen, 0)
				for i := len(items) - 1; i >= 0 && len(page) < 100; i-- {
					if before == 0 || items[i].Timestamp < before {
						page = append(page, items[i])
					}
				}
				// The cursor must use the minimum timestamp, not the last row.
				sort.Slice(page, func(i, j int) bool { return page[i].Timestamp < page[j].Timestamp })
				_ = json.NewEncoder(w).Encode(map[string]any{"payload": map[string]any{"listens": page}})
			})
			n, complete, err := app.syncHistoryFull(context.Background(), "cat")
			if err != nil || !complete || n != size {
				t.Fatal(n, complete, err)
			}
			assertHistoryCount(t, app, size)
		})
	}
}

func TestHistoryNonAdvancingPagePreservesCursor(t *testing.T) {
	items := historyFixture(200)
	app := testApp(t, func(w http.ResponseWriter, r *http.Request) {
		// Broken server ignores max_ts; the rejected page must not move state.
		serveHistory(w, &http.Request{URL: &url.URL{}}, items)
	})
	n, complete, err := app.syncHistoryFull(context.Background(), "cat")
	if err == nil || complete || n != 100 {
		t.Fatal(n, complete, err)
	}
	state, _, err := app.store.historyState(context.Background(), "cat")
	if err != nil || state.before != 101 || state.complete {
		t.Fatal(state, err)
	}
}
