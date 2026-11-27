package application

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
)

func browseTestApp(t *testing.T) *application {
	t.Helper()
	return testApp(t, func(http.ResponseWriter, *http.Request) { t.Error("unexpected network request") })
}

func browseDescription(t *testing.T, reply commandReply) string {
	t.Helper()
	if len(reply.embeds) != 1 {
		t.Fatalf("expected browse embed: %+v", reply)
	}
	return reply.embeds[0].Description
}

func TestHistoryBrowseRecentAndSearchRealPages(t *testing.T) {
	app := browseTestApp(t)
	items := historyFixture(43)
	for i := range items {
		items[i].Metadata.Track = fmt.Sprintf("Needle %02d", i)
		items[i].Metadata.Artist = "Artist | page 9"
		items[i].Metadata.Album = "AlbumMatch"
	}
	if err := app.store.saveListens(context.Background(), "cat", items); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"recent", "search"} {
		for _, page := range []int{1, 2, 4, 5, 6} {
			argument := serializeHistoryBrowseArgument("Artist | page 9", "alltime", page)
			description := browseDescription(t, app.historyBrowse(context.Background(), "cat", command, argument))
			if !strings.Contains(description, fmt.Sprintf("Page %d of 5 • 43 results", page)) {
				t.Fatalf("%s page %d: %s", command, page, description)
			}
			if page <= 5 {
				want := fmt.Sprintf("Needle %02d", 42-(page-1)*10)
				if !strings.Contains(description, want) {
					t.Fatalf("later-page row %s missing: %s", want, description)
				}
			} else if !strings.Contains(description, "No matching listens") {
				t.Fatalf("empty page: %s", description)
			}
		}
	}
	for _, query := range []string{"Needle", "AlbumMatch"} {
		got := browseDescription(t, app.historyBrowse(context.Background(), "cat", "search", serializeHistoryBrowseArgument(query, "", 4)))
		if !strings.Contains(got, "43 results") || !strings.Contains(got, "Needle 12") {
			t.Fatal(got)
		}
		got = browseDescription(t, app.historyBrowse(context.Background(), "cat", "recent", query))
		if !strings.Contains(got, "0 results") {
			t.Fatalf("recent must filter artists only: %s", got)
		}
	}
}

func TestHistoryBrowseTopRealPagesAndGrouping(t *testing.T) {
	app := browseTestApp(t)
	var items []listen
	for artist := 0; artist < 37; artist++ {
		for play := 0; play < 2; play++ {
			item := listen{Timestamp: int64(1000 + artist*10 + play)}
			item.Metadata.Artist = fmt.Sprintf("Artist %02d", artist)
			item.Metadata.Album, item.Metadata.Track = "Same title", "Same title"
			items = append(items, item)
		}
	}
	// A second title from the same artist must stay a distinct album/track.
	other := listen{Timestamp: 2000}
	other.Metadata.Artist, other.Metadata.Album, other.Metadata.Track = "Artist 36", "Other title", "Other title"
	items = append(items, other)
	if err := app.store.saveListens(context.Background(), "cat", items); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"topartists", "topalbums", "toptracks"} {
		first := browseDescription(t, app.historyBrowse(context.Background(), "cat", command, "alltime"))
		last := browseDescription(t, app.historyBrowse(context.Background(), "cat", command, serializeHistoryBrowseArgument("", "alltime", 4)))
		if command == "topartists" {
			if !strings.Contains(first, "**1.** Artist 36 • **3** plays") || !strings.Contains(last, "37 results") {
				t.Fatalf("artist grouping: %s / %s", first, last)
			}
		} else if !strings.Contains(last, "Artist 36 — Other title • **1** plays") || !strings.Contains(last, "38 results") {
			t.Fatalf("title grouping: %s", last)
		}
		if !strings.Contains(last, "**31.** Artist") {
			t.Fatalf("missing absolute rank: %s", last)
		}
		empty := browseDescription(t, app.historyBrowse(context.Background(), "cat", command, serializeHistoryBrowseArgument("", "", 5)))
		if !strings.Contains(empty, "No matching listens on this page.") {
			t.Fatal(empty)
		}
	}
}

func TestHistoryBrowseRecentTimestampTies(t *testing.T) {
	app := browseTestApp(t)
	items := historyFixture(25)
	for i := range items {
		items[i].Timestamp = 1000
		items[i].Metadata.Track = fmt.Sprintf("Tied %02d", i)
	}
	if err := app.store.saveListens(context.Background(), "cat", items); err != nil {
		t.Fatal(err)
	}
	for attempt := 0; attempt < 2; attempt++ {
		got := browseDescription(t, app.historyBrowse(context.Background(), "cat", "recent", serializeHistoryBrowseArgument("", "", 2)))
		if !strings.Contains(got, "**11.** Artist — Tied 10") || !strings.Contains(got, "**20.** Artist — Tied 19") || strings.Contains(got, "Tied 09") || strings.Contains(got, "Tied 20") {
			t.Fatalf("unstable timestamp tie ordering: %s", got)
		}
	}
}

func TestHistoryBrowsePeriodsAndEffectiveListens(t *testing.T) {
	app := browseTestApp(t)
	ctx := context.Background()
	if err := app.store.link(ctx, "1", "cat"); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2024, 2, 1, 0, 0, 0, 0, time.UTC).Unix()
	end := time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC).Unix()
	for _, timestamp := range []int64{start - 1, start, end - 1, end} {
		if _, err := app.store.db.Exec("INSERT INTO imported_listens VALUES(?,?,?,?,?,?)", "1", timestamp, "Imported", "Album", "Track", 100000); err != nil {
			t.Fatal(err)
		}
	}
	for _, command := range []string{"recent", "search", "topartists", "topalbums", "toptracks"} {
		got := browseDescription(t, app.historyBrowse(ctx, "cat", command, serializeHistoryBrowseArgument("", "2024-02", 1)))
		if !strings.Contains(got, "Imported") {
			t.Fatalf("effective imports missing: %s", got)
		}
		if command == "recent" || command == "search" {
			if !strings.Contains(got, "2 results") {
				t.Fatal(got)
			}
		} else if !strings.Contains(got, "**2** plays") {
			t.Fatal(got)
		}
	}
}

func TestHistoryBrowseArgumentContract(t *testing.T) {
	query := "Björk | page=9 & period=weekly + 日本語"
	argument := serializeHistoryBrowseArgument(query, "Mar 2020", 3)
	options, err := parseHistoryBrowseArgument("search", argument)
	if err != nil || options.query != query || options.period != "Mar 2020" || options.page != 3 {
		t.Fatalf("round trip: %+v %v", options, err)
	}
	for _, command := range []string{"recent", "search"} {
		options, err := parseHistoryBrowseArgument(command, query)
		if err != nil || options.query != query || options.page != 1 {
			t.Fatalf("legacy text: %+v %v", options, err)
		}
	}
	for _, page := range []string{"-1", "1.5", "no", "922337203685477581", "999999999999999999999"} {
		if _, err := parseHistoryBrowseArgument("recent", historyBrowsePrefix+"v=1&page="+page); err == nil {
			t.Errorf("invalid page accepted: %s", page)
		}
	}
	for _, suffix := range []string{"v=2", "v=1&page=1&page=2", "v=1&unknown=x", "v=1&query=%zz"} {
		if _, err := parseHistoryBrowseArgument("search", historyBrowsePrefix+suffix); err == nil {
			t.Errorf("invalid envelope accepted: %s", suffix)
		}
	}
	options, err = parseHistoryBrowseArgument("recent", serializeHistoryBrowseArgument("", "", 0))
	if err != nil || options.page != 1 {
		t.Fatal(options, err)
	}
}

func TestHistoryBrowseBoundsEmptyAndErrors(t *testing.T) {
	app := browseTestApp(t)
	ctx := context.Background()
	for _, command := range []string{"recent", "search", "topartists", "topalbums", "toptracks"} {
		got := browseDescription(t, app.historyBrowse(ctx, "cat", command, ""))
		if !strings.Contains(got, "Page 1 of 1 • 0 results") || !strings.Contains(got, "No matching") {
			t.Fatal(got)
		}
	}
	items := historyFixture(20)
	for i := range items {
		items[i].Metadata.Artist = strings.Repeat("🎵", 500)
		items[i].Metadata.Track = strings.Repeat("🎶", 500)
	}
	if err := app.store.saveListens(ctx, "cat", items); err != nil {
		t.Fatal(err)
	}
	reply := app.historyBrowse(ctx, strings.Repeat("🎵", 200), "recent", "")
	if len(utf16.Encode([]rune(reply.embeds[0].Title))) > 256 {
		t.Fatal("title exceeds Discord bound")
	}
	got := browseDescription(t, app.historyBrowse(ctx, "cat", "recent", ""))
	if len(utf16.Encode([]rune(got))) > 4096 || strings.Count(got, "plays") != 0 {
		t.Fatalf("invalid recent embed length: %d", len(got))
	}
	if reply := app.historyBrowse(ctx, "cat", "topartists", "bad period"); len(reply.embeds) != 0 || reply.content == "" {
		t.Fatal("invalid period was ignored")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if reply := app.historyBrowse(cancelled, "cat", "recent", ""); len(reply.embeds) != 0 || reply.content == "" {
		t.Fatal("cancelled SQL was ignored")
	}
	if err := app.store.db.Close(); err != nil {
		t.Fatal(err)
	}
	if reply := app.historyBrowse(ctx, "cat", "topartists", ""); len(reply.embeds) != 0 || reply.content == "" {
		t.Fatal("SQL failure was ignored")
	}
}
