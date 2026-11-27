package application

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func importEditTestApp(t *testing.T) *application {
	t.Helper()
	store, err := openStore(filepath.Join(t.TempDir(), "imports.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.db.Close() })
	// Nil music makes accidental Sonosphere access fail these tests.
	return &application{store: store}
}

func importEditSeed(t *testing.T, app *application, owner string, timestamp int, artist, album, track string, duration int) {
	t.Helper()
	_, err := app.store.db.Exec(`INSERT INTO imported_listens VALUES(?,?,?,?,?,?)`,
		owner, timestamp, artist, album, track, duration)
	if err != nil {
		t.Fatal(err)
	}
}

func importEditSnapshot(t *testing.T, app *application) string {
	t.Helper()
	rows, err := app.store.db.Query(`SELECT owner,listened_at,artist,album,track,duration_ms
		FROM imported_listens ORDER BY owner,listened_at,artist,track`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var snapshot strings.Builder
	for rows.Next() {
		var owner, artist, album, track string
		var timestamp, duration int64
		if err := rows.Scan(&owner, &timestamp, &artist, &album, &track, &duration); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&snapshot, "%q %d %q %q %q %d\n", owner, timestamp, artist, album, track, duration)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return snapshot.String()
}

func TestImportEditOwnerIsolation(t *testing.T) {
	for _, field := range []string{"artist", "album", "track"} {
		for _, action := range []string{"rename", "delete"} {
			t.Run(field+"/"+action, func(t *testing.T) {
				app := importEditTestApp(t)
				ctx := context.Background()
				for _, owner := range []string{"1", "2"} {
					if err := app.store.link(ctx, owner, "shared-profile"); err != nil {
						t.Fatal(err)
					}
					importEditSeed(t, app, owner, 100, "Old", "Old", "Old", 42)
				}
				if _, err := app.store.db.Exec(`INSERT INTO listens VALUES('shared-profile',100,'Old','Old','Old',42)`); err != nil {
					t.Fatal(err)
				}
				argument := field + " " + action + " Old"
				if action == "rename" {
					argument += " | New"
				}
				before := importEditSnapshot(t, app)
				reply := app.editImports(ctx, "1", "preview "+argument)
				if !strings.Contains(reply.content, "1 imported listens") || before != importEditSnapshot(t, app) {
					t.Fatalf("preview mutated data or wrong count: %s", reply.content)
				}
				reply = app.editImports(ctx, "1", argument)
				if !strings.Contains(reply.content, "1 matched listens") {
					t.Fatal(reply.content)
				}
				var value string
				if err := app.store.db.QueryRow("SELECT " + field + " FROM imported_listens WHERE owner='2'").Scan(&value); err != nil || value != "Old" {
					t.Fatalf("other owner: %q %v", value, err)
				}
				var count int
				if err := app.store.db.QueryRow("SELECT COUNT(*) FROM listens WHERE artist='Old' AND album='Old' AND track='Old'").Scan(&count); err != nil || count != 1 {
					t.Fatalf("cached listens changed: %d %v", count, err)
				}
				if action == "delete" {
					if err := app.store.db.QueryRow("SELECT COUNT(*) FROM imported_listens WHERE owner='1'").Scan(&count); err != nil || count != 0 {
						t.Fatalf("delete: %d %v", count, err)
					}
				} else if err := app.store.db.QueryRow("SELECT " + field + " FROM imported_listens WHERE owner='1'").Scan(&value); err != nil || value != "New" {
					t.Fatalf("rename: %q %v", value, err)
				}
			})
		}
	}
}

func TestImportEditCollisions(t *testing.T) {
	for _, field := range []string{"artist", "track"} {
		t.Run(field, func(t *testing.T) {
			app := importEditTestApp(t)
			artist, track := "Old", "Song"
			if field == "track" {
				artist, track = "Artist", "Old"
			}
			importEditSeed(t, app, "1", 100, artist, "Source album", track, 10)
			importEditSeed(t, app, "1", 200, artist, "Source album", track, 20)
			if field == "artist" {
				artist = "New"
			} else {
				track = "New"
			}
			importEditSeed(t, app, "1", 100, artist, "Destination album", track, 99)
			reply := app.editImports(context.Background(), "1", field+" rename Old | New")
			if !strings.Contains(reply.content, "2 matched listens, 1 deduplicated collisions") {
				t.Fatal(reply.content)
			}
			var album string
			var duration, count int
			if err := app.store.db.QueryRow("SELECT album,duration_ms FROM imported_listens WHERE listened_at=100").Scan(&album, &duration); err != nil || album != "Destination album" || duration != 99 {
				t.Fatalf("destination overwritten: %q %d %v", album, duration, err)
			}
			if err := app.store.db.QueryRow("SELECT COUNT(*) FROM imported_listens WHERE " + field + "='New'").Scan(&count); err != nil || count != 2 {
				t.Fatalf("dedup: %d %v", count, err)
			}
		})
	}
}

func TestImportEditRollback(t *testing.T) {
	for _, failure := range []string{"INSERT", "DELETE", "UPDATE"} {
		t.Run(failure, func(t *testing.T) {
			app := importEditTestApp(t)
			importEditSeed(t, app, "1", 100, "Old", "Old", "Song", 10)
			importEditSeed(t, app, "1", 200, "Old", "Old", "Song", 20)
			importEditSeed(t, app, "1", 100, "New", "Destination", "Song", 99)
			before := importEditSnapshot(t, app)
			_, err := app.store.db.Exec("CREATE TRIGGER reject_edit BEFORE " + failure + ` ON imported_listens
				BEGIN SELECT RAISE(ABORT,'edit rejected'); END`)
			if err != nil {
				t.Fatal(err)
			}
			argument := "artist rename Old | New"
			if failure == "UPDATE" {
				argument = "album rename Old | New"
			}
			reply := app.editImports(context.Background(), "1", argument)
			if strings.Contains(reply.content, "complete:") || before != importEditSnapshot(t, app) {
				t.Fatalf("failed operation did not roll back: %s", reply.content)
			}
		})
	}
}

func TestImportEditInvalidInput(t *testing.T) {
	app := importEditTestApp(t)
	importEditSeed(t, app, "1", 100, "Old", "Album", "Track", 10)
	before := importEditSnapshot(t, app)
	for _, argument := range []string{
		"", "preview", "artist", "artist move Old | New", "owner delete 1",
		"artist rename Old", "artist rename | New", "artist rename Old |",
		"artist rename Old | New | Extra", "artist rename Old | Old",
		"artist delete", "track delete Old | New", "Artist delete Old",
		"preview preview artist delete Old", "artist;DROP TABLE imported_listens delete Old",
	} {
		reply := app.editImports(context.Background(), "1", argument)
		if reply.content != importEditHelp || before != importEditSnapshot(t, app) {
			t.Fatalf("invalid argument %q: %s", argument, reply.content)
		}
	}
	if reply := app.editImports(context.Background(), "", "artist delete Old"); reply.content != importEditHelp {
		t.Fatal("empty owner accepted")
	}
}

func TestImportEditLiteralNamesAndOwners(t *testing.T) {
	app := importEditTestApp(t)
	name := "O'Brien %_ ; DROP TABLE imported_listens --"
	owner := "1' OR 1=1 --"
	importEditSeed(t, app, owner, 100, name, "Album", "Song", 10)
	importEditSeed(t, app, "2", 100, name, "Album", "Song", 10)
	importEditSeed(t, app, owner, 200, strings.ToLower(name), "Album", "Song", 10)
	reply := app.editImports(context.Background(), owner, " \tpreview\tartist rename "+name+" | New Name ")
	if !strings.Contains(reply.content, "1 imported listens") {
		t.Fatal(reply.content)
	}
	reply = app.editImports(context.Background(), owner, "artist rename "+name+" | New Name")
	if !strings.Contains(reply.content, "1 matched listens") {
		t.Fatal(reply.content)
	}
	var count int
	if err := app.store.db.QueryRow("SELECT COUNT(*) FROM imported_listens WHERE artist=?", name).Scan(&count); err != nil || count != 1 {
		t.Fatalf("literal matching/isolation: %d %v", count, err)
	}
	reply = app.editImports(context.Background(), owner, "track delete No such song")
	if !strings.Contains(reply.content, "0 matched listens") {
		t.Fatal(reply.content)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	before := importEditSnapshot(t, app)
	app.editImports(ctx, owner, "artist delete New Name")
	if before != importEditSnapshot(t, app) {
		t.Fatal("canceled operation mutated data")
	}
}
