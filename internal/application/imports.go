package application

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	maxImportBytes         = 10 << 20
	maxImportExpandedBytes = 50 << 20
	maxImportListens       = 500000
	maxImportFiles         = 1000
)

func readImportBytes(reader io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, fmt.Errorf("could not read import data")
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("import exceeds size limit")
	}
	if !utf8.Valid(data) {
		return nil, fmt.Errorf("import must use UTF-8 text")
	}
	return bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")), nil
}

func validateImportedListen(item listen, requireArtist bool) error {
	if item.Timestamp <= 0 || item.Timestamp > time.Now().Add(24*time.Hour).Unix() {
		return fmt.Errorf("invalid or future listen timestamp")
	}
	if item.Metadata.Track == "" || (requireArtist && item.Metadata.Artist == "") {
		return fmt.Errorf("import lacks artist or track names; metadata matching is required for this export format")
	}
	for _, value := range []string{item.Metadata.Artist, item.Metadata.Album, item.Metadata.Track} {
		if len(value) > 4096 || strings.ContainsFunc(value, unicode.IsControl) {
			return fmt.Errorf("invalid or oversized import metadata")
		}
	}
	if item.Metadata.Info.Duration < 0 || item.Metadata.Info.Duration > int64(24*time.Hour/time.Millisecond) {
		return fmt.Errorf("invalid listen duration")
	}
	return nil
}

func parseSpotifyImport(reader io.Reader) ([]listen, error) {
	data, err := readImportBytes(reader, maxImportExpandedBytes)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	start, err := decoder.Token()
	if err != nil || start != json.Delim('[') {
		return nil, fmt.Errorf("invalid Spotify history JSON: expected an array")
	}
	var result []listen
	for count := 0; decoder.More(); count++ {
		if count >= maxImportListens {
			return nil, fmt.Errorf("import exceeds record limit")
		}
		var record struct {
			Timestamp     string `json:"ts"`
			Artist        string `json:"master_metadata_album_artist_name"`
			Album         string `json:"master_metadata_album_album_name"`
			Track         string `json:"master_metadata_track_name"`
			Duration      int64  `json:"ms_played"`
			EndTime       string `json:"endTime"`
			BasicArtist   string `json:"artistName"`
			BasicTrack    string `json:"trackName"`
			BasicDuration int64  `json:"msPlayed"`
			Episode       string `json:"episode_name"`
		}
		if err := decoder.Decode(&record); err != nil {
			return nil, fmt.Errorf("invalid Spotify history JSON record %d", count+1)
		}
		if record.Timestamp == "" && record.EndTime != "" {
			record.Timestamp, record.Artist, record.Track, record.Duration = record.EndTime, record.BasicArtist, record.BasicTrack, record.BasicDuration
		}
		if record.Episode != "" && record.Track == "" {
			continue
		}
		date, err := importTimestamp(record.Timestamp)
		if err != nil {
			return nil, fmt.Errorf("invalid Spotify listen timestamp")
		}
		item := listen{Timestamp: date.Unix()}
		item.Metadata.Artist = strings.TrimSpace(record.Artist)
		item.Metadata.Album = strings.TrimSpace(record.Album)
		item.Metadata.Track = strings.TrimSpace(record.Track)
		item.Metadata.Info.Duration = record.Duration
		if err := validateImportedListen(item, true); err != nil {
			return nil, err
		}
		if record.Duration < 30000 {
			continue
		}
		result = append(result, item)
	}
	if _, err := decoder.Token(); err != nil {
		return nil, fmt.Errorf("invalid Spotify history JSON ending")
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, fmt.Errorf("unexpected data after Spotify history")
	}
	return result, nil
}

func importTimestamp(value string) (time.Time, error) {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05", "2006-01-02 15:04", "2006-01-02T15:04:05Z0700", "2006-01-02 15:04:05 UTC"} {
		if date, err := time.Parse(layout, strings.TrimSpace(value)); err == nil {
			return date, nil
		}
	}
	return time.Time{}, fmt.Errorf("unrecognized listen timestamp")
}

func parseAppleImport(reader io.Reader) ([]listen, error) {
	return parseAppleImportMatched(reader, nil)
}

type importArtistMatcher func(album, track string) (string, error)

func parseAppleImportMatched(reader io.Reader, match importArtistMatcher) ([]listen, error) {
	data, err := readImportBytes(reader, maxImportExpandedBytes)
	if err != nil {
		return nil, err
	}
	parser := csv.NewReader(bytes.NewReader(data))
	header, err := parser.Read()
	if err != nil {
		return nil, fmt.Errorf("invalid Apple Music CSV")
	}
	columns := map[string]int{}
	for i, name := range header {
		name = strings.ToLower(strings.TrimSpace(name))
		if _, exists := columns[name]; exists {
			return nil, fmt.Errorf("duplicate Apple Music CSV column")
		}
		columns[name] = i
	}
	hasColumn := func(names ...string) bool {
		for _, name := range names {
			if _, ok := columns[strings.ToLower(name)]; ok {
				return true
			}
		}
		return false
	}
	if !hasColumn("Song Name", "Track Name", "Track") || !hasColumn("Event Start Timestamp", "Play Date UTC", "Date Played", "Last Played Date") {
		return nil, fmt.Errorf("Apple Music CSV lacks track or timestamp columns")
	}
	get := func(record []string, names ...string) string {
		for _, name := range names {
			if i, ok := columns[strings.ToLower(name)]; ok && i < len(record) && strings.TrimSpace(record[i]) != "" {
				return strings.TrimSpace(record[i])
			}
		}
		return ""
	}
	var result []listen
	for {
		record, err := parser.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("invalid Apple Music CSV row")
		}
		if len(result) >= maxImportListens {
			return nil, fmt.Errorf("import exceeds listen limit")
		}
		artist := get(record, "Artist Name", "Artist")
		track := get(record, "Song Name", "Track Name", "Track")
		album := get(record, "Album Name", "Album")
		if artist == "" && match != nil && album != "" && track != "" {
			artist, err = match(album, track)
			if err != nil {
				return nil, err
			}
		}
		if artist == "" || track == "" {
			return nil, fmt.Errorf("Apple Music export lacks artist or track names; metadata matching is required for this export format")
		}
		date, err := importTimestamp(get(record, "Event Start Timestamp", "Play Date UTC", "Date Played", "Last Played Date"))
		if err != nil {
			return nil, fmt.Errorf("unrecognized Apple Music timestamp")
		}
		item := listen{Timestamp: date.Unix()}
		item.Metadata.Artist = artist
		item.Metadata.Track = track
		item.Metadata.Album = album
		if duration := get(record, "Play Duration Milliseconds", "Milliseconds Played", "Play Duration In Milliseconds"); duration != "" {
			item.Metadata.Info.Duration, err = strconv.ParseInt(duration, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("invalid Apple Music duration")
			}
		}
		if err := validateImportedListen(item, true); err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, nil
}

func parseImport(data []byte, filename, service string) ([]listen, error) {
	return parseImportMatched(data, filename, service, nil)
}

func parseImportMatched(data []byte, filename, service string, match importArtistMatcher) ([]listen, error) {
	if len(data) > maxImportBytes {
		return nil, fmt.Errorf("import file must be at most 10 MB")
	}
	parse := parseSpotifyImport
	extension := ".json"
	if service == "applemusic" {
		parse = func(r io.Reader) ([]listen, error) { return parseAppleImportMatched(r, match) }
		extension = ".csv"
	} else if service != "spotify" {
		return nil, fmt.Errorf("unsupported import service")
	}
	if !strings.HasSuffix(strings.ToLower(filename), ".zip") {
		if !strings.HasSuffix(strings.ToLower(filename), extension) {
			return nil, fmt.Errorf("unsupported import file extension")
		}
		return parse(bytes.NewReader(data))
	}
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("invalid ZIP archive")
	}
	if len(archive.File) > maxImportFiles {
		return nil, fmt.Errorf("ZIP archive exceeds file limit")
	}
	var result []listen
	var total uint64
	for _, file := range archive.File {
		name := strings.ToLower(file.Name)
		if file.FileInfo().IsDir() || strings.HasPrefix(name, "__macosx/") || strings.HasPrefix(path.Base(name), "._") {
			continue
		}
		if !strings.HasSuffix(name, extension) {
			continue
		}
		if file.UncompressedSize64 > maxImportExpandedBytes-total {
			return nil, fmt.Errorf("import exceeds uncompressed size or listen limit")
		}
		total += file.UncompressedSize64
		reader, err := file.Open()
		if err != nil {
			return nil, fmt.Errorf("could not open ZIP history entry")
		}
		entry, err := io.ReadAll(io.LimitReader(reader, int64(file.UncompressedSize64)+1))
		reader.Close()
		if err != nil || uint64(len(entry)) != file.UncompressedSize64 {
			return nil, fmt.Errorf("invalid ZIP history entry size or checksum")
		}
		items, err := parse(bytes.NewReader(entry))
		if err != nil {
			return nil, err
		}
		if len(items) > maxImportListens-len(result) {
			return nil, fmt.Errorf("import exceeds listen limit")
		}
		result = append(result, items...)
	}
	if len(result) == 0 {
		return nil, fmt.Errorf("no supported listening history found in archive")
	}
	return result, nil
}

type importAttachment struct{ URL, Filename string }
type attachmentContextKey struct{}

// Match only against the linked account's cached Sonosphere history. A title
// alone, fuzzy text, or a different user's library is not reliable evidence.
func (a *application) importArtistMatcher(ctx context.Context, id string) importArtistMatcher {
	type key struct{ album, track string }
	cache := map[key]string{}
	return func(album, track string) (string, error) {
		k := key{strings.ToLower(strings.TrimSpace(album)), strings.ToLower(strings.TrimSpace(track))}
		if artist, ok := cache[k]; ok {
			return artist, nil
		}
		rows, err := a.store.db.QueryContext(ctx, `SELECT DISTINCT trim(l.artist) FROM listens l
			JOIN accounts a ON a.username=l.username WHERE a.discord_id=?
			AND lower(trim(l.album))=? AND lower(trim(l.track))=? AND trim(l.artist)<>'' LIMIT 3`, id, k.album, k.track)
		if err != nil {
			return "", fmt.Errorf("could not match Apple Music metadata")
		}
		defer rows.Close()
		artist := ""
		for rows.Next() {
			var candidate string
			if err := rows.Scan(&candidate); err != nil {
				return "", fmt.Errorf("could not match Apple Music metadata")
			}
			if artist != "" && !strings.EqualFold(artist, candidate) {
				return "", fmt.Errorf("ambiguous Apple Music album/track match; supply explicit artist names")
			}
			artist = candidate
		}
		if err := rows.Err(); err != nil {
			return "", fmt.Errorf("could not match Apple Music metadata")
		}
		if artist == "" {
			return "", fmt.Errorf("no exact Apple Music album/track match in your cached Sonosphere history; sync history or supply artist names")
		}
		cache[k] = artist
		return artist, nil
	}
}

func validImportAttachmentURL(u *url.URL) bool {
	return u != nil && u.Scheme == "https" && u.User == nil &&
		(u.Host == "cdn.discordapp.com" || u.Host == "media.discordapp.net") &&
		strings.HasPrefix(u.Path, "/attachments/") && u.Fragment == ""
}

func (a *application) importHistory(ctx context.Context, id, argument string) commandReply {
	options := strings.Fields(strings.ToLower(argument))
	if len(options) == 0 || len(options) > 2 {
		return commandReply{content: "Use spotify or applemusic, optionally followed by preview or replace; use manage or delete for stored imports."}
	}
	argument = options[0]
	mode := "append"
	if len(options) == 2 {
		mode = options[1]
		if (argument != "spotify" && argument != "applemusic") || (mode != "preview" && mode != "replace" && mode != "append") {
			return commandReply{content: "Upload options: spotify or applemusic, followed by append, preview or replace. Replace removes all your prior imports only after the new file validates."}
		}
	}
	if argument == "delete" {
		_, err := a.store.db.ExecContext(ctx, "DELETE FROM imported_listens WHERE owner=?", id)
		if err != nil {
			return storageFailure(err)
		}
		return commandReply{content: "Your imported history was deleted."}
	}
	if argument == "manage" {
		var count int
		var first, last int64
		if err := a.store.db.QueryRowContext(ctx, "SELECT COUNT(*),COALESCE(MIN(listened_at),0),COALESCE(MAX(listened_at),0) FROM imported_listens WHERE owner=?", id).Scan(&count, &first, &last); err != nil {
			return storageFailure(err)
		}
		rangeText := ""
		if count > 0 {
			rangeText = fmt.Sprintf(" Date range: %s to %s (UTC).", time.Unix(first, 0).UTC().Format(time.DateOnly), time.Unix(last, 0).UTC().Format(time.DateOnly))
		}
		return commandReply{content: fmt.Sprintf("%d imported listens stored.%s Linked accounts include imports in analytics with smart deduplication: Sonosphere plays take precedence when artist/track match within 30 seconds. Upload with options:spotify preview (or applemusic preview) to validate; replace replaces all your imports atomically; default append keeps existing imports. Use options:delete to remove all imports. Merge-mode selection and individual metadata editing are not available.", count, rangeText)}
	}
	if argument != "spotify" && argument != "applemusic" {
		return commandReply{content: "Choose spotify or applemusic and attach your history file; use manage to inspect or delete to remove imports."}
	}
	attachment, ok := ctx.Value(attachmentContextKey{}).(importAttachment)
	if !ok {
		return commandReply{content: "Attach your history JSON, CSV or ZIP file using the file option."}
	}
	u, err := url.Parse(attachment.URL)
	if err != nil || !validImportAttachmentURL(u) {
		return commandReply{content: "Only Discord-uploaded attachments are supported."}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, attachment.URL, nil)
	if err != nil {
		return commandReply{content: "Could not read attachment."}
	}
	client := *a.music.http
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 3 || !validImportAttachmentURL(req.URL) {
			return fmt.Errorf("unsupported attachment redirect")
		}
		return nil
	}
	resp, err := client.Do(req)
	if err != nil {
		return commandReply{content: "Could not download attachment."}
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return commandReply{content: "Discord could not serve that attachment."}
	}
	if resp.ContentLength > maxImportBytes {
		return commandReply{content: "Import file must be at most 10 MB."}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxImportBytes+1))
	if err != nil || len(data) > maxImportBytes {
		return commandReply{content: "Import file must be at most 10 MB."}
	}
	items, err := parseImportMatched(data, attachment.Filename, argument, a.importArtistMatcher(ctx, id))
	if err != nil {
		return commandReply{content: err.Error()}
	}
	if len(items) == 0 {
		return commandReply{content: "No eligible listening history found; existing imports were kept."}
	}
	if mode == "preview" {
		return commandReply{content: fmt.Sprintf("Validated %d eligible listens. Nothing was stored; existing listens may be duplicates. Upload with append to add or replace to replace all your imports.", len(items))}
	}
	tx, err := a.store.db.BeginTx(ctx, nil)
	if err != nil {
		return storageFailure(err)
	}
	defer tx.Rollback()
	if mode == "replace" {
		if _, err := tx.ExecContext(ctx, "DELETE FROM imported_listens WHERE owner=?", id); err != nil {
			return storageFailure(err)
		}
	}
	inserted := int64(0)
	statement, err := tx.PrepareContext(ctx, `INSERT OR IGNORE INTO imported_listens(owner,listened_at,artist,album,track,duration_ms) VALUES(?,?,?,?,?,?)`)
	if err != nil {
		return storageFailure(err)
	}
	defer statement.Close()
	for _, item := range items {
		result, err := statement.ExecContext(ctx, id, item.Timestamp, item.Metadata.Artist, item.Metadata.Album, item.Metadata.Track, item.Metadata.Info.Duration)
		if err != nil {
			return storageFailure(err)
		}
		n, err := result.RowsAffected()
		if err != nil {
			return storageFailure(err)
		}
		inserted += n
	}
	if err = tx.Commit(); err != nil {
		return storageFailure(err)
	}
	return commandReply{content: fmt.Sprintf("Stored %d new imported listens locally; duplicates and Spotify plays under 30 seconds were skipped. Nothing was scrobbled to Sonosphere. Imports are included in analytics; matching Sonosphere plays take precedence.", inserted)}
}
