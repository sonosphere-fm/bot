package application

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

type affinityVector map[string]float64

type affinityMatch struct {
	username string
	score    float64
	shared   int
}

// Artist play counts are L2-normalized by cosine similarity, so library volume
// alone cannot improve a match. Nonshared artists contribute to both norms.
func affinitySimilarity(left, right affinityVector) (float64, int) {
	var dot, leftNorm, rightNorm float64
	shared := 0
	for artist, count := range left {
		leftNorm += count * count
		if other := right[artist]; other > 0 {
			dot += count * other
			shared++
		}
	}
	for _, count := range right {
		rightNorm += count * count
	}
	if leftNorm == 0 || rightNorm == 0 {
		return 0, 0
	}
	return math.Min(1, dot/math.Sqrt(leftNorm*rightNorm)), shared
}

func (s *accountStore) affinityArtists(ctx context.Context, username string, since, until int64) (affinityVector, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT artist,COUNT(*) FROM effective_listens
		WHERE lower(username)=lower(?) AND listened_at>=? AND listened_at<=?
		GROUP BY artist`, username, since, until)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	artists := affinityVector{}
	for rows.Next() {
		var artist string
		var count float64
		if err := rows.Scan(&artist, &count); err != nil {
			return nil, err
		}
		artist = strings.ToLower(strings.Join(strings.Fields(artist), " "))
		if artist != "" {
			artists[artist] += count
		}
	}
	return artists, rows.Err()
}

func (a *application) affinity(ctx context.Context, username, argument string) commandReply {
	caller, _ := ctx.Value(commandContextKey{}).(commandContext)
	if caller.guild == "" {
		return commandReply{content: "Server affinity is only available in a server."}
	}
	period := strings.ToLower(strings.TrimSpace(argument))
	if period == "" {
		period = "recent"
	}
	if period != "recent" && period != "alltime" {
		return commandReply{content: "Use recent (last 30 days) or alltime for server affinity."}
	}
	if strings.TrimSpace(username) == "" {
		return commandReply{content: "Link your Sonosphere account with /login before using server affinity."}
	}

	now := time.Now()
	since := int64(0)
	label := "all time"
	if period == "recent" {
		since = now.Add(-30 * 24 * time.Hour).Unix()
		label = "last 30 days"
	}
	names, err := a.eligibleUsers(ctx, caller.guild, false)
	if err != nil {
		return storageFailure(err)
	}
	self, err := a.store.affinityArtists(ctx, username, since, now.Unix())
	if err != nil {
		return storageFailure(err)
	}
	if len(self) == 0 {
		return commandReply{content: "You have no cached artist listens for " + label + ". Use /update to sync history."}
	}

	matches, err := a.affinityMatches(ctx, username, names, self, since, now.Unix())
	if err != nil {
		return storageFailure(err)
	}
	if len(matches) == 0 {
		return commandReply{content: "No shared artists with eligible server members in cached history for " + label + ". Members may need /update to sync history."}
	}
	if len(matches) > 20 {
		matches = matches[:20]
	}
	lines := []string{"Cached artist-listening cosine similarity • " + label + "."}
	for i, match := range matches {
		lines = append(lines, fmt.Sprintf("**%d.** %s — **%.1f%%** • %d shared artists",
			i+1, shortText(match.username, 60), 100*match.score, match.shared))
	}
	lines = append(lines, "\nBased on synced/imported history only; use /update to refresh.")
	return analyticsEmbed("Server affinity • "+shortText(username, 60), strings.Join(lines, "\n"))
}

func (a *application) affinityMatches(ctx context.Context, username string, names []string, self affinityVector, since, until int64) ([]affinityMatch, error) {
	// Sort before deduplication to keep display names and ties deterministic.
	sort.Strings(names)
	seen := map[string]bool{strings.ToLower(strings.TrimSpace(username)): true}
	var matches []affinityMatch
	for _, name := range names {
		key := strings.ToLower(strings.TrimSpace(name))
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		artists, err := a.store.affinityArtists(ctx, name, since, until)
		if err != nil {
			return nil, err
		}
		score, shared := affinitySimilarity(self, artists)
		if shared > 0 {
			matches = append(matches, affinityMatch{username: name, score: score, shared: shared})
		}
	}
	sort.Slice(matches, func(i, j int) bool {
		if matches[i].score != matches[j].score {
			return matches[i].score > matches[j].score
		}
		return strings.ToLower(matches[i].username) < strings.ToLower(matches[j].username)
	})
	return matches, nil
}
