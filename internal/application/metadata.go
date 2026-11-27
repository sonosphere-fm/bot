package application

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
)

const metadataArtistLimit = 15
const metadataCacheTTL = 7 * 24 * time.Hour
const metadataUserAgent = "SonoBot/1.0 (https://sonosphere.fm)"

// Separate freshness markers let genre requests avoid MusicBrainz entirely, and
// let a failed country lookup be retried without discarding successful tags.
type artistMetadata struct {
	Tags      []string  `json:"tags"`
	MBID      string    `json:"mbid"`
	Country   string    `json:"country"`
	TagsAt    time.Time `json:"tags_at"`
	CountryAt time.Time `json:"country_at"`
}

// All clients share one gate. Holding it through the request prevents queued
// callers or slow transports from producing bursts of actual request starts.
type metadataRateGate struct {
	token chan struct{}
	next  time.Time
}

func newMetadataRateGate() *metadataRateGate {
	return &metadataRateGate{token: make(chan struct{}, 1)}
}

var musicBrainzMetadataGate = newMetadataRateGate()

func (g *metadataRateGate) run(ctx context.Context, call func() (time.Duration, error)) error {
	select {
	case g.token <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-g.token }()
	timer := time.NewTimer(time.Until(g.next))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	delay, err := call()
	// Space from completion as well, so transport scheduling cannot shorten
	// the interval between real outbound requests.
	g.next = time.Now().Add(max(time.Second, delay))
	return err
}

func (l *sonosphere) metadataCountry(ctx context.Context, mbid string) (string, error) {
	id, err := uuid.Parse(mbid)
	if err != nil || id == uuid.Nil {
		return "", fmt.Errorf("no valid MusicBrainz artist ID available")
	}
	var result struct {
		ID      string `json:"id"`
		Country string `json:"country"`
	}
	err = musicBrainzMetadataGate.run(ctx, func() (time.Duration, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet,
			"https://musicbrainz.org/ws/2/artist/"+id.String()+"?fmt=json", nil)
		if err != nil {
			return 0, fmt.Errorf("invalid MusicBrainz request")
		}
		req.Header.Set("User-Agent", metadataUserAgent)
		req.Header.Set("Accept", "application/json")
		resp, err := l.http.Do(req)
		if err != nil {
			return 0, fmt.Errorf("MusicBrainz request failed")
		}
		defer resp.Body.Close()
		if resp.StatusCode == 429 || resp.StatusCode == 503 {
			delay := 30 * time.Second
			if seconds, err := time.ParseDuration(resp.Header.Get("Retry-After") + "s"); err == nil && seconds > delay {
				delay = min(seconds, 5*time.Minute)
			}
			return delay, fmt.Errorf("MusicBrainz is temporarily rate-limiting requests")
		}
		if resp.StatusCode != http.StatusOK {
			return 0, fmt.Errorf("MusicBrainz returned HTTP %d", resp.StatusCode)
		}
		return 0, json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&result)
	})
	if err != nil {
		return "", err
	}
	if !strings.EqualFold(result.ID, id.String()) {
		return "", fmt.Errorf("MusicBrainz returned a different artist ID")
	}
	country := strings.ToUpper(strings.TrimSpace(result.Country))
	if country != "" && (len(country) != 2 || strings.Trim(country, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") != "") {
		return "", fmt.Errorf("MusicBrainz returned an invalid country code")
	}
	return country, nil
}

func (a *application) loadArtistMetadata(ctx context.Context, artist string, country bool) (artistMetadata, error) {
	key := strings.ToLower(strings.TrimSpace(artist))
	var data artistMetadata
	_ = json.Unmarshal([]byte(a.store.preference(ctx, "metadata:artist", key)), &data)
	if data.TagsAt.IsZero() || time.Since(data.TagsAt) >= metadataCacheTTL {
		var response struct {
			Error  int `json:"error"`
			Artist *struct {
				MBID string `json:"mbid"`
				Tags struct {
					Tag []struct {
						Name string `json:"name"`
					} `json:"tag"`
				} `json:"tags"`
			} `json:"artist"`
		}
		requestCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		err := a.music.readParameters(requestCtx, "artist.getInfo", url.Values{"artist": {artist}}, &response)
		cancel()
		if err != nil || response.Error != 0 || response.Artist == nil {
			return data, fmt.Errorf("Sonosphere artist metadata unavailable")
		}
		if data.MBID != response.Artist.MBID {
			data.Country, data.CountryAt = "", time.Time{}
		}
		data.MBID, data.Tags = response.Artist.MBID, nil
		seen := make(map[string]bool)
		for _, tag := range response.Artist.Tags.Tag {
			name := strings.ToLower(strings.TrimSpace(tag.Name))
			if name != "" && !seen[name] {
				data.Tags = append(data.Tags, shortText(name, 80))
				seen[name] = true
			}
			if len(data.Tags) == 10 {
				break
			}
		}
		data.TagsAt = time.Now()
		if err := a.saveArtistMetadata(ctx, key, data); err != nil {
			return data, err
		}
	}
	if country && data.MBID != "" && (data.CountryAt.IsZero() || time.Since(data.CountryAt) >= metadataCacheTTL) {
		requestCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		value, err := a.music.metadataCountry(requestCtx, data.MBID)
		cancel()
		if err != nil {
			return data, err
		}
		data.Country, data.CountryAt = value, time.Now()
		return data, a.saveArtistMetadata(ctx, key, data)
	}
	return data, nil
}

func (a *application) saveArtistMetadata(ctx context.Context, key string, data artistMetadata) error {
	encoded, err := json.Marshal(data)
	if err != nil {
		return err
	}
	return a.store.setPreference(ctx, "metadata:artist", key, string(encoded))
}

func (a *application) metadataCommand(ctx context.Context, username, command, argument string) commandReply {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	switch command {
	case "genre", "country":
		return a.metadataArtistReply(ctx, username, command, strings.TrimSpace(argument))
	case "topgenres", "topcountries":
		return a.metadataTopReply(ctx, username, command, argument)
	default:
		return commandReply{content: "Unknown metadata command."}
	}
}

func (a *application) metadataArtistReply(ctx context.Context, username, command, artist string) commandReply {
	if artist == "" {
		err := a.store.db.QueryRowContext(ctx, `SELECT artist FROM effective_listens
			WHERE username=? AND trim(artist)<>'' ORDER BY listened_at DESC,artist LIMIT 1`, username).Scan(&artist)
		if err == sql.ErrNoRows {
			return commandReply{content: "Specify an artist, or run /update to cache your listening history first."}
		}
		if err != nil {
			return storageFailure(err)
		}
	}
	data, err := a.loadArtistMetadata(ctx, artist, command == "country")
	if err != nil {
		return commandReply{content: "Artist metadata unavailable: " + err.Error()}
	}
	if command == "genre" {
		text := "No tags available."
		if len(data.Tags) > 0 {
			text = strings.Join(data.Tags, ", ")
		}
		return analyticsEmbed(shortText(artist+" — tags", 200), text+"\n\nSource: Sonosphere artist.getInfo tags (not Spotify genres).")
	}
	text := "Country unknown; no country reported by MusicBrainz."
	if data.MBID == "" {
		text = "Country unknown; Sonosphere supplied no MusicBrainz artist ID."
	} else if data.Country != "" {
		text = "Country: " + data.Country + " (ISO country code)."
	}
	return analyticsEmbed(shortText(artist+" — country", 200), text+"\n\nSource: MusicBrainz artist country via Sonosphere MBID; not listener nationality.")
}

func (a *application) metadataTopReply(ctx context.Context, username, command, argument string) commandReply {
	period, err := parsePeriod(argument, time.Now())
	if err != nil {
		return commandReply{content: err.Error()}
	}
	rows, err := a.store.db.QueryContext(ctx, `SELECT MIN(artist),COUNT(*) n FROM effective_listens
		WHERE username=? AND trim(artist)<>'' AND listened_at>=? AND listened_at<?
		GROUP BY lower(trim(artist)) ORDER BY n DESC,MIN(artist) LIMIT ?`, username, period.from, period.to, metadataArtistLimit)
	if err != nil {
		return storageFailure(err)
	}
	type entry struct {
		artist string
		plays  int
	}
	var artists []entry
	for rows.Next() {
		var item entry
		if err = rows.Scan(&item.artist, &item.plays); err != nil {
			break
		}
		artists = append(artists, item)
	}
	rowErr := rows.Err()
	rows.Close() // Release the store's single connection before cache lookups.
	if err != nil || rowErr != nil {
		return commandReply{content: "Could not read cached artists."}
	}
	if len(artists) == 0 {
		return commandReply{content: "No cached artists for that period. Run /update first."}
	}
	scores := make(map[string]int)
	covered := 0
	for _, item := range artists {
		if ctx.Err() != nil {
			break
		}
		data, err := a.loadArtistMetadata(ctx, item.artist, command == "topcountries")
		if err != nil {
			continue
		}
		labels := data.Tags
		if command == "topcountries" {
			labels = nil
			if data.Country != "" {
				labels = []string{data.Country}
			}
		}
		if len(labels) > 0 {
			covered++
		}
		for _, label := range labels {
			scores[label] += item.plays
		}
	}
	labels := make([]string, 0, len(scores))
	for label := range scores {
		labels = append(labels, label)
	}
	sort.Slice(labels, func(i, j int) bool {
		if scores[labels[i]] == scores[labels[j]] {
			return labels[i] < labels[j]
		}
		return scores[labels[i]] > scores[labels[j]]
	})
	var lines []string
	for i, label := range labels[:min(10, len(labels))] {
		lines = append(lines, fmt.Sprintf("%d. %s — %d plays", i+1, label, scores[label]))
	}
	if len(lines) == 0 {
		lines = append(lines, "No metadata available for these artists.")
	}
	source := "Sonosphere artist.getInfo tags (not Spotify genres). Each play counts toward every artist tag; totals overlap."
	if command == "topcountries" {
		source = "MusicBrainz artist country (ISO codes) via Sonosphere MBIDs. Unknown countries are excluded."
	}
	lines = append(lines, fmt.Sprintf("\nCoverage: %d/%d sampled artists; limited to the top %d cached artists. Missing, failed or unfinished lookups are excluded.", covered, len(artists), metadataArtistLimit), "Source: "+source)
	return analyticsEmbed(shortText(username+" — "+command+" • "+period.label, 200), strings.Join(lines, "\n"))
}
