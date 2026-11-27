package application

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const historyBrowsePageSize = 10
const historyBrowsePrefix = "\x1ehistory-browse:"

// serializeHistoryBrowseArgument is the slash/text adapter contract. Pass the
// untouched artist/search text as query, a parsePeriod-compatible period, and a
// one-based page (zero means the default first page). The versioned envelope is
// URL query encoding after a reserved prefix; user text is never split on spaces,
// pipes, or words such as "page". Unwrapped legacy arguments remain supported:
// recent/search interpret them as query text, top commands as the period.
func serializeHistoryBrowseArgument(query, period string, page int) string {
	return historyBrowsePrefix + url.Values{
		"v": {"1"}, "query": {query}, "period": {period}, "page": {strconv.Itoa(page)},
	}.Encode()
}

type historyBrowseOptions struct {
	query, period string
	page          int64
}

func parseHistoryBrowseArgument(command, argument string) (historyBrowseOptions, error) {
	options := historyBrowseOptions{page: 1}
	if !strings.HasPrefix(argument, historyBrowsePrefix) {
		if command == "recent" || command == "search" {
			options.query = argument
		} else {
			options.period = argument
		}
		return options, nil
	}
	values, err := url.ParseQuery(strings.TrimPrefix(argument, historyBrowsePrefix))
	if err != nil || values.Get("v") != "1" {
		return options, fmt.Errorf("Invalid history browse arguments.")
	}
	for key, entries := range values {
		if len(entries) != 1 || (key != "v" && key != "query" && key != "period" && key != "page") {
			return options, fmt.Errorf("Invalid history browse arguments.")
		}
	}
	options.query, options.period = values.Get("query"), values.Get("period")
	if page := values.Get("page"); page != "" && page != "0" {
		options.page, err = strconv.ParseInt(page, 10, 64)
		if err != nil || options.page < 1 || options.page > (1<<63-1)/historyBrowsePageSize {
			return options, fmt.Errorf("Page must be a positive whole number within range.")
		}
	}
	return options, nil
}

// historyBrowse reads a real SQL page from the entire effective history. Count
// and rows share a transaction, so concurrent syncs cannot change page totals
// halfway through a response. Each invocation is a fresh view of cached history.
func (a *application) historyBrowse(ctx context.Context, username, command, argument string) commandReply {
	switch command {
	case "recent", "search", "topartists", "topalbums", "toptracks":
	default:
		return commandReply{content: "Unknown history browse command."}
	}
	options, err := parseHistoryBrowseArgument(command, argument)
	if err != nil {
		return commandReply{content: err.Error()}
	}
	period, err := parsePeriod(options.period, time.Now())
	if err != nil {
		return commandReply{content: err.Error()}
	}
	query, order, args := historyBrowseSQL(username, command, options, period)
	tx, err := a.store.db.BeginTx(ctx, nil)
	if err != nil {
		return storageFailure(err)
	}
	defer tx.Rollback()
	var total int64
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM ("+query+")", args...).Scan(&total); err != nil {
		return storageFailure(err)
	}
	offset := (options.page - 1) * historyBrowsePageSize
	pageArgs := append(append([]any(nil), args...), historyBrowsePageSize, offset)
	rows, err := tx.QueryContext(ctx, query+" ORDER BY "+order+" LIMIT ? OFFSET ?", pageArgs...)
	if err != nil {
		return storageFailure(err)
	}
	var lines []string
	for rows.Next() {
		var artist, title string
		var value int64
		if err = rows.Scan(&artist, &title, &value); err != nil {
			break
		}
		name := historyBrowseText(artist, 65)
		if command != "topartists" {
			name += " — " + historyBrowseText(title, 85)
		}
		detail := fmt.Sprintf("**%d** plays", value)
		if command == "recent" || command == "search" {
			detail = fmt.Sprintf("<t:%d:R>", value)
		}
		lines = append(lines, fmt.Sprintf("**%d.** %s • %s", offset+int64(len(lines))+1, name, detail))
	}
	if err == nil {
		err = rows.Err()
	}
	closeErr := rows.Close()
	if err != nil {
		return storageFailure(err)
	}
	if closeErr != nil {
		return storageFailure(closeErr)
	}
	if err := tx.Commit(); err != nil {
		return storageFailure(err)
	}
	pages := total / historyBrowsePageSize
	if total%historyBrowsePageSize != 0 {
		pages++
	}
	if pages == 0 {
		pages = 1
	}
	description := strings.Join(lines, "\n")
	if len(lines) == 0 {
		description = "No matching listens on this page."
	}
	description += fmt.Sprintf("\n\nPage %d of %d • %d results", options.page, pages, total)
	return analyticsEmbed(command+" • "+historyBrowseText(username, 90)+" • "+period.label, description)
}

func historyBrowseSQL(username, command string, options historyBrowseOptions, period timeRange) (string, string, []any) {
	where := " FROM effective_listens WHERE username=? AND listened_at>=? AND listened_at<?"
	args := []any{username, period.from, period.to}
	if command == "recent" || command == "search" {
		if options.query != "" {
			where += " AND (instr(lower(artist),lower(?))>0"
			args = append(args, options.query)
			if command == "search" {
				where += " OR instr(lower(album),lower(?))>0 OR instr(lower(track),lower(?))>0"
				args = append(args, options.query, options.query)
			}
			where += ")"
		}
		return "SELECT artist,track,listened_at" + where, "listened_at DESC,artist,track,album,duration_ms", args
	}
	kind := map[string]string{"topartists": "artist", "topalbums": "album", "toptracks": "track"}[command]
	group, title := "artist", "''"
	if kind != "artist" {
		group, title = "artist,"+kind, kind
	}
	query := "SELECT artist," + title + ",COUNT(*) AS plays" + where + " AND " + kind + "<>'' GROUP BY " + group
	return query, "plays DESC," + group, args
}

// Discord limits text in UTF-16 units; truncating runes alone can exceed those
// limits for emoji-heavy metadata. Ten bounded rows fit below 4096 units.
func historyBrowseText(value string, limit int) string {
	value = embedText(value)
	units := 0
	for index, r := range value {
		size := 1
		if r > 0xffff {
			size = 2
		}
		if units+size > limit {
			return value[:index] + "…"
		}
		units += size
	}
	return value
}
