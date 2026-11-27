package application

import (
	"context"
	"database/sql"
	"fmt"

	_ "modernc.org/sqlite"
)

type accountStore struct{ db *sql.DB }

func openStore(path string) (*accountStore, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`PRAGMA busy_timeout = 5000;
		CREATE TABLE IF NOT EXISTS accounts (
			discord_id TEXT PRIMARY KEY,
			username TEXT NOT NULL
		);
		CREATE TABLE IF NOT EXISTS listens (
			username TEXT NOT NULL, listened_at INTEGER NOT NULL,
			artist TEXT NOT NULL, album TEXT NOT NULL, track TEXT NOT NULL,
			duration_ms INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY(username, listened_at, artist, track)
		);
		CREATE INDEX IF NOT EXISTS listens_user_time ON listens(username, listened_at DESC);
		CREATE TABLE IF NOT EXISTS sync_state (
			username TEXT PRIMARY KEY, before_ts INTEGER NOT NULL DEFAULT 0,
			complete INTEGER NOT NULL DEFAULT 0, updated_at INTEGER NOT NULL DEFAULT 0
		);
		CREATE TABLE IF NOT EXISTS history_catchup(username TEXT PRIMARY KEY,before_ts INTEGER NOT NULL,target_ts INTEGER NOT NULL);
		CREATE TABLE IF NOT EXISTS history_jobs(username TEXT PRIMARY KEY,requested_at INTEGER NOT NULL,last_error TEXT NOT NULL DEFAULT '');
		CREATE TABLE IF NOT EXISTS friends(owner TEXT NOT NULL, username TEXT NOT NULL,
			PRIMARY KEY(owner,username));
		CREATE TABLE IF NOT EXISTS preferences(owner TEXT NOT NULL, name TEXT NOT NULL, value TEXT NOT NULL,
			PRIMARY KEY(owner,name));
		CREATE TABLE IF NOT EXISTS guild_members(guild_id TEXT NOT NULL, discord_id TEXT NOT NULL,
			active_at INTEGER NOT NULL, PRIMARY KEY(guild_id,discord_id));
		CREATE TABLE IF NOT EXISTS imported_listens(owner TEXT NOT NULL,listened_at INTEGER NOT NULL,
			artist TEXT NOT NULL,album TEXT NOT NULL,track TEXT NOT NULL,duration_ms INTEGER NOT NULL,
			PRIMARY KEY(owner,listened_at,artist,track));
		CREATE TABLE IF NOT EXISTS crowns(guild_id TEXT NOT NULL,artist TEXT NOT NULL,username TEXT NOT NULL,
			plays INTEGER NOT NULL,claimed_at INTEGER NOT NULL,PRIMARY KEY(guild_id,artist));
		CREATE TABLE IF NOT EXISTS crown_history(guild_id TEXT NOT NULL,artist TEXT NOT NULL,
			username TEXT NOT NULL,previous_username TEXT NOT NULL,plays INTEGER NOT NULL,claimed_at INTEGER NOT NULL);
		CREATE TABLE IF NOT EXISTS games(channel_id TEXT PRIMARY KEY,answer TEXT NOT NULL,kind TEXT NOT NULL,
			artist TEXT NOT NULL,cover TEXT NOT NULL,hints INTEGER NOT NULL DEFAULT 0,started_at INTEGER NOT NULL);
		CREATE TABLE IF NOT EXISTS game_scores(discord_id TEXT NOT NULL,kind TEXT NOT NULL,wins INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY(discord_id,kind));
		CREATE TABLE IF NOT EXISTS response_pages(token TEXT PRIMARY KEY,owner TEXT NOT NULL,
			embed TEXT NOT NULL,pages TEXT NOT NULL,expires_at INTEGER NOT NULL);
		CREATE TABLE IF NOT EXISTS featured_history(username TEXT NOT NULL,artist TEXT NOT NULL,
			album TEXT NOT NULL,cover TEXT NOT NULL,selected_at INTEGER NOT NULL);
		CREATE TABLE IF NOT EXISTS featured_webhooks(channel_id TEXT PRIMARY KEY,webhook_id TEXT NOT NULL,token TEXT NOT NULL,last_featured INTEGER NOT NULL);
		CREATE TABLE IF NOT EXISTS autoposters(guild_id TEXT NOT NULL,channel_id TEXT NOT NULL,frequency TEXT NOT NULL,kind TEXT NOT NULL,next_at INTEGER NOT NULL,PRIMARY KEY(guild_id,channel_id));
		CREATE VIEW IF NOT EXISTS effective_listens AS
		SELECT username,listened_at,artist,album,track,duration_ms FROM listens
		UNION ALL
		SELECT a.username,i.listened_at,i.artist,i.album,i.track,i.duration_ms
		FROM imported_listens i JOIN accounts a ON a.discord_id=i.owner
		WHERE NOT EXISTS(SELECT 1 FROM listens l WHERE l.username=a.username
			AND lower(l.artist)=lower(i.artist) AND lower(l.track)=lower(i.track)
			AND ABS(l.listened_at-i.listened_at)<=30)
		AND NOT EXISTS(SELECT 1 FROM imported_listens other JOIN accounts b ON b.discord_id=other.owner
			WHERE b.username=a.username AND other.owner<i.owner AND other.listened_at=i.listened_at
			AND other.artist=i.artist AND other.track=i.track);`)
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("initialize account database: %w", err)
	}
	return &accountStore{db: db}, nil
}

func (s *accountStore) username(ctx context.Context, id string) (string, error) {
	var username string
	err := s.db.QueryRowContext(ctx, "SELECT username FROM accounts WHERE discord_id = ?", id).Scan(&username)
	return username, err
}

func (s *accountStore) link(ctx context.Context, id, username string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO accounts(discord_id, username) VALUES (?, ?)
		ON CONFLICT(discord_id) DO UPDATE SET username = excluded.username`, id, username)
	return err
}

func (s *accountStore) remove(ctx context.Context, id string) (bool, error) {
	var tx *sql.Tx
	var username string
	for {
		candidate, err := s.username(ctx, id)
		if err != nil && err != sql.ErrNoRows {
			return false, err
		}
		// Sync takes this lock before using the single database connection.
		// Never wait for it while holding a transaction (or that connection).
		unlock, err := lockHistory(ctx, historyLockKey{s.db, candidate})
		if err != nil {
			return false, err
		}
		tx, err = s.db.BeginTx(ctx, nil)
		if err != nil {
			unlock()
			return false, err
		}
		username = ""
		err = tx.QueryRowContext(ctx, "SELECT username FROM accounts WHERE discord_id=?", id).Scan(&username)
		if err != nil && err != sql.ErrNoRows {
			tx.Rollback()
			unlock()
			return false, err
		}
		if username == candidate {
			defer unlock()
			break
		}
		// A concurrent relink changed which history lock we need.
		tx.Rollback()
		unlock()
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, "DELETE FROM accounts WHERE discord_id = ?", id)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	for _, statement := range []string{
		"DELETE FROM friends WHERE owner=?",
		"DELETE FROM preferences WHERE owner=?",
		"DELETE FROM imported_listens WHERE owner=?",
		"DELETE FROM response_pages WHERE owner=?",
		"DELETE FROM guild_members WHERE discord_id=?",
		"DELETE FROM game_scores WHERE discord_id=?",
	} {
		if _, err = tx.ExecContext(ctx, statement, id); err != nil {
			return false, err
		}
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM preferences WHERE substr(owner,1,7)='member:'
		AND substr(owner,-length(?)-1)=':' || ?`, id, id); err != nil {
		return false, err
	}

	if username != "" {
		var shared bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM accounts
			WHERE lower(trim(username))=lower(trim(?)))`, username).Scan(&shared)
		if err != nil {
			return false, err
		}
		if !shared {
			// Account-scoped claims and guild JSON also retain username references.
			for _, cleanup := range []struct {
				query string
				args  []any
			}{
				{`DELETE FROM preferences WHERE owner='music-account:' || lower(trim(?))`, []any{username}},
				{`DELETE FROM preferences WHERE substr(owner,1,6)='guild:'
					AND substr(name,1,10)='crownseed:' AND CASE WHEN json_valid(value)
					THEN lower(trim(json_extract(value,'$.username')))=lower(trim(?)) ELSE 0 END`, []any{username}},
				{`UPDATE preferences SET value=json_set(value,
					'$.history', (SELECT json_group_array(json(value)) FROM json_each(preferences.value,'$.history')
						WHERE lower(trim(json_extract(value,'$.username'))) IS NOT lower(trim(?))),
					'$.pending', (SELECT json_group_array(json(value)) FROM json_each(preferences.value,'$.pending')
						WHERE lower(trim(json_extract(value,'$.selection.username'))) IS NOT lower(trim(?))))
					WHERE substr(owner,1,6)='guild:' AND name='serverfeatured' AND json_valid(value)`, []any{username, username}},
			} {
				if _, err = tx.ExecContext(ctx, cleanup.query, cleanup.args...); err != nil {
					return false, err
				}
			}
			for _, table := range []string{"listens", "sync_state", "history_catchup", "history_jobs",
				"friends", "crowns", "crown_history", "featured_history"} {
				if _, err = tx.ExecContext(ctx,
					"DELETE FROM "+table+" WHERE lower(trim(username))=lower(trim(?))", username); err != nil {
					return false, err
				}
			}
			// Keep other winners' records without retaining the removed predecessor.
			if _, err = tx.ExecContext(ctx,
				"UPDATE crown_history SET previous_username='' WHERE lower(trim(previous_username))=lower(trim(?))", username); err != nil {
				return false, err
			}
			// Judge usage is created lazily, so removal must also work without it.
			var judgeUsage bool
			if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_master
				WHERE type='table' AND name='judge_usage')`).Scan(&judgeUsage); err != nil {
				return false, err
			}
			if judgeUsage {
				if _, err = tx.ExecContext(ctx,
					"DELETE FROM judge_usage WHERE username=lower(trim(?))", username); err != nil {
					return false, err
				}
			}
		}
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	return count > 0, nil
}
