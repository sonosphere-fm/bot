package application

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

type entityKind string

const (
	entityArtist entityKind = "artist"
	entityAlbum  entityKind = "album"
	entityTrack  entityKind = "track"
)

// entityRequest is also the native-option integration contract. Kind must be
// artist, album or track; Artist qualifies album/track Name. Empty Name means
// the current/recent API track, not the most recent cached scrobble.
type entityRequest struct {
	Kind   entityKind
	Artist string
	Name   string
	Period string
	Random bool
}

type entitySelection struct {
	kind   entityKind
	artist string
	name   string
	period timeRange
}

type entityInputError string

func (e entityInputError) Error() string { return string(e) }

func entityFailure(err error) commandReply {
	var input entityInputError
	if errors.As(err, &input) {
		return commandReply{content: input.Error()}
	}
	return storageFailure(err)
}

func entityCommandKind(command string) entityKind {
	switch {
	case strings.HasPrefix(command, "album"):
		return entityAlbum
	case strings.HasPrefix(command, "track"):
		return entityTrack
	default:
		return entityArtist
	}
}

// Text contract: Artist [| period] for artists; Artist | Entity [| period]
// for albums/tracks. A bare title is accepted only when artist-unambiguous.
// A bare title | period is supported; use typed options for literal pipe names.
func parseEntityRequest(kind entityKind, argument string) (entityRequest, error) {
	req := entityRequest{Kind: kind}
	if kind != entityArtist && !strings.Contains(argument, "|") {
		if artist, title, ok := splitEntityPair(argument); ok {
			req.Artist, req.Name = artist, title
			return req, nil
		}
	}
	parts := strings.Split(argument, "|")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	if kind == entityArtist {
		if len(parts) > 2 {
			return req, entityInputError("Use Artist | period.")
		}
		req.Name = parts[0]
		if len(parts) == 2 {
			req.Period = parts[1]
		}
	} else {
		switch len(parts) {
		case 1:
			req.Name = parts[0]
		case 2:
			if _, err := parsePeriod(parts[1], time.Now()); err == nil && parts[1] != "" {
				req.Name, req.Period = parts[0], parts[1]
			} else {
				req.Artist, req.Name = parts[0], parts[1]
				if req.Artist == "" || req.Name == "" {
					return req, entityInputError("Use Artist | Entity | period, with a nonempty artist and entity.")
				}
			}
		case 3:
			req.Artist, req.Name, req.Period = parts[0], parts[1], parts[2]
			if req.Artist == "" || req.Name == "" {
				return req, entityInputError("Use Artist | Entity | period, with a nonempty artist and entity.")
			}
		default:
			return req, entityInputError("Use Artist | Entity | period.")
		}
	}
	req.Random = strings.EqualFold(req.Name, "random") && req.Artist == ""
	return req, nil
}

func (a *application) selectEntity(ctx context.Context, username string, req entityRequest) (entitySelection, error) {
	s := entitySelection{kind: req.Kind, artist: strings.TrimSpace(req.Artist), name: strings.TrimSpace(req.Name)}
	if req.Kind != entityArtist && req.Kind != entityAlbum && req.Kind != entityTrack {
		return s, entityInputError("Choose artist, album or track.")
	}
	period, err := parsePeriod(req.Period, time.Now())
	if err != nil {
		return s, entityInputError(err.Error())
	}
	s.period = period
	if req.Random {
		return a.randomEntity(ctx, username, s)
	}
	if s.name == "" {
		return a.currentEntity(ctx, username, s)
	}
	if s.kind == entityArtist {
		s.artist = s.name
		return s, nil
	}
	if s.artist != "" {
		return s, nil
	}
	// Resolve across the entire cache, so a period change cannot silently switch
	// which artist owns an unqualified title.
	rows, err := a.store.db.QueryContext(ctx, `SELECT artist FROM effective_listens WHERE username=? AND lower(`+string(s.kind)+`)=lower(?) GROUP BY lower(artist) ORDER BY lower(artist) LIMIT 2`, username, s.name)
	if err != nil {
		return s, err
	}
	var artists []string
	for rows.Next() {
		var artist string
		if err := rows.Scan(&artist); err != nil {
			return s, err
		}
		artists = append(artists, artist)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return s, err
	}
	rows.Close()
	if len(artists) == 0 {
		if a.music == nil {
			return s, entityInputError("No matching entity in cached history.")
		}
		artist, title, err := a.searchEntity(ctx, s.kind, s.name)
		if err != nil {
			return s, entityInputError("No matching entity in cached history or Sonosphere search.")
		}
		s.artist, s.name = artist, title
		return s, nil
	}
	if len(artists) > 1 {
		return s, entityInputError("That title matches multiple artists. Use Artist | Entity | period (period is optional).")
	}
	s.artist = artists[0]
	return s, nil
}

func (a *application) currentEntity(ctx context.Context, username string, s entitySelection) (entitySelection, error) {
	if a.music == nil {
		return s, entityInputError("Provide an entity name; current-track lookup is unavailable.")
	}
	tracks, err := a.music.recent(ctx, username)
	if err != nil {
		return s, entityInputError("Could not look up your current track. Provide an entity name or try again.")
	}
	if len(tracks) == 0 {
		return s, entityInputError("No current or recent track is available. Provide an entity name.")
	}
	t := tracks[0]
	if s.artist != "" && !strings.EqualFold(s.artist, t.Artist.Name) {
		return s, entityInputError("Provide an entity name for the selected artist.")
	}
	s.artist = t.Artist.Name
	s.name = map[entityKind]string{entityArtist: t.Artist.Name, entityAlbum: t.Album.Name, entityTrack: t.Name}[s.kind]
	if strings.TrimSpace(s.name) == "" || strings.TrimSpace(s.artist) == "" {
		return s, entityInputError("Your current track has no matching entity metadata. Provide an entity name.")
	}
	return s, nil
}

func (a *application) randomEntity(ctx context.Context, username string, s entitySelection) (entitySelection, error) {
	field := string(s.kind)
	err := a.store.db.QueryRowContext(ctx, `SELECT artist,`+field+` FROM effective_listens WHERE username=? AND listened_at>=? AND listened_at<? AND `+field+`<>'' GROUP BY lower(artist),lower(`+field+`) ORDER BY random() LIMIT 1`, username, s.period.from, s.period.to).Scan(&s.artist, &s.name)
	if errors.Is(err, sql.ErrNoRows) {
		return s, entityInputError("No matching entity in cached history for that period.")
	}
	return s, err
}

func (s entitySelection) predicate(username string) (string, []any) {
	query := `username=? AND listened_at>=? AND listened_at<? AND lower(artist)=lower(?)`
	args := []any{username, s.period.from, s.period.to, s.artist}
	if s.kind != entityArtist {
		query += ` AND lower(` + string(s.kind) + `)=lower(?)`
		args = append(args, s.name)
	}
	return query, args
}

func (s entitySelection) title() string {
	name := s.name
	if s.kind != entityArtist {
		name = s.artist + " — " + s.name
	}
	return shortText(name, 180) + " • " + s.period.label
}

// entityHistoryResolved replaces analytics.go's entityHistory body. For generic
// discoverydate/lastlistened, a bare name means artist; a qualified pair must
// uniquely identify either an album or a track. Native options should call
// libraryEntityRequest directly with an explicit Kind instead.
func (a *application) entityHistoryResolved(ctx context.Context, username, command, argument string) commandReply {
	kind := entityCommandKind(command)
	if (command == "discoverydate" || command == "lastlistened") && strings.Contains(argument, "|") {
		parts := strings.Split(argument, "|")
		_, periodErr := parsePeriod(strings.TrimSpace(parts[1]), time.Now())
		if len(parts) == 3 || periodErr != nil {
			return a.qualifiedEntityHistory(ctx, username, argument)
		}
	}
	return a.libraryEntity(ctx, username, string(kind), argument)
}

func (a *application) qualifiedEntityHistory(ctx context.Context, username, argument string) commandReply {
	var matches []entityRequest
	for _, kind := range []entityKind{entityAlbum, entityTrack} {
		req, err := parseEntityRequest(kind, argument)
		if err != nil {
			return entityFailure(err)
		}
		var count int
		err = a.store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM effective_listens WHERE username=? AND lower(artist)=lower(?) AND lower(`+string(kind)+`)=lower(?)`, username, req.Artist, req.Name).Scan(&count)
		if err != nil {
			return storageFailure(err)
		}
		if count > 0 {
			matches = append(matches, req)
		}
	}
	if len(matches) != 1 {
		return commandReply{content: "No unique album or track match. Choose an explicit entity kind with the native options, or use albumplays/trackplays with Artist | Entity | period."}
	}
	return a.libraryEntityRequest(ctx, username, "", matches[0])
}

func (a *application) entitySummary(ctx context.Context, username string, s entitySelection) commandReply {
	where, args := s.predicate(username)
	var count, duration, first, last int64
	err := a.store.db.QueryRowContext(ctx, `SELECT COUNT(*),COALESCE(SUM(duration_ms),0),COALESCE(MIN(listened_at),0),COALESCE(MAX(listened_at),0) FROM effective_listens WHERE `+where, args...).Scan(&count, &duration, &first, &last)
	if err != nil {
		return storageFailure(err)
	}
	if count == 0 {
		return commandReply{content: "No matching listens in cached history for that entity and period."}
	}
	return analyticsEmbed(s.title(), fmt.Sprintf("**%d cached plays** • %.1f hours known duration\nEarliest cached listen in period <t:%d:f>\nLatest cached listen in period <t:%d:f>", count, float64(duration)/3600000, first, last))
}
