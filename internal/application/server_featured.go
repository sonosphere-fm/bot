package application

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
	"github.com/google/uuid"
)

var serverFeaturedCommands = []commandDefinition{
	{"serverfeatured", "Configure server features: hourly|daily [#channel], or off (managers only)."},
	{"showserverfeatured", "Show this server's featured listener and album."},
	{"serverfeaturedlog", "Show this server's recent featured selections."},
}

func isServerFeaturedCommand(command string) bool {
	for _, definition := range serverFeaturedCommands {
		if definition.name == command {
			return true
		}
	}
	return false
}

const serverFeaturedPreference = "serverfeatured"

type serverFeaturedSelection struct {
	ID         string `json:"id"`
	Username   string `json:"username"`
	Artist     string `json:"artist"`
	Album      string `json:"album"`
	Cover      string `json:"cover"`
	SelectedAt int64  `json:"selected_at"`
}

// A single JSON preference makes config, history and the delivery outbox atomic.
// History is newest first; timestamps and intervals are UTC/elapsed time.
type serverFeaturedState struct {
	Frequency string                    `json:"frequency"`
	ChannelID string                    `json:"channel_id,omitempty"`
	History   []serverFeaturedSelection `json:"history,omitempty"`
	Pending   []serverFeaturedPost      `json:"pending,omitempty"`
}

// serverFeaturedPost is a durable delivery job. Reading jobs does not consume
// them: call acknowledgeServerFeaturedPost only after Discord accepts the post.
type serverFeaturedPost struct {
	GuildID   string                  `json:"guild_id"`
	ChannelID string                  `json:"channel_id"`
	Selection serverFeaturedSelection `json:"selection"`
}

func (p serverFeaturedPost) reply() commandReply { return serverFeaturedReply(p.Selection) }

func serverFeaturedReply(selection serverFeaturedSelection) commandReply {
	embed := discord.NewEmbed().WithTitle("Server featured • " + shortText(selection.Username, 100)).
		WithURL(profileURL(selection.Username)).
		WithDescription(shortText(selection.Artist, 150) + " — " + shortText(selection.Album, 150)).
		WithImage(selection.Cover).WithTimestamp(time.Unix(selection.SelectedAt, 0))
	return commandReply{embeds: []discord.Embed{embed}}
}

func serverFeaturedInterval(frequency string) time.Duration {
	switch frequency {
	case "hourly":
		return time.Hour
	case "daily":
		return 24 * time.Hour
	default:
		return 0
	}
}

func decodeServerFeatured(raw string) (serverFeaturedState, error) {
	var state serverFeaturedState
	if raw == "" {
		return state, nil
	}
	if err := json.Unmarshal([]byte(raw), &state); err != nil {
		return state, fmt.Errorf("decode server featured preference: %w", err)
	}
	if state.Frequency != "" && state.Frequency != "off" && serverFeaturedInterval(state.Frequency) == 0 {
		return state, fmt.Errorf("invalid server featured frequency %q", state.Frequency)
	}
	return state, nil
}

func (a *application) loadServerFeatured(ctx context.Context, guild string) (serverFeaturedState, string, error) {
	var raw string
	err := a.store.db.QueryRowContext(ctx, "SELECT value FROM preferences WHERE owner=? AND name=?", "guild:"+guild, serverFeaturedPreference).Scan(&raw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return serverFeaturedState{}, "", err
	}
	state, err := decodeServerFeatured(raw)
	return state, raw, err
}

// Compare-and-swap prevents overlapping workers, config edits and delivery
// acknowledgements from overwriting each other, without holding a DB lock over HTTP.
func (a *application) saveServerFeatured(ctx context.Context, guild, previous string, state serverFeaturedState) (bool, error) {
	data, err := json.Marshal(state)
	if err != nil {
		return false, err
	}
	var result sql.Result
	if previous == "" {
		result, err = a.store.db.ExecContext(ctx, `INSERT INTO preferences(owner,name,value) VALUES(?,?,?) ON CONFLICT(owner,name) DO NOTHING`, "guild:"+guild, serverFeaturedPreference, string(data))
	} else {
		result, err = a.store.db.ExecContext(ctx, `UPDATE preferences SET value=? WHERE owner=? AND name=? AND value=?`, string(data), "guild:"+guild, serverFeaturedPreference, previous)
	}
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count == 1, err
}

func (a *application) serverFeatured(ctx context.Context, command, argument string) commandReply {
	caller, _ := ctx.Value(commandContextKey{}).(commandContext)
	if caller.guild == "" {
		return commandReply{content: "Use server featured commands in a server."}
	}
	if command == "serverfeatured" {
		if !caller.manager {
			return commandReply{content: "Server management permissions are required."}
		}
		return a.configureServerFeatured(ctx, caller.guild, argument)
	}
	state, _, err := a.loadServerFeatured(ctx, caller.guild)
	if err != nil {
		return storageFailure(err)
	}
	if command == "serverfeaturedlog" {
		if len(state.History) == 0 {
			return commandReply{content: "No server featured history yet."}
		}
		var lines []string
		for i, selection := range state.History {
			if i == 20 {
				break
			}
			lines = append(lines, fmt.Sprintf("**%s** • %s — %s • <t:%d:R>", shortText(selection.Username, 50), shortText(selection.Artist, 60), shortText(selection.Album, 60), selection.SelectedAt))
		}
		return analyticsEmbed("Server featured history", strings.Join(lines, "\n"))
	}
	if command != "showserverfeatured" {
		return commandReply{content: "Unknown server featured command."}
	}
	if len(state.History) == 0 {
		return commandReply{content: "No server featured selection yet. A manager can enable hourly or daily rotation with serverfeatured; eligible listeners need cached albums from the last 30 days and cover art."}
	}
	return serverFeaturedReply(state.History[0])
}

func (a *application) configureServerFeatured(ctx context.Context, guild, argument string) commandReply {
	parts := strings.Fields(argument)
	if len(parts) == 0 || len(parts) > 2 || (serverFeaturedInterval(parts[0]) == 0 && parts[0] != "off") || (parts[0] == "off" && len(parts) != 1) {
		return commandReply{content: "Use serverfeatured hourly|daily [#channel or channel ID], or serverfeatured off. Omit the channel for display-only rotation."}
	}
	channel := ""
	if len(parts) == 2 {
		channel = parts[1]
		if strings.HasPrefix(channel, "<#") && strings.HasSuffix(channel, ">") {
			channel = strings.TrimSuffix(strings.TrimPrefix(channel, "<#"), ">")
		}
		id, err := snowflake.Parse(channel)
		if err != nil || id == 0 {
			return commandReply{content: "Provide a valid destination channel mention or channel ID."}
		}
		channel = id.String()
	}
	for attempt := 0; attempt < 5; attempt++ {
		state, raw, err := a.loadServerFeatured(ctx, guild)
		if err != nil {
			return storageFailure(err)
		}
		state.Frequency, state.ChannelID = parts[0], channel
		// A destination change or off cancels unsent jobs for the old destination.
		if len(state.Pending) > 0 && (parts[0] == "off" || state.Pending[0].ChannelID != channel) {
			state.Pending = nil
		}
		saved, err := a.saveServerFeatured(ctx, guild, raw, state)
		if err != nil {
			return storageFailure(err)
		}
		if saved {
			message := "Server featured rotation: " + parts[0] + "."
			if channel != "" {
				message += " Destination: <#" + channel + ">."
			}
			return commandReply{content: message}
		}
	}
	return commandReply{content: "Server featured settings changed concurrently; please try again."}
}

type serverFeaturedRecord struct{ guild, raw string }

func (a *application) serverFeaturedRecords(ctx context.Context) ([]serverFeaturedRecord, error) {
	rows, err := a.store.db.QueryContext(ctx, "SELECT owner,value FROM preferences WHERE name=? AND owner LIKE 'guild:%' ORDER BY owner", serverFeaturedPreference)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var records []serverFeaturedRecord
	for rows.Next() {
		var record serverFeaturedRecord
		if err := rows.Scan(&record.guild, &record.raw); err != nil {
			return nil, err
		}
		record.guild = strings.TrimPrefix(record.guild, "guild:")
		records = append(records, record)
	}
	return records, rows.Err()
}

func (a *application) rotateServerFeatured(ctx context.Context) error {
	records, err := a.serverFeaturedRecords(ctx)
	if err != nil {
		return err
	}
	var failures []error
	for _, record := range records {
		if err := a.rotateOneServerFeatured(ctx, record, time.Now()); err != nil {
			failures = append(failures, fmt.Errorf("server featured %s: %w", record.guild, err))
		}
	}
	return errors.Join(failures...)
}

func (a *application) rotateOneServerFeatured(ctx context.Context, record serverFeaturedRecord, now time.Time) error {
	state, err := decodeServerFeatured(record.raw)
	if err != nil {
		return err
	}
	interval := serverFeaturedInterval(state.Frequency)
	if interval == 0 || (len(state.History) > 0 && now.Unix()-state.History[0].SelectedAt < int64(interval/time.Second)) {
		return nil
	}
	// Bound the durable outbox without dropping undelivered selections.
	if len(state.Pending) >= 50 {
		return nil
	}
	selection, err := a.pickServerFeatured(ctx, record.guild, state.History, now)
	if err != nil || selection == nil {
		return err
	}
	state.History = append([]serverFeaturedSelection{*selection}, state.History...)
	if len(state.History) > 50 {
		state.History = state.History[:50]
	}
	if state.ChannelID != "" {
		state.Pending = append(state.Pending, serverFeaturedPost{GuildID: record.guild, ChannelID: state.ChannelID, Selection: *selection})
	}
	_, err = a.saveServerFeatured(ctx, record.guild, record.raw, state)
	return err
}

func serverFeaturedRepeated(candidate serverFeaturedSelection, history []serverFeaturedSelection, now time.Time) bool {
	for i, previous := range history {
		if i < 20 && strings.EqualFold(candidate.Username, previous.Username) {
			return true
		}
		if previous.SelectedAt > now.AddDate(0, 0, -14).Unix() && strings.EqualFold(candidate.Artist, previous.Artist) && strings.EqualFold(candidate.Album, previous.Album) {
			return true
		}
	}
	return false
}

func (a *application) pickServerFeatured(ctx context.Context, guild string, history []serverFeaturedSelection, now time.Time) (*serverFeaturedSelection, error) {
	users, err := a.eligibleUsers(ctx, guild, false)
	if err != nil {
		return nil, err
	}
	rand.Shuffle(len(users), func(i, j int) { users[i], users[j] = users[j], users[i] })
	for _, username := range users {
		candidates, err := a.serverFeaturedAlbums(ctx, username, now)
		if err != nil {
			return nil, err
		}
		for _, candidate := range candidates {
			if serverFeaturedRepeated(candidate, history, now) {
				continue
			}
			candidate.Cover = a.music.albumCover(ctx, candidate.Artist, candidate.Album)
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if candidate.Cover != "" {
				candidate.ID, candidate.SelectedAt = uuid.NewString(), now.Unix()
				return &candidate, nil
			}
		}
	}
	return nil, ctx.Err()
}

func (a *application) serverFeaturedAlbums(ctx context.Context, username string, now time.Time) ([]serverFeaturedSelection, error) {
	rows, err := a.store.db.QueryContext(ctx, `SELECT artist,album FROM effective_listens
		WHERE username=? AND trim(artist)<>'' AND trim(album)<>'' AND listened_at>=? AND listened_at<=?
		GROUP BY lower(artist),lower(album) ORDER BY random() LIMIT 20`, username, now.AddDate(0, 0, -30).Unix(), now.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var candidates []serverFeaturedSelection
	for rows.Next() {
		candidate := serverFeaturedSelection{Username: username}
		if err := rows.Scan(&candidate.Artist, &candidate.Album); err != nil {
			return nil, err
		}
		candidates = append(candidates, candidate)
	}
	return candidates, rows.Err()
}

func (a *application) pendingServerFeaturedPosts(ctx context.Context) ([]serverFeaturedPost, error) {
	records, err := a.serverFeaturedRecords(ctx)
	if err != nil {
		return nil, err
	}
	var posts []serverFeaturedPost
	var failures []error
	for _, record := range records {
		state, err := decodeServerFeatured(record.raw)
		if err != nil {
			failures = append(failures, fmt.Errorf("server featured %s: %w", record.guild, err))
			continue
		}
		if serverFeaturedInterval(state.Frequency) != 0 {
			posts = append(posts, state.Pending...)
		}
	}
	return posts, errors.Join(failures...)
}

func (a *application) acknowledgeServerFeaturedPost(ctx context.Context, guild, selectionID string) error {
	for attempt := 0; attempt < 5; attempt++ {
		state, raw, err := a.loadServerFeatured(ctx, guild)
		if err != nil {
			return err
		}
		found := false
		for i, post := range state.Pending {
			if post.Selection.ID == selectionID {
				state.Pending = append(state.Pending[:i], state.Pending[i+1:]...)
				found = true
				break
			}
		}
		if !found {
			return nil
		}
		saved, err := a.saveServerFeatured(ctx, guild, raw, state)
		if err != nil || saved {
			return err
		}
	}
	return errors.New("server featured acknowledgement changed concurrently; retry delivery acknowledgement")
}
