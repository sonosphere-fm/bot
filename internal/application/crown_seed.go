package application

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const crownSeedPrefix = "crownseed:"

// Include both the crown snapshot and latest transition to reject stale markers.
type crownSeedMarker struct {
	Username  string `json:"username"`
	Plays     int    `json:"plays"`
	ClaimedAt int64  `json:"claimed_at"`
	HistoryID int64  `json:"history_id"`
}

type crownSeedWinner struct {
	artist, username string
	plays            int
}

func (a *application) seedCrowns(ctx context.Context, id, command, argument string) commandReply {
	caller, _ := ctx.Value(commandContextKey{}).(commandContext)
	if caller.guild == "" {
		return commandReply{content: "Crowns are only available in servers."}
	}
	if command == "crownhistory" {
		return a.seedCrownHistory(ctx, caller.guild, strings.TrimSpace(argument))
	}
	if command != "crownseeder" && command != "killallseededcrowns" {
		return commandReply{content: "Unknown crown seed command."}
	}
	if !caller.manager {
		return commandReply{content: "Server management permissions are required."}
	}
	if command == "killallseededcrowns" {
		return a.removeSeededCrowns(ctx, caller.guild)
	}
	owner := "guild:" + caller.guild
	if a.store.preference(ctx, owner, "crowns") == "off" {
		return commandReply{content: "Crowns are disabled in this server."}
	}
	threshold := 30
	if n, err := strconv.Atoi(a.store.preference(ctx, owner, "crownthreshold")); err == nil && n > 0 {
		threshold = n
	}
	eligible, err := a.eligibleUsers(ctx, caller.guild, true)
	if err != nil {
		return storageFailure(err)
	}
	if len(eligible) == 0 {
		return commandReply{content: "No eligible crown listeners observed."}
	}
	count, err := a.awardSeededCrowns(ctx, caller.guild, eligible, threshold)
	if err != nil {
		return storageFailure(err)
	}
	return commandReply{content: fmt.Sprintf("Seeded %d artist crowns from eligible cached listeners (minimum %d plays).", count, threshold)}
}

func seedCrownWinners(ctx context.Context, tx *sql.Tx, eligible []string, threshold int) ([]crownSeedWinner, error) {
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(eligible)), ",")
	args := make([]any, 0, len(eligible)+1)
	for _, username := range eligible {
		args = append(args, username)
	}
	args = append(args, threshold)
	rows, err := tx.QueryContext(ctx, `WITH counts AS (
		SELECT lower(artist) artist,username,COUNT(*) plays FROM effective_listens
		WHERE trim(artist)<>'' AND username IN (`+placeholders+`)
		GROUP BY lower(artist),username HAVING COUNT(*)>=?
	), ranked AS (
		SELECT artist,username,plays,ROW_NUMBER() OVER (
			PARTITION BY artist ORDER BY plays DESC,username COLLATE BINARY ASC) position FROM counts
	) SELECT artist,username,plays FROM ranked WHERE position=1 ORDER BY artist`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var winners []crownSeedWinner
	for rows.Next() {
		var winner crownSeedWinner
		if err = rows.Scan(&winner.artist, &winner.username, &winner.plays); err != nil {
			return nil, err
		}
		winners = append(winners, winner)
	}
	return winners, rows.Err()
}

func (a *application) awardSeededCrowns(ctx context.Context, guild string, eligible []string, threshold int) (int, error) {
	tx, err := a.store.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	winners, err := seedCrownWinners(ctx, tx, eligible, threshold)
	if err != nil {
		return 0, err
	}
	count := 0
	for _, winner := range winners {
		awarded, err := awardSeededCrown(ctx, tx, guild, winner)
		if err != nil {
			return 0, err
		}
		if awarded {
			count++
		}
	}
	return count, tx.Commit()
}

func awardSeededCrown(ctx context.Context, tx *sql.Tx, guild string, winner crownSeedWinner) (bool, error) {
	var previous string
	var previousPlays int
	err := tx.QueryRowContext(ctx, `SELECT username,plays FROM crowns WHERE guild_id=? AND artist=?`, guild, winner.artist).Scan(&previous, &previousPlays)
	if err != nil && err != sql.ErrNoRows {
		return false, err
	}
	if err == nil {
		var cachedPlays int
		if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM effective_listens WHERE username=? AND lower(artist)=?`, previous, winner.artist).Scan(&cachedPlays); err != nil {
			return false, err
		}
		if previous == winner.username || winner.plays <= previousPlays || winner.plays <= cachedPlays {
			return false, nil
		}
	}
	now := time.Now().Unix()
	result, err := tx.ExecContext(ctx, `INSERT INTO crown_history(guild_id,artist,username,previous_username,plays,claimed_at) VALUES(?,?,?,?,?,?)`, guild, winner.artist, winner.username, previous, winner.plays, now)
	if err != nil {
		return false, err
	}
	historyID, err := result.LastInsertId()
	if err != nil {
		return false, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO crowns(guild_id,artist,username,plays,claimed_at) VALUES(?,?,?,?,?)
		ON CONFLICT(guild_id,artist) DO UPDATE SET username=excluded.username,plays=excluded.plays,claimed_at=excluded.claimed_at`, guild, winner.artist, winner.username, winner.plays, now)
	if err != nil {
		return false, err
	}
	marker, err := json.Marshal(crownSeedMarker{winner.username, winner.plays, now, historyID})
	if err != nil {
		return false, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO preferences(owner,name,value) VALUES(?,?,?)
		ON CONFLICT(owner,name) DO UPDATE SET value=excluded.value`, "guild:"+guild, crownSeedPrefix+winner.artist, string(marker))
	return err == nil, err
}

func (a *application) removeSeededCrowns(ctx context.Context, guild string) commandReply {
	tx, err := a.store.db.BeginTx(ctx, nil)
	if err != nil {
		return storageFailure(err)
	}
	defer tx.Rollback()
	owner := "guild:" + guild
	rows, err := tx.QueryContext(ctx, `SELECT name,value FROM preferences WHERE owner=? AND substr(name,1,?)=?`, owner, len(crownSeedPrefix), crownSeedPrefix)
	if err != nil {
		return storageFailure(err)
	}
	type entry struct{ name, value string }
	var markers []entry
	for rows.Next() {
		var marker entry
		if err = rows.Scan(&marker.name, &marker.value); err != nil {
			break
		}
		markers = append(markers, marker)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return storageFailure(err)
	}
	var count int64
	for _, entry := range markers {
		var marker crownSeedMarker
		if json.Unmarshal([]byte(entry.value), &marker) == nil && marker.HistoryID > 0 {
			result, err := tx.ExecContext(ctx, `DELETE FROM crowns WHERE guild_id=? AND artist=? AND username=? AND plays=? AND claimed_at=?
				AND (SELECT MAX(rowid) FROM crown_history WHERE guild_id=? AND artist=?)=?`, guild, strings.TrimPrefix(entry.name, crownSeedPrefix), marker.Username, marker.Plays, marker.ClaimedAt, guild, strings.TrimPrefix(entry.name, crownSeedPrefix), marker.HistoryID)
			if err != nil {
				return storageFailure(err)
			}
			n, err := result.RowsAffected()
			if err != nil {
				return storageFailure(err)
			}
			count += n
		}
		if _, err = tx.ExecContext(ctx, `DELETE FROM preferences WHERE owner=? AND name=?`, owner, entry.name); err != nil {
			return storageFailure(err)
		}
	}
	if err = tx.Commit(); err != nil {
		return storageFailure(err)
	}
	return commandReply{content: fmt.Sprintf("Removed %d seeded crowns. Crown ownership history retained.", count)}
}

func (a *application) seedCrownHistory(ctx context.Context, guild, artist string) commandReply {
	if artist == "" {
		return commandReply{content: "Provide an artist name."}
	}
	rows, err := a.store.db.QueryContext(ctx, `SELECT username,previous_username,plays,claimed_at FROM crown_history
		WHERE guild_id=? AND artist=lower(?) ORDER BY claimed_at DESC,rowid DESC LIMIT 20`, guild, artist)
	if err != nil {
		return storageFailure(err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var username, previous string
		var plays int
		var claimed int64
		if err = rows.Scan(&username, &previous, &plays, &claimed); err != nil {
			return storageFailure(err)
		}
		if previous == "" {
			previous = "Unclaimed"
		}
		lines = append(lines, fmt.Sprintf("<t:%d:f> • %s → **%s** — %d plays", claimed, shortText(previous, 50), shortText(username, 50), plays))
	}
	if err = rows.Err(); err != nil {
		return storageFailure(err)
	}
	if len(lines) == 0 {
		return commandReply{content: "No crown ownership history for that artist in this server."}
	}
	return analyticsEmbed("Crown history • "+shortText(artist, 150), "Latest 20 ownership transitions (cached plays).\n"+strings.Join(lines, "\n"))
}
