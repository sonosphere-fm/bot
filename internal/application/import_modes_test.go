package application

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func importModesApp(t *testing.T) *application {
	t.Helper()
	s, err := openStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.db.Close() })
	if err := s.ensureImportModes(context.Background()); err != nil {
		t.Fatal(err)
	}
	return &application{store: s}
}

func importModesExec(t *testing.T, a *application, query string, args ...any) {
	t.Helper()
	if _, err := a.store.db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func importModesCount(t *testing.T, a *application, username string) int {
	t.Helper()
	var count int
	if err := a.store.db.QueryRow("SELECT COUNT(*) FROM effective_listens WHERE username=?", username).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestImportModesMerge(t *testing.T) {
	a := importModesApp(t)
	ctx := context.Background()
	importModesExec(t, a, "INSERT INTO accounts VALUES('owner','cat')")
	importModesExec(t, a, "INSERT INTO listens VALUES('cat',1000,'Artist','Raw album','Song',42)")
	// Smart suppresses both inclusive 30-second boundaries, ignores case/album,
	// but preserves distinct plays, different artists, and different tracks.
	for _, timestamp := range []int{900, 969, 970, 1000, 1030, 1031} {
		importModesExec(t, a, "INSERT INTO imported_listens VALUES('owner',?,'artist','Other album','sOnG',99)", timestamp)
	}
	importModesExec(t, a, "INSERT INTO imported_listens VALUES('owner',1000,'Other','Album','Song',99)")
	importModesExec(t, a, "INSERT INTO imported_listens VALUES('owner',1000,'Artist','Album','Different',99)")
	for _, tc := range []struct {
		mode string
		want int
	}{
		{"", 6}, {"full", 9}, {"until-scrobbling", 4},
		{"sonosphere-only", 1}, {"lastfm-only", 1}, {"smart", 6},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			a.importMode(ctx, "owner", tc.mode)
			if got := importModesCount(t, a, "cat"); got != tc.want {
				t.Fatalf("mode %q: got %d want %d", tc.mode, got, tc.want)
			}
		})
	}
	// Legacy values and unknown stored modes use the same policy as commands.
	for _, tc := range []struct {
		value string
		want  int
	}{
		{"lastfm-only", 1}, {" FULL ", 9}, {"unknown", 6},
	} {
		importModesExec(t, a, "UPDATE preferences SET value=? WHERE owner='owner'", tc.value)
		if got := importModesCount(t, a, "cat"); got != tc.want {
			t.Fatalf("stored mode %q: got %d want %d", tc.value, got, tc.want)
		}
	}
}

func TestImportModesNoRawAndLiveCutoff(t *testing.T) {
	a := importModesApp(t)
	ctx := context.Background()
	importModesExec(t, a, "INSERT INTO accounts VALUES('owner','cat')")
	for _, timestamp := range []int{100, 200, 300} {
		importModesExec(t, a, "INSERT INTO imported_listens VALUES('owner',?,'A','B','T',1)", timestamp)
	}
	a.importMode(ctx, "owner", "until-scrobbling")
	if got := importModesCount(t, a, "cat"); got != 3 {
		t.Fatalf("without raw: %d", got)
	}
	importModesExec(t, a, "INSERT INTO listens VALUES('cat',200,'A','B','T',2)")
	if got := importModesCount(t, a, "cat"); got != 2 {
		t.Fatalf("cutoff is strict: %d", got)
	}
	importModesExec(t, a, "INSERT INTO listens VALUES('cat',50,'A','B','Old',2)")
	if got := importModesCount(t, a, "cat"); got != 2 {
		t.Fatalf("backfill updates cutoff: %d", got)
	}
}

func TestImportModesSharedUsernamePrivacy(t *testing.T) {
	for _, order := range [][]string{{"10", "2"}, {"2", "10"}} {
		a := importModesApp(t)
		ctx := context.Background()
		for _, owner := range order {
			importModesExec(t, a, "INSERT INTO accounts VALUES(?,'shared')", owner)
			importModesExec(t, a, "INSERT INTO imported_listens VALUES(?,100,'Private','Album',?,1)", owner, owner)
			a.importMode(ctx, owner, "full")
		}
		importModesExec(t, a, "INSERT INTO listens VALUES('shared',200,'Public','Album','Raw',2)")
		importModesExec(t, a, "INSERT INTO imported_listens VALUES('unlinked',100,'Secret','Album','Hidden',1)")
		for _, mode := range []string{"smart", "full", "until-scrobbling", "sonosphere-only"} {
			a.importMode(ctx, "10", mode)
			if got := importModesCount(t, a, "shared"); got != 1 {
				t.Fatalf("shared mode %s leaked imports: %d", mode, got)
			}
		}
		reply := a.importDebug(ctx, "10", "2").content
		if !strings.Contains(reply, "your stored imports: 0; effective: 0") || !strings.Contains(reply, "suppressed for privacy") {
			t.Fatalf("cross-owner diagnostic: %s", reply)
		}
		// Relinking exposes only each username's sole owner's history.
		importModesExec(t, a, "UPDATE accounts SET username='other' WHERE discord_id='2'")
		a.importMode(ctx, "10", "full")
		if importModesCount(t, a, "shared") != 2 || importModesCount(t, a, "other") != 1 {
			t.Fatal("relink did not isolate owner histories")
		}
	}
}

func TestImportModeCommandAndDiagnostics(t *testing.T) {
	a := importModesApp(t)
	ctx := context.Background()
	if reply := a.importMode(ctx, "one", "").content; !strings.Contains(reply, "mode: smart.") {
		t.Fatal(reply)
	}
	if reply := a.importMode(ctx, "one", " LASTFM-ONLY ").content; !strings.Contains(reply, "mode: sonosphere-only.") {
		t.Fatal(reply)
	}
	a.importMode(ctx, "two", "full")
	for _, bad := range []string{"full extra", "unknown", "full'; DROP TABLE listens;--"} {
		if reply := a.importMode(ctx, "one", bad).content; reply != importModeHelp {
			t.Fatal(reply)
		}
	}
	if reply := a.importMode(ctx, "one", "").content; !strings.Contains(reply, "mode: sonosphere-only.") {
		t.Fatalf("invalid input changed mode: %s", reply)
	}
	importModesExec(t, a, "INSERT INTO accounts VALUES('one','cat'),('two','dog')")
	importModesExec(t, a, "INSERT INTO listens VALUES('cat',100,'Artist','B','100%_ Song',1),('dog',100,'Secret','B','100%_ Song',1)")
	importModesExec(t, a, "INSERT INTO imported_listens VALUES('one',110,'Artist','B','100%_ Song',1),('two',100,'Secret','B','Private',1)")
	a.importMode(ctx, "one", "smart")
	for _, query := range []string{"", "%_", "artist | 100%_ song"} {
		reply := a.importDebug(ctx, "one", query).content
		if !strings.Contains(reply, "raw Sonosphere: 1; your stored imports: 1; effective: 1") {
			t.Fatalf("query %q: %s", query, reply)
		}
	}
	for _, query := range []string{"missing", "' OR 1=1 --", "Private"} {
		if reply := a.importDebug(ctx, "one", query).content; !strings.Contains(reply, "raw Sonosphere: 0; your stored imports: 0; effective: 0") {
			t.Fatalf("query %q: %s", query, reply)
		}
	}
	for _, query := range []string{"a|", "|b", "a|b|c", strings.Repeat("x", 513)} {
		if reply := a.importDebug(ctx, "one", query).content; !strings.HasPrefix(reply, "Use importdebug") {
			t.Fatal(reply)
		}
	}
	importModesExec(t, a, "INSERT INTO imported_listens VALUES('orphan',100,'Own','B','Track',1)")
	if reply := a.importDebug(ctx, "orphan", "").content; !strings.Contains(reply, "your stored imports: 1; effective: 0") || !strings.Contains(reply, "No linked username") {
		t.Fatal(reply)
	}
}

func TestImportModesMigrationPersistenceAndColumns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "modes.db")
	s, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.db.Close()
	a := &application{store: s}
	ctx := context.Background()
	importModesExec(t, a, "INSERT INTO accounts VALUES('one','cat')")
	importModesExec(t, a, "INSERT INTO imported_listens VALUES('one',100,'A','B','T',1)")
	a.importMode(ctx, "one", "sonosphere-only")
	for range 2 {
		if err := s.ensureImportModes(ctx); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := s.db.Query("SELECT * FROM effective_listens")
	if err != nil {
		t.Fatal(err)
	}
	columns, err := rows.Columns()
	rows.Close()
	want := []string{"username", "listened_at", "artist", "album", "track", "duration_ms"}
	if err != nil || !reflect.DeepEqual(columns, want) {
		t.Fatalf("columns=%v err=%v", columns, err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := s.ensureImportModes(canceled); err == nil {
		t.Fatal("expected cancellation")
	}
	if importModesCount(t, a, "cat") != 0 {
		t.Fatal("canceled migration lost mode")
	}
	s.db.Close()
	reopened, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.db.Close()
	a.store = reopened
	if err := reopened.ensureImportModes(ctx); err != nil {
		t.Fatal(err)
	}
	if importModesCount(t, a, "cat") != 0 {
		t.Fatal("mode not persisted")
	}
	a.importMode(ctx, "one", "full")
	if importModesCount(t, a, "cat") != 1 {
		t.Fatal("migration removed stored imports")
	}
}

func TestImportModesCanceledCommandsKeepPreferences(t *testing.T) {
	a := importModesApp(t)
	ctx := context.Background()
	a.importMode(ctx, "one", "full")
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	// A failed read must not silently report a default or zero diagnostic counts.
	for _, reply := range []commandReply{
		a.importMode(canceled, "one", "smart"),
		a.importMode(canceled, "one", ""),
		a.importDebug(canceled, "one", ""),
	} {
		if strings.Contains(reply.content, "Your import mode:") || strings.Contains(reply.content, "raw Sonosphere:") {
			t.Fatalf("canceled operation reported success: %s", reply.content)
		}
	}
	if reply := a.importMode(ctx, "one", "").content; !strings.Contains(reply, "mode: full.") {
		t.Fatalf("canceled write changed preference: %s", reply)
	}
}
