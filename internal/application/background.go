package application

import (
	"context"
	"github.com/disgoorg/disgo/bot"
	"log/slog"
	"time"
)

// Background refreshes traverse one user's history at a time, reusing the API limiter.
func (a *application) refreshLoop(ctx context.Context, client *bot.Client) {
	timer := time.NewTimer(time.Minute)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		rows, err := a.store.db.QueryContext(ctx, `SELECT DISTINCT a.username FROM accounts a LEFT JOIN sync_state s ON s.username=a.username WHERE NOT EXISTS(SELECT 1 FROM history_jobs j WHERE j.username=a.username) AND (s.username IS NULL OR s.complete=0 OR s.updated_at<? OR EXISTS(SELECT 1 FROM history_catchup c WHERE c.username=a.username)) ORDER BY COALESCE(s.updated_at,0) LIMIT 10`, time.Now().Add(-48*time.Hour).Unix())
		if err != nil {
			slog.Warn("select background refresh accounts", "error", err)
			timer.Reset(time.Minute)
			continue
		}
		var names []string
		for rows.Next() {
			var name string
			if err = rows.Scan(&name); err != nil {
				break
			}
			names = append(names, name)
		}
		if err == nil {
			err = rows.Err()
		}
		rows.Close()
		if err != nil {
			slog.Warn("read background refresh accounts", "error", err)
		}
		for _, name := range names {
			if ctx.Err() != nil {
				return
			}
			job, cancel := context.WithTimeout(ctx, 45*time.Second)
			_, _, err := a.syncHistory(job, name)
			cancel()
			if err != nil {
				slog.Warn("background listening refresh failed", "error", err)
			}
		}
		timer.Reset(time.Minute)
		job, cancel := context.WithTimeout(ctx, 12*time.Second)
		if err := a.rotateFeatured(job); err != nil {
			slog.Warn("featured rotation failed", "error", err)
		}
		if err := a.rotateServerFeatured(job); err != nil {
			slog.Warn("server featured rotation failed", "error", err)
		}
		_, _ = a.store.db.ExecContext(job, "DELETE FROM response_pages WHERE expires_at<?", time.Now().Unix())
		cancel()
		job, cancel = context.WithTimeout(ctx, 30*time.Second)
		a.deliverScheduled(job, client)
		cancel()
	}
}
