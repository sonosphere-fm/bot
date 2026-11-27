package application

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

type listen struct {
	Timestamp int64 `json:"listened_at"`
	Metadata  struct {
		Artist string `json:"artist_name"`
		Album  string `json:"release_name"`
		Track  string `json:"track_name"`
		Info   struct {
			Duration int64 `json:"duration_ms"`
		} `json:"additional_info"`
	} `json:"track_metadata"`
}

func (l *sonosphere) listens(ctx context.Context, username string, before int64) ([]listen, error) {
	if err := l.wait(ctx); err != nil {
		return nil, err
	}
	u, err := url.Parse(l.endpoint)
	if err != nil {
		return nil, err
	}
	u.Path = "/1/user/" + url.PathEscape(username) + "/listens"
	params := url.Values{"count": {"1000"}}
	if before > 0 {
		params.Set("max_ts", strconv.FormatInt(before, 10))
	}
	u.RawQuery = params.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := l.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("Sonosphere history request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode == 429 {
		l.cooldown(resp.Header.Get("Retry-After"))
		return nil, &sonosphereError{Code: 29}
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("Sonosphere history HTTP %d", resp.StatusCode)
	}
	var result struct {
		Payload *struct {
			Listens *[]listen `json:"listens"`
		} `json:"payload"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&result); err != nil {
		return nil, err
	}
	if result.Payload == nil || result.Payload.Listens == nil {
		return nil, fmt.Errorf("Sonosphere history response is missing listens")
	}
	return *result.Payload.Listens, nil
}

func (s *accountStore) saveListens(ctx context.Context, username string, listens []listen) error {
	_, err := s.commitHistory(ctx, username, listens, nil)
	return err
}

// Page data and its resume cursor must survive (or roll back) together.
func (s *accountStore) commitHistory(ctx context.Context, username string, listens []listen, state *historyState) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	insert, err := tx.PrepareContext(ctx, `INSERT OR IGNORE INTO listens
		(username,listened_at,artist,album,track,duration_ms) VALUES(?,?,?,?,?,?)`)
	if err != nil {
		return 0, err
	}
	defer insert.Close()
	count := 0
	for _, item := range listens {
		result, err := insert.ExecContext(ctx,
			username, item.Timestamp, item.Metadata.Artist, item.Metadata.Album, item.Metadata.Track, item.Metadata.Info.Duration)
		if err != nil {
			return 0, err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return 0, err
		}
		count += int(n)
	}
	if state != nil {
		_, err = tx.ExecContext(ctx, `INSERT INTO sync_state(username,before_ts,complete,updated_at)
			VALUES(?,?,?,?) ON CONFLICT(username) DO UPDATE SET before_ts=excluded.before_ts,
			complete=excluded.complete,updated_at=excluded.updated_at`,
			username, state.before, state.complete, time.Now().Unix())
		if err != nil {
			return 0, err
		}
		if state.catchup == 0 {
			_, err = tx.ExecContext(ctx, "DELETE FROM history_catchup WHERE username=?", username)
		} else {
			_, err = tx.ExecContext(ctx, `INSERT INTO history_catchup(username,before_ts,target_ts)
				VALUES(?,?,?) ON CONFLICT(username) DO UPDATE SET
				before_ts=excluded.before_ts,target_ts=excluded.target_ts`, username, state.catchup, state.target)
		}
		if err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return count, nil
}

type historyState struct {
	before, catchup, target int64
	complete                bool
}

// Reference-counted locks also cover distinct application values sharing a database.
var historyLocks = struct {
	sync.Mutex
	entries map[historyLockKey]*historyLock
}{entries: make(map[historyLockKey]*historyLock)}

type historyLockKey struct {
	db       *sql.DB
	username string
}
type historyLock struct {
	token chan struct{}
	refs  int
}

func lockHistory(ctx context.Context, key historyLockKey) (func(), error) {
	historyLocks.Lock()
	entry := historyLocks.entries[key]
	// Removal deletes all case/whitespace variants of an account together.
	// Share its lock even when the queued name uses a different spelling.
	if entry == nil {
		for existing, candidate := range historyLocks.entries {
			if existing.db == key.db && strings.EqualFold(strings.TrimSpace(existing.username), strings.TrimSpace(key.username)) {
				key, entry = existing, candidate
				break
			}
		}
	}
	if entry == nil {
		entry = &historyLock{token: make(chan struct{}, 1)}
		historyLocks.entries[key] = entry
	}
	entry.refs++
	historyLocks.Unlock()
	release := func() {
		historyLocks.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(historyLocks.entries, key)
		}
		historyLocks.Unlock()
	}
	select {
	case entry.token <- struct{}{}:
		return func() { <-entry.token; release() }, nil
	case <-ctx.Done():
		release()
		return nil, ctx.Err()
	}
}

func (s *accountStore) historyState(ctx context.Context, username string) (historyState, bool, error) {
	var state historyState
	err := s.db.QueryRowContext(ctx, "SELECT before_ts,complete FROM sync_state WHERE username=?", username).
		Scan(&state.before, &state.complete)
	exists := err == nil
	if err != nil && err != sql.ErrNoRows {
		return state, false, err
	}
	err = s.db.QueryRowContext(ctx, "SELECT before_ts,target_ts FROM history_catchup WHERE username=?", username).
		Scan(&state.catchup, &state.target)
	if err == sql.ErrNoRows {
		err = nil
	}
	return state, exists, err
}

// max_ts is exclusive. Overlap the boundary second to retain distinct tied listens.
// A saturated second cannot be traversed safely by a timestamp-only API: fail closed.
func (a *application) historyPage(ctx context.Context, username string, cursor int64) ([]listen, int64, error) {
	before := cursor
	if cursor > 0 {
		before++
		if before <= cursor {
			return nil, 0, fmt.Errorf("history cursor overflow")
		}
	}
	items, err := a.music.listens(ctx, username, before)
	if err != nil {
		return nil, 0, err
	}
	var oldest int64
	for _, item := range items {
		if item.Timestamp <= 0 || (cursor > 0 && item.Timestamp > cursor) {
			return nil, 0, fmt.Errorf("invalid history timestamp or non-advancing pagination")
		}
		if oldest == 0 || item.Timestamp < oldest {
			oldest = item.Timestamp
		}
	}
	if len(items) >= 100 && cursor > 0 && oldest >= cursor {
		return nil, 0, fmt.Errorf("history pagination did not advance; timestamp boundary is saturated")
	}
	return items, oldest, nil
}

// syncHistoryFull is the integration helper for /update full. It resumes durable
// cursors until completion or context cancellation, without resetting cached data.
func (a *application) syncHistoryFull(ctx context.Context, username string) (int, bool, error) {
	return a.syncHistoryLimit(ctx, username, 0)
}

func (a *application) syncHistory(ctx context.Context, username string) (int, bool, error) {
	return a.syncHistoryLimit(ctx, username, 9)
}

// Large batches avoid repeatedly fetching the newest page between backfill slices.
// Durable page commits still allow cancellation and restart after every response.
func (a *application) syncHistoryFast(ctx context.Context, username string) (int, bool, error) {
	return a.syncHistoryLimit(ctx, username, 200)
}

func (a *application) syncHistoryLimit(ctx context.Context, username string, limit int) (int, bool, error) {
	unlock, err := lockHistory(ctx, historyLockKey{a.store.db, username})
	if err != nil {
		return 0, false, err
	}
	defer unlock()
	return a.syncHistoryLocked(ctx, username, limit)
}

// Callers hold the account's history lock through any queue bookkeeping as well.
func (a *application) syncHistoryLocked(ctx context.Context, username string, limit int) (int, bool, error) {
	state, exists, err := a.store.historyState(ctx, username)
	if err != nil {
		return 0, false, err
	}

	count, refreshed := 0, false
	for page := 0; limit == 0 || page < limit; page++ {
		if err := ctx.Err(); err != nil {
			return count, false, err
		}
		// Finish the saved gap before fetching a newer head. Otherwise saving the
		// head can move MAX(listened_at) past an unrecorded second gap.
		cursor := state.catchup
		head := cursor == 0 && !refreshed
		if !head && cursor == 0 {
			if state.complete {
				return count, true, nil
			}
			cursor = state.before
		}
		var newest int64
		if head {
			err = a.store.db.QueryRowContext(ctx,
				"SELECT COALESCE(MAX(listened_at),0) FROM listens WHERE username=?", username).Scan(&newest)
			if err != nil {
				return count, false, err
			}
		}
		items, oldest, err := a.historyPage(ctx, username, cursor)
		if err != nil {
			return count, false, err
		}
		short := len(items) < 100
		switch {
		case head:
			refreshed = true
			if !exists || state.before == 0 {
				state.before, state.complete = oldest, short
			}
			if newest > 0 && !short && oldest >= newest {
				state.catchup, state.target = oldest, newest
			}
		case state.catchup > 0:
			state.catchup = oldest
			if short || oldest < state.target {
				state.catchup, state.target = 0, 0
			}
		default:
			if oldest > 0 {
				state.before = oldest
			}
			state.complete = short
		}
		n, err := a.store.commitHistory(ctx, username, items, &state)
		if err != nil {
			return count, false, err
		}
		count += n
		exists = true
		if refreshed && state.catchup == 0 && state.complete {
			return count, true, nil
		}
	}
	return count, false, nil
}

type timeRange struct {
	from, to int64
	label    string
}

func parsePeriod(input string, now time.Time) (timeRange, error) {
	input = strings.ToLower(strings.TrimSpace(input))
	period := timeRange{to: now.Unix() + 1, label: input}
	days := map[string]int{"w": 7, "weekly": 7, "m": 30, "monthly": 30, "q": 90, "quarterly": 90, "h": 180, "half": 180, "y": 365, "yearly": 365, "2y": 730, "two-year": 730}
	if input == "" || input == "a" || input == "alltime" {
		period.label = "all time"
		return period, nil
	}
	if count, ok := days[input]; ok {
		period.from = now.AddDate(0, 0, -count).Unix()
		return period, nil
	}
	if year, err := strconv.Atoi(input); err == nil && year >= 1900 && year <= now.Year() {
		period.from = time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
		period.to = time.Date(year+1, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
		return period, nil
	}
	for _, layout := range []string{"Jan 2006", "January 2006", "2006-01"} {
		if date, err := time.Parse(layout, input); err == nil {
			period.from = date.Unix()
			period.to = date.AddDate(0, 1, 0).Unix()
			return period, nil
		}
	}
	return period, fmt.Errorf("unknown period; use weekly, monthly, quarterly, half, yearly, two-year, alltime, a year, or YYYY-MM")
}
