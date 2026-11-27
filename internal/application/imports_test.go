package application

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestSpotifyImport(t *testing.T) {
	data := `[{"ts":"2024-01-01T12:00:00Z","master_metadata_album_artist_name":"Artist","master_metadata_album_album_name":"Album","master_metadata_track_name":"Track","ms_played":40000},{"ts":"2024-01-01T12:01:00Z","master_metadata_album_artist_name":"Artist","master_metadata_track_name":"Skip","ms_played":1000}]`
	items, err := parseSpotifyImport(strings.NewReader(data))
	if err != nil || len(items) != 1 || items[0].Metadata.Track != "Track" {
		t.Fatalf("unexpected import: %+v %v", items, err)
	}
	var buffer bytes.Buffer
	archive := zip.NewWriter(&buffer)
	file, err := archive.Create("history.json")
	if err != nil {
		t.Fatal(err)
	}
	file.Write([]byte(data))
	archive.Close()
	items, err = parseImport(buffer.Bytes(), "history.zip", "spotify")
	if err != nil || len(items) != 1 {
		t.Fatalf("ZIP import: %+v %v", items, err)
	}
}

func TestImportMergeAndDeletion(t *testing.T) {
	app := testApp(t, func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected request") })
	ctx := context.Background()
	if err := app.store.link(ctx, "1", "cat"); err != nil {
		t.Fatal(err)
	}
	item := listen{Timestamp: 1700000000}
	item.Metadata.Artist = "Artist"
	item.Metadata.Track = "Track"
	if err := app.store.saveListens(ctx, "cat", []listen{item}); err != nil {
		t.Fatal(err)
	}
	for _, timestamp := range []int64{1700000010, 1600000000} {
		if _, err := app.store.db.Exec("INSERT INTO imported_listens VALUES(?,?,?,?,?,?)", "1", timestamp, "Artist", "Album", "Track", 100000); err != nil {
			t.Fatal(err)
		}
	}
	var count int
	if err := app.store.db.QueryRow("SELECT COUNT(*) FROM effective_listens WHERE username='cat'").Scan(&count); err != nil || count != 2 {
		t.Fatalf("merge count=%d err=%v", count, err)
	}
	app.importHistory(ctx, "1", "delete")
	if err := app.store.db.QueryRow("SELECT COUNT(*) FROM effective_listens WHERE username='cat'").Scan(&count); err != nil || count != 1 {
		t.Fatalf("delete count=%d err=%v", count, err)
	}
}

func TestAppleImport(t *testing.T) {
	items, err := parseAppleImport(strings.NewReader("Artist Name,Song Name,Album Name,Event Start Timestamp\nArtist,Song,Album,2024-01-01T12:00:00Z\n"))
	if err != nil || len(items) != 1 || items[0].Metadata.Artist != "Artist" {
		t.Fatalf("unexpected Apple import: %+v %v", items, err)
	}
	if _, err = parseAppleImport(strings.NewReader("Song Name,Event Start Timestamp\nSong,2024-01-01T12:00:00Z\n")); err == nil {
		t.Fatal("missing artist must not be silently imported")
	}
}

func TestImportSpotifyValidation(t *testing.T) {
	valid := `{"ts":"2024-01-01T12:00:00Z","master_metadata_album_artist_name":" Artist ","master_metadata_track_name":" Track ","ms_played":30000}`
	for _, tc := range []struct {
		name, data string
		wantError  bool
		wantCount  int
	}{
		{"basic history", `[{"endTime":"2024-01-01 12:00","artistName":"Artist","trackName":"Track","msPlayed":30000}]`, false, 1},
		{"BOM and whitespace", "\ufeff [" + valid + "]\n", false, 1},
		{"podcast", `[{"episode_name":"Podcast","ms_played":40000}]`, false, 0},
		{"short play", "[" + strings.Replace(valid, "30000", "29999", 1) + "]", false, 0},
		{"null", "null", true, 0},
		{"null row", "[null]", true, 0},
		{"trailing document", "[" + valid + "] []", true, 0},
		{"truncated", "[" + valid, true, 0},
		{"negative duration", "[" + strings.Replace(valid, "30000", "-1", 1) + "]", true, 0},
		{"future timestamp", "[" + strings.Replace(valid, "2024-01-01", "2999-01-01", 1) + "]", true, 0},
		{"missing metadata", `[{"ts":"2024-01-01T12:00:00Z","ms_played":40000}]`, true, 0},
		{"control metadata", "[" + strings.Replace(valid, " Track ", `Track\u0000`, 1) + "]", true, 0},
		{"oversized metadata", "[" + strings.Replace(valid, " Track ", strings.Repeat("x", 4097), 1) + "]", true, 0},
		{"invalid UTF8", "[" + strings.Replace(valid, " Track ", string([]byte{255}), 1) + "]", true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items, err := parseSpotifyImport(strings.NewReader(tc.data))
			if (err != nil) != tc.wantError || len(items) != tc.wantCount {
				t.Fatalf("items=%d err=%v", len(items), err)
			}
			if len(items) > 0 && (items[0].Metadata.Artist != "Artist" || items[0].Metadata.Track != "Track") {
				t.Fatalf("metadata not normalized: %+v", items[0])
			}
		})
	}
}

func TestImportAppleValidation(t *testing.T) {
	for _, tc := range []struct {
		name, data string
		wantError  bool
	}{
		{"aliases", "\ufeff artist ,track,album,play date utc,Play Duration Milliseconds\n Artist , Song , Album ,2024-01-01 12:00:00,42000\n", false},
		{"timezone", "Artist,Track,Date Played\nArtist,Song,2024-01-01T12:00:00+0200\n", false},
		{"quoted fields", "Artist,Track,Date Played\nArtist,\"Song, live\",2024-01-01T12:00:00Z\n", false},
		{"duplicate column", "Artist,artist,Track,Date Played\nArtist,Other,Song,2024-01-01T12:00:00Z\n", true},
		{"short row", "Artist,Track,Date Played\nArtist,Song\n", true},
		{"bad duration", "Artist,Track,Date Played,Play Duration Milliseconds\nArtist,Song,2024-01-01T12:00:00Z,-10\n", true},
		{"bad date", "Artist,Track,Date Played\nArtist,Song,yesterday\n", true},
		{"missing artist", "Album,Track,Date Played\nAlbum,Song,2024-01-01T12:00:00Z\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items, err := parseAppleImport(strings.NewReader(tc.data))
			if (err != nil) != tc.wantError || (!tc.wantError && len(items) != 1) {
				t.Fatalf("items=%d err=%v", len(items), err)
			}
		})
	}
}

func importTestZIP(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buffer bytes.Buffer
	w := zip.NewWriter(&buffer)
	for name, data := range files {
		entry, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(entry, data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func TestImportArchiveProtection(t *testing.T) {
	valid := `[{"ts":"2024-01-01T12:00:00Z","master_metadata_album_artist_name":"Artist","master_metadata_track_name":"Track","ms_played":40000}]`
	files := map[string]string{"nested/HISTORY.JSON": valid, "__MACOSX/._history.json": "invalid", "readme.txt": "ignored"}
	items, err := parseImport(importTestZIP(t, files), "HISTORY.ZIP", "spotify")
	if err != nil || len(items) != 1 {
		t.Fatalf("nested archive: %d %v", len(items), err)
	}
	for _, tc := range []struct {
		name, filename, service string
		data                    []byte
	}{
		{"wrong service", "history.json", "other", []byte(valid)},
		{"wrong extension", "history.csv", "spotify", []byte(valid)},
		{"oversized upload", "history.json", "spotify", make([]byte, maxImportBytes+1)},
		{"invalid archive", "history.zip", "spotify", []byte("not zip")},
		{"no history", "history.zip", "spotify", importTestZIP(t, map[string]string{"readme.txt": "nothing"})},
		{"expanded bomb", "history.zip", "spotify", importTestZIP(t, map[string]string{"history.json": strings.Repeat(" ", maxImportExpandedBytes+1)})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if items, err := parseImport(tc.data, tc.filename, tc.service); err == nil || items != nil {
				t.Fatalf("expected atomic rejection: %d %v", len(items), err)
			}
		})
	}
	// Tamper with the central directory's size: actual output must not be
	// trusted even when the archive claims a tiny uncompressed size.
	data := importTestZIP(t, map[string]string{"history.json": valid})
	central := bytes.Index(data, []byte{'P', 'K', 1, 2})
	if central < 0 {
		t.Fatal("missing ZIP central directory")
	}
	binary.LittleEndian.PutUint32(data[central+24:central+28], 1)
	if _, err := parseImport(data, "history.zip", "spotify"); err == nil {
		t.Fatal("forged uncompressed size accepted")
	}
	files = map[string]string{}
	for i := 0; i <= maxImportFiles; i++ {
		files[fmt.Sprintf("%d.txt", i)] = ""
	}
	if _, err := parseImport(importTestZIP(t, files), "history.zip", "spotify"); err == nil {
		t.Fatal("too many ZIP entries accepted")
	}
}

type importTestTransport func(*http.Request) (*http.Response, error)

func (f importTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestImportManagementAndMatching(t *testing.T) {
	app := testApp(t, func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected network request") })
	ctx := context.Background()
	for id, username := range map[string]string{"1": "cat", "2": "other"} {
		if err := app.store.link(ctx, id, username); err != nil {
			t.Fatal(err)
		}
	}
	for _, row := range []struct{ username, artist, album, track string }{
		{"cat", "Artist", "Album", "Song"},
		{"other", "Wrong artist", "Album", "Song"},
		{"other", "Other", "Other album", "Unknown"},
	} {
		if _, err := app.store.db.Exec(`INSERT INTO listens VALUES(?,?,?,?,?,?)`, row.username, 1700000000, row.artist, row.album, row.track, 0); err != nil {
			t.Fatal(err)
		}
	}
	match := app.importArtistMatcher(ctx, "1")
	if artist, err := match(" album ", "song"); err != nil || artist != "Artist" {
		t.Fatalf("match=%q err=%v", artist, err)
	}
	if _, err := match("Other album", "Unknown"); err == nil {
		t.Fatal("matched another user's history")
	}
	data := "Album Name,Song Name,Event Start Timestamp\nAlbum,Song,2024-01-01T12:00:00Z\n"
	app.music.http.Transport = importTestTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data)), Header: http.Header{}}, nil
	})
	ctx = context.WithValue(ctx, attachmentContextKey{}, importAttachment{URL: "https://cdn.discordapp.com/attachments/1/2/history.csv", Filename: "history.csv"})
	count := func(owner string) int {
		t.Helper()
		var n int
		if err := app.store.db.QueryRow("SELECT COUNT(*) FROM imported_listens WHERE owner=?", owner).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if reply := app.importHistory(ctx, "1", "applemusic preview"); !strings.Contains(reply.content, "Validated 1") || count("1") != 0 {
		t.Fatalf("preview: %+v", reply)
	}
	for i := 0; i < 2; i++ {
		want := "Stored 1"
		if i == 1 {
			want = "Stored 0"
		}
		if reply := app.importHistory(ctx, "1", "applemusic"); !strings.Contains(reply.content, want) || count("1") != 1 {
			t.Fatalf("append: %+v", reply)
		}
	}
	if _, err := app.store.db.Exec(`INSERT INTO imported_listens VALUES('2',1600000000,'Artist','Album','Old',0)`); err != nil {
		t.Fatal(err)
	}
	data = "Artist,Track,Date Played\nArtist,Replacement,2023-01-01T00:00:00Z\n"
	if reply := app.importHistory(ctx, "1", "applemusic replace"); !strings.Contains(reply.content, "Stored 1") || count("1") != 1 || count("2") != 1 {
		t.Fatalf("replace: %+v", reply)
	}
	data = "Artist,Track,Date Played\nArtist,Bad,invalid\n"
	if reply := app.importHistory(ctx, "1", "applemusic replace"); strings.Contains(reply.content, "Stored") || count("1") != 1 {
		t.Fatalf("invalid replacement: %+v", reply)
	}
	if reply := app.importHistory(ctx, "1", "manage"); !strings.Contains(reply.content, "2023-01-01") {
		t.Fatalf("manage: %+v", reply)
	}
	if _, err := app.store.db.Exec(`INSERT INTO listens VALUES('cat',1700000001,'Conflicting artist','Album','Song',0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := app.importArtistMatcher(ctx, "1")("Album", "Song"); err == nil {
		t.Fatal("ambiguous metadata accepted")
	}
}

func TestImportDownloadValidation(t *testing.T) {
	app := testApp(t, func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected network request") })
	requests := 0
	app.music.http.Transport = importTestTransport(func(r *http.Request) (*http.Response, error) {
		requests++
		return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": {"https://example.invalid/private"}}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	})
	for _, address := range []string{"http://cdn.discordapp.com/attachments/a", "https://cdn.discordapp.com.evil/attachments/a", "https://user@cdn.discordapp.com/attachments/a", "https://cdn.discordapp.com/other", "https://cdn.discordapp.com:443/attachments/a"} {
		ctx := context.WithValue(context.Background(), attachmentContextKey{}, importAttachment{URL: address, Filename: "history.json"})
		app.importHistory(ctx, "1", "spotify")
	}
	if requests != 0 {
		t.Fatal("invalid URL reached transport")
	}
	ctx := context.WithValue(context.Background(), attachmentContextKey{}, importAttachment{URL: "https://cdn.discordapp.com/attachments/1/2/history.json", Filename: "history.json"})
	if reply := app.importHistory(ctx, "1", "spotify"); !strings.Contains(reply.content, "Could not download") || requests != 1 {
		t.Fatalf("redirect escaped allowlist: %+v requests=%d", reply, requests)
	}
}

func TestImportLimitsAndRollback(t *testing.T) {
	if _, err := readImportBytes(strings.NewReader("12345"), 4); err == nil {
		t.Fatal("reader limit not enforced")
	}
	if data, err := readImportBytes(strings.NewReader("1234"), 4); err != nil || string(data) != "1234" {
		t.Fatalf("exact reader limit: %q %v", data, err)
	}
	if err := validateImportedListen(listen{Timestamp: time.Now().Add(48 * time.Hour).Unix()}, true); err == nil {
		t.Fatal("future timestamp accepted")
	}
	app := testApp(t, func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected request") })
	if _, err := app.store.db.Exec(`INSERT INTO imported_listens VALUES('1',1600000000,'Artist','','Old',0);
		CREATE TRIGGER reject_new_import BEFORE INSERT ON imported_listens WHEN NEW.track='Reject' BEGIN SELECT RAISE(ABORT,'test failure'); END;`); err != nil {
		t.Fatal(err)
	}
	data := "Artist,Track,Date Played\nArtist,New,2024-01-01T00:00:00Z\nArtist,Reject,2024-01-02T00:00:00Z\n"
	app.music.http.Transport = importTestTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(data))}, nil
	})
	ctx := context.WithValue(context.Background(), attachmentContextKey{}, importAttachment{URL: "https://cdn.discordapp.com/attachments/1/2/history.csv", Filename: "history.csv"})
	app.importHistory(ctx, "1", "applemusic replace")
	var track string
	if err := app.store.db.QueryRow("SELECT track FROM imported_listens WHERE owner='1'").Scan(&track); err != nil || track != "Old" {
		t.Fatalf("replacement failed to roll back: track=%q err=%v", track, err)
	}
}
