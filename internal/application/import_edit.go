package application

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"unicode"
)

const importEditHelp = "Use [preview] artist|album|track rename OLD | NEW or [preview] artist|album|track delete NAME. Names are trimmed, exact and case-sensitive; spaces are allowed, pipes are not. No quotes or escapes are interpreted. Preview counts matches without changing data. Only your local imports are edited."

type importEditOperation struct {
	field, action, old, replacement string
	preview                         bool
}

func importEditWord(input string) (string, string) {
	input = strings.TrimSpace(input)
	end := strings.IndexFunc(input, unicode.IsSpace)
	if end < 0 {
		return input, ""
	}
	return input[:end], strings.TrimSpace(input[end:])
}

func parseImportEdit(argument string) (importEditOperation, bool) {
	var op importEditOperation
	op.field, argument = importEditWord(argument)
	if op.field == "preview" {
		op.preview = true
		op.field, argument = importEditWord(argument)
	}
	// This allowlist is the only source of interpolated SQL identifiers.
	if op.field != "artist" && op.field != "album" && op.field != "track" {
		return op, false
	}
	op.action, argument = importEditWord(argument)
	switch op.action {
	case "rename":
		if strings.Count(argument, "|") != 1 {
			return op, false
		}
		op.old, op.replacement, _ = strings.Cut(argument, "|")
		op.old, op.replacement = strings.TrimSpace(op.old), strings.TrimSpace(op.replacement)
		return op, op.old != "" && op.replacement != "" && op.old != op.replacement
	case "delete":
		op.old = strings.TrimSpace(argument)
		return op, op.old != "" && !strings.Contains(op.old, "|")
	default:
		return op, false
	}
}

// editImports accepts exactly:
//
//	[preview] (artist|album|track) rename OLD | NEW
//	[preview] (artist|album|track) delete NAME
//
// Keywords are lowercase. Names are trimmed, case-sensitive literal values;
// spaces are allowed, but empty names and pipes within names are unsupported.
// Album/track names match across all artists belonging to the invoking owner.
// Renaming to the same name is invalid. Preview is a nonbinding count, not a
// confirmation token: omit it to execute against the then-current database.
// On a primary-key collision the existing destination row wins (including its
// album/duration). All other failures roll back the entire edit. Neither linked
// owners nor cached/remote Sonosphere listens are modified; no login is needed.
func (a *application) editImports(ctx context.Context, id, argument string) commandReply {
	op, valid := parseImportEdit(argument)
	if !valid || strings.TrimSpace(id) == "" {
		return commandReply{content: importEditHelp}
	}
	tx, err := a.store.db.BeginTx(ctx, nil)
	if err != nil {
		return storageFailure(err)
	}
	defer tx.Rollback()

	predicate := "owner=? AND " + op.field + "=?"
	var count int64
	err = tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM imported_listens WHERE "+predicate, id, op.old).Scan(&count)
	if err != nil {
		return storageFailure(err)
	}
	if op.preview {
		return commandReply{content: fmt.Sprintf("Preview: %d imported listens match this %s %s. Nothing changed. Rename collisions keep the existing destination listen; omit preview to execute.", count, op.field, op.action)}
	}

	deduplicated, err := op.apply(ctx, tx, id, predicate, count)
	if err != nil {
		return storageFailure(err)
	}
	if err := tx.Commit(); err != nil {
		return storageFailure(err)
	}
	return commandReply{content: fmt.Sprintf("Import %s complete: %d matched listens, %d deduplicated collisions. Only your local imports changed.", op.action, count, deduplicated)}
}

func (op importEditOperation) apply(ctx context.Context, tx *sql.Tx, id, predicate string, count int64) (int64, error) {
	if op.action == "delete" {
		_, err := tx.ExecContext(ctx, "DELETE FROM imported_listens WHERE "+predicate, id, op.old)
		return 0, err
	}
	if op.field == "album" {
		_, err := tx.ExecContext(ctx, "UPDATE imported_listens SET album=? WHERE "+predicate, op.replacement, id, op.old)
		return 0, err
	}

	columns := []string{"owner", "listened_at", "artist", "album", "track", "duration_ms"}
	for index, column := range columns {
		if column == op.field {
			columns[index] = "?"
		}
	}
	// Insert before deleting: only the specific PK conflict is suppressed. A
	// trigger, constraint or subsequent delete failure must roll back both steps.
	query := `INSERT INTO imported_listens(owner,listened_at,artist,album,track,duration_ms)
		SELECT ` + strings.Join(columns, ",") + ` FROM imported_listens WHERE ` + predicate + `
		ON CONFLICT(owner,listened_at,artist,track) DO NOTHING`
	result, err := tx.ExecContext(ctx, query, op.replacement, id, op.old)
	if err != nil {
		return 0, err
	}
	inserted, err := result.RowsAffected()
	if err != nil {
		return 0, err
	}
	_, err = tx.ExecContext(ctx, "DELETE FROM imported_listens WHERE "+predicate, id, op.old)
	return count - inserted, err
}
