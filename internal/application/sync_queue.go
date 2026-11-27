package application

import (
	"context"
	"fmt"
	"log/slog"
	"time"
)

func (a *application) queueHistory(ctx context.Context, username, argument string) commandReply {
	if argument != "" && argument != "full" && argument != "status" {
		return commandReply{content: "Use update, update full, or update status. Sync runs automatically in the background."}
	}
	if argument != "status" {
		_, err := a.store.db.ExecContext(ctx, `INSERT INTO history_jobs(username,requested_at,last_error) VALUES(?,?,'') ON CONFLICT(username) DO NOTHING`, username, time.Now().Unix())
		if err != nil {
			return storageFailure(err)
		}
	}
	var count, oldest int64
	if err := a.store.db.QueryRowContext(ctx, "SELECT COUNT(*),COALESCE(MIN(listened_at),0) FROM listens WHERE username=?", username).Scan(&count, &oldest); err != nil {
		return storageFailure(err)
	}
	state, _, err := a.store.historyState(ctx, username)
	if err != nil {
		return storageFailure(err)
	}
	var queued int
	if err = a.store.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM history_jobs WHERE username=?", username).Scan(&queued); err != nil {
		return storageFailure(err)
	}
	status := "History traversal complete."
	if queued > 0 {
		status = "Full history sync queued/running. It resumes automatically; no repeated update commands are needed."
	} else if !state.complete || state.catchup > 0 {
		status = "History sync is incomplete; use update to queue it."
	}
	text := fmt.Sprintf("%s\n**%d cached Sonosphere listens**", status, count)
	if oldest > 0 {
		text += fmt.Sprintf(" • earliest cached: <t:%d:f>", oldest)
	}
	var failure string
	_ = a.store.db.QueryRowContext(ctx, "SELECT last_error FROM history_jobs WHERE username=?", username).Scan(&failure)
	if failure != "" {
		text += "\nLast attempt failed; automatic retry is scheduled. Check bot logs for the error."
	}
	return commandReply{content: text}
}

func (a *application) syncWorker(ctx context.Context) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		names, err := a.pendingHistory(ctx)
		if err != nil && ctx.Err() == nil {
			slog.Warn("read history sync queue", "error", err)
		}
		if err == nil {
			for _, name := range names {
				if ctx.Err() != nil {
					return
				}
				if err := a.syncQueuedHistory(ctx, name); err != nil && ctx.Err() == nil {
					slog.Warn("process history sync queue", "username", name, "error", err)
				}
			}
		}
		timer.Reset(100 * time.Millisecond)
	}
}

// A fetched name is only a hint: removal may have deleted its job and account
// before this lock is acquired. Keep eligibility, writes and finalization under
// the same lock as removal, without restricting direct history integrations.
func (a *application) syncQueuedHistory(ctx context.Context, username string) error {
	unlock, err := lockHistory(ctx, historyLockKey{a.store.db, username})
	if err != nil {
		return err
	}
	defer unlock()
	var eligible bool
	err = a.store.db.QueryRowContext(ctx, `SELECT
		EXISTS(SELECT 1 FROM history_jobs WHERE username=? AND requested_at<=?)
		AND EXISTS(SELECT 1 FROM accounts WHERE lower(trim(username))=lower(trim(?)))`,
		username, time.Now().Unix(), username).Scan(&eligible)
	if err != nil || !eligible {
		return err
	}
	// Bounded slices let other accounts progress even during a large backfill.
	job, cancel := context.WithTimeout(ctx, 15*time.Second)
	_, complete, syncErr := a.syncHistoryLocked(job, username, 9)
	cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	if syncErr != nil {
		retryAt := time.Now().Add(time.Minute)
		_, err = a.store.db.ExecContext(ctx, "UPDATE history_jobs SET last_error=?,requested_at=? WHERE username=?",
			"sync failed", retryAt.Unix(), username)
		if err == nil {
			slog.Warn("queued history sync failed; automatic retry scheduled", "username", username,
				"retry_at", retryAt, "error", syncErr)
		} else {
			slog.Warn("queued history sync failed; retry scheduling failed", "username", username, "error", syncErr)
		}
	} else if complete {
		_, err = a.store.db.ExecContext(ctx, "DELETE FROM history_jobs WHERE username=?", username)
	} else {
		// Unix-second queue timestamps need a future tick to yield even when a
		// slice finishes within the same second as the original request.
		_, err = a.store.db.ExecContext(ctx, "UPDATE history_jobs SET last_error='',requested_at=? WHERE username=?",
			time.Now().Add(time.Second).Unix(), username)
	}
	return err
}

func (a *application) pendingHistory(ctx context.Context) ([]string, error) {
	rows, err := a.store.db.QueryContext(ctx, "SELECT username FROM history_jobs WHERE requested_at<=? ORDER BY requested_at,username LIMIT 10", time.Now().Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err = rows.Scan(&name); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	return names, rows.Err()
}
