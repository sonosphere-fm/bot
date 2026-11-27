package application

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"testing"
)

func TestFastHistoryLargePagesAndCappedServers(t *testing.T) {
	for _, pageSize := range []int{100, 1000} {
		t.Run(strconv.Itoa(pageSize), func(t *testing.T) {
			items := historyFixture(2200)
			calls := 0
			app := testApp(t, func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.URL.Query().Get("count") != "1000" {
					t.Error("not requesting large history pages")
				}
				before, _ := strconv.ParseInt(r.URL.Query().Get("max_ts"), 10, 64)
				page := make([]listen, 0, pageSize)
				for i := len(items) - 1; i >= 0 && len(page) < pageSize; i-- {
					if before == 0 || items[i].Timestamp < before {
						page = append(page, items[i])
					}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"payload": map[string]any{"listens": page}})
			})
			count, complete, err := app.syncHistoryFast(context.Background(), "cat")
			if err != nil || !complete || count != len(items) {
				t.Fatalf("count=%d complete=%v err=%v", count, complete, err)
			}
			assertHistoryCount(t, app, len(items))
			if pageSize == 1000 && calls > 4 {
				t.Fatalf("large pages made %d calls", calls)
			}
		})
	}
}
