package application

import (
	"context"
	"fmt"
	"strings"
)

// effective_listens is username-scoped, not owner-scoped. Imports are therefore
// eligible only when exactly one owner links that username (binary equality,
// matching the existing accounts/listens schema). With multiple owners, all raw
// Sonosphere listens remain visible but ALL private imports are suppressed,
// regardless of owner ordering, preferences, or whether their tracks overlap.
// Choosing a canonical owner would expose that owner's imports to the others.
// Unlinking an owner makes the remaining owner's imports eligible again.
const importModesView = `CREATE VIEW effective_listens AS
	WITH sole_accounts AS (
		SELECT username, MIN(discord_id) AS owner FROM accounts
		GROUP BY username HAVING COUNT(*)=1
	), configured AS (
		SELECT a.username,a.owner,
			CASE lower(trim(p.value))
				WHEN 'lastfm-only' THEN 'sonosphere-only'
				WHEN 'sonosphere-only' THEN 'sonosphere-only'
				WHEN 'full' THEN 'full'
				WHEN 'until-scrobbling' THEN 'until-scrobbling'
				ELSE 'smart' END AS mode
		FROM sole_accounts a LEFT JOIN preferences p
			ON p.owner=a.owner AND p.name='import-mode'
	)
	SELECT username,listened_at,artist,album,track,duration_ms FROM listens
	UNION ALL
	SELECT a.username,i.listened_at,i.artist,i.album,i.track,i.duration_ms
	FROM imported_listens i JOIN configured a ON a.owner=i.owner
	WHERE a.mode='full'
	OR (a.mode='until-scrobbling' AND NOT EXISTS (
		SELECT 1 FROM listens l WHERE l.username=a.username
		AND l.listened_at<=i.listened_at))
	OR (a.mode='smart' AND NOT EXISTS (
		SELECT 1 FROM listens l WHERE l.username=a.username
		AND lower(l.artist)=lower(i.artist) AND lower(l.track)=lower(i.track)
		AND l.listened_at BETWEEN i.listened_at-30 AND i.listened_at+30))`

// ensureImportModes must run after openStore and before clients/background work
// start. Transactional DDL preserves the old view if replacement fails. Repeated
// calls are safe; no tables, preferences, or listen records are changed.
func (s *accountStore) ensureImportModes(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin import modes migration: %w", err)
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "DROP VIEW IF EXISTS effective_listens"); err != nil {
		return fmt.Errorf("drop effective listens view: %w", err)
	}
	if _, err = tx.ExecContext(ctx, importModesView); err != nil {
		return fmt.Errorf("create effective listens view: %w", err)
	}
	return tx.Commit()
}

func canonicalImportMode(value string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "lastfm-only", "sonosphere-only":
		return "sonosphere-only", true
	case "full":
		return "full", true
	case "until-scrobbling":
		return "until-scrobbling", true
	case "smart":
		return "smart", true
	default:
		return "smart", false
	}
}

const importModeHelp = "Modes: sonosphere-only (lastfm-only alias), full, until-scrobbling, smart (default). Omit the mode to report your setting."

func (a *application) importMode(ctx context.Context, id, argument string) commandReply {
	if strings.TrimSpace(id) == "" {
		return commandReply{content: importModeHelp}
	}
	mode, valid := canonicalImportMode(argument)
	if strings.TrimSpace(argument) != "" {
		if !valid {
			return commandReply{content: importModeHelp}
		}
		_, err := a.store.db.ExecContext(ctx, `INSERT INTO preferences(owner,name,value)
			VALUES(?,'import-mode',?) ON CONFLICT(owner,name) DO UPDATE SET value=excluded.value`, id, mode)
		if err != nil {
			return storageFailure(err)
		}
	} else {
		var value string
		err := a.store.db.QueryRowContext(ctx, `SELECT COALESCE(
			(SELECT value FROM preferences WHERE owner=? AND name='import-mode'),'smart')`, id).Scan(&value)
		if err != nil {
			return storageFailure(err)
		}
		mode, _ = canonicalImportMode(value)
	}
	return commandReply{content: fmt.Sprintf("Your import mode: %s. Sonosphere-only excludes imports; full includes all imports; until-scrobbling includes imports strictly before the earliest cached Sonosphere listen (all imports if none); smart prefers Sonosphere artist/track matches within 30 seconds, ignoring case and album. Imports require a linked username with exactly one owner; shared usernames suppress all imports for privacy. Stored history is retained.", mode)}
}

// importDebug reads a single SQLite snapshot. Raw/effective counts are for the
// caller's linked username; import counts ALWAYS use the caller's owner ID,
// including when unlinked. No username/owner override is accepted. A plain
// argument finds literal track-title substrings (not SQL LIKE wildcards);
// "artist | track" finds an exact, case-insensitive pair. Empty means totals.
func (a *application) importDebug(ctx context.Context, id, argument string) commandReply {
	argument = strings.TrimSpace(argument)
	artist, track, pair := strings.Cut(argument, "|")
	artist, track = strings.TrimSpace(artist), strings.TrimSpace(track)
	if strings.TrimSpace(id) == "" || len(argument) > 512 ||
		(pair && (artist == "" || track == "" || strings.Contains(track, "|"))) {
		return commandReply{content: "Use importdebug with no argument, a literal track-title substring, or artist | track for an exact pair (up to 512 bytes). Only your own imports are inspected."}
	}
	if !pair {
		track, artist = argument, ""
	}
	var raw, imported, effective, owners int64
	var value string
	err := a.store.db.QueryRowContext(ctx, `WITH identity AS (
		SELECT (SELECT username FROM accounts WHERE discord_id=?) AS username
	), candidates AS (
		SELECT 'raw' AS source,artist,track FROM listens
		WHERE username=(SELECT username FROM identity)
		UNION ALL
		SELECT 'import',artist,track FROM imported_listens WHERE owner=?
		UNION ALL
		SELECT 'effective',artist,track FROM effective_listens
		WHERE username=(SELECT username FROM identity)
	), matched AS (
		SELECT source FROM candidates WHERE
		(?=0 AND instr(lower(track),lower(?))>0)
		OR (?=1 AND lower(artist)=lower(?) AND lower(track)=lower(?))
	)
	SELECT (SELECT COUNT(*) FROM matched WHERE source='raw'),
		(SELECT COUNT(*) FROM matched WHERE source='import'),
		(SELECT COUNT(*) FROM matched WHERE source='effective'),
		(SELECT COUNT(*) FROM accounts WHERE username=(SELECT username FROM identity)),
		COALESCE((SELECT value FROM preferences WHERE owner=? AND name='import-mode'),'smart')`,
		id, id, pair, track, pair, artist, track, id).Scan(&raw, &imported, &effective, &owners, &value)
	if err != nil {
		return storageFailure(err)
	}
	mode, _ := canonicalImportMode(value)
	scope := "Totals"
	if argument != "" {
		scope = "Track matches"
	}
	status := "Imports eligible under your mode."
	if owners == 0 {
		status = "No linked username; imports are stored but not effective."
	} else if owners > 1 {
		status = "Shared username: all imports suppressed for privacy."
	}
	return commandReply{content: fmt.Sprintf("%s — raw Sonosphere: %d; your stored imports: %d; effective: %d. Your mode: %s. %s Counts use cached local history.", scope, raw, imported, effective, mode, status)}
}
