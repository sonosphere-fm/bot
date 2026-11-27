package application

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

func postingTestApp(t *testing.T) *application {
	t.Helper()
	s, err := openStore(filepath.Join(t.TempDir(), "posting.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.db.Close() })
	return &application{store: s}
}

func postingExec(t *testing.T, a *application, query string, args ...any) {
	t.Helper()
	if _, err := a.store.db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func postingCaller(guild, channel string, manager bool) context.Context {
	return context.WithValue(context.Background(), commandContextKey{}, commandContext{guild: guild, channel: channel, manager: manager})
}

func TestPostingCapacityReplacement(t *testing.T) {
	a := postingTestApp(t)
	for i := 1; i <= 10; i++ {
		reply := a.postingCommand(postingCaller("guild", fmt.Sprint(i), true), "autoposter", "weekly artists")
		if !strings.Contains(reply.content, "Scheduled") {
			t.Fatalf("slot %d: %+v", i, reply)
		}
	}
	ctx := postingCaller("guild", "1", true)
	if reply := a.postingCommand(ctx, "autoposter", "monthly tracks"); !strings.Contains(reply.content, "Scheduled") {
		t.Fatalf("replacement rejected: %+v", reply)
	}
	var frequency, kind string
	var count int
	if err := a.store.db.QueryRow("SELECT frequency,kind FROM autoposters WHERE guild_id='guild' AND channel_id='1'").Scan(&frequency, &kind); err != nil || frequency != "monthly" || kind != "tracks" {
		t.Fatalf("replacement: %s %s %v", frequency, kind, err)
	}
	if reply := a.postingCommand(postingCaller("guild", "11", true), "autoposter", "weekly artists"); !strings.Contains(reply.content, "ten") {
		t.Fatalf("capacity bypass: %+v", reply)
	}
	if reply := a.postingCommand(postingCaller("other", "11", true), "autoposter", "weekly artists"); !strings.Contains(reply.content, "Scheduled") {
		t.Fatalf("guild capacity leaked: %+v", reply)
	}
	if reply := a.postingCommand(postingCaller("guild", "1", false), "autoposter", "off"); !strings.Contains(reply.content, "permissions") {
		t.Fatalf("permission bypass: %+v", reply)
	}
	if err := a.store.db.QueryRow("SELECT COUNT(*) FROM autoposters WHERE guild_id='guild'").Scan(&count); err != nil || count != 10 {
		t.Fatalf("capacity: %d %v", count, err)
	}
}

func TestPostingCalendarBoundaries(t *testing.T) {
	for _, test := range []struct{ now, frequency, start, end, next string }{
		{"2026-11-24T13:15:00Z", "weekly", "2026-11-16", "2026-11-23", "2026-11-30"},
		{"2026-11-23T00:00:00Z", "weekly", "2026-11-16", "2026-11-23", "2026-11-30"},
		{"2026-11-22T23:59:59Z", "weekly", "2026-11-09", "2026-11-16", "2026-11-23"},
		{"2024-03-31T23:59:59Z", "monthly", "2024-02-01", "2024-03-01", "2024-04-01"},
		{"2026-01-01T00:00:00Z", "monthly", "2025-12-01", "2026-01-01", "2026-02-01"},
		{"2026-11-23T01:00:00+02:00", "weekly", "2026-11-09", "2026-11-16", "2026-11-23"},
	} {
		t.Run(test.now+test.frequency, func(t *testing.T) {
			now, err := time.Parse(time.RFC3339, test.now)
			if err != nil {
				t.Fatal(err)
			}
			period := postingPeriod(now, test.frequency)
			if time.Unix(period.from, 0).UTC().Format("2006-01-02") != test.start || time.Unix(period.to, 0).UTC().Format("2006-01-02") != test.end || nextPosting(now, test.frequency).Format("2006-01-02") != test.next {
				t.Fatalf("period=%+v next=%v", period, nextPosting(now, test.frequency))
			}
		})
	}
}

type postingFake struct {
	rest.Rest
	failed   bool
	channels []snowflake.ID
	messages []discord.MessageCreate
}

func (f *postingFake) CreateMessage(channel snowflake.ID, message discord.MessageCreate, _ ...rest.RequestOpt) (*discord.Message, error) {
	f.channels = append(f.channels, channel)
	f.messages = append(f.messages, message)
	if f.failed {
		return nil, errors.New("fake delivery failure")
	}
	return &discord.Message{}, nil
}

func TestPostingDeliveryRetryAndPostNow(t *testing.T) {
	a := postingTestApp(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 24, 13, 0, 0, 0, time.UTC)
	period := postingPeriod(now, "weekly")
	if err := a.store.link(ctx, "1", "listener"); err != nil {
		t.Fatal(err)
	}
	a.observeMember(ctx, "guild", "1")
	for i, sample := range []struct {
		at     int64
		artist string
	}{
		{period.from - 1, "Too early"}, {period.from, "Included start"},
		{period.to - 1, "Included end"}, {period.to, "Current week"},
	} {
		item := listen{Timestamp: sample.at}
		item.Metadata.Artist, item.Metadata.Track = sample.artist, fmt.Sprint(i)
		if err := a.store.saveListens(ctx, "listener", []listen{item}); err != nil {
			t.Fatal(err)
		}
	}
	postingExec(t, a, "INSERT INTO autoposters VALUES(?,?,?,?,?)", "guild", "123", "weekly", "artists", now.Unix()-1)
	fake := &postingFake{failed: true}
	a.deliverScheduledAt(ctx, fake, now)
	if len(fake.messages) != 1 || len(fake.messages[0].Embeds) != 1 {
		t.Fatalf("delivery: %+v", fake.messages)
	}
	embed := fake.messages[0].Embeds[0]
	if !strings.Contains(embed.Description, "Included start") || !strings.Contains(embed.Description, "Included end") || strings.Contains(embed.Description, "Too early") || strings.Contains(embed.Description, "Current week") {
		t.Fatalf("calendar filtering: %+v", embed)
	}
	if !strings.Contains(embed.Title, "2026-11-16") || fake.messages[0].AllowedMentions == nil {
		t.Fatalf("presentation: %+v", fake.messages[0])
	}
	var next int64
	readNext := func() int64 {
		t.Helper()
		if err := a.store.db.QueryRow("SELECT next_at FROM autoposters").Scan(&next); err != nil {
			t.Fatal(err)
		}
		return next
	}
	if readNext() != now.Unix()-1 {
		t.Fatal("failed delivery advanced schedule")
	}
	fake.failed = false
	a.deliverScheduledAt(ctx, fake, now)
	if readNext() != nextPosting(now, "weekly").Unix() || len(fake.messages) != 2 {
		t.Fatal("successful retry did not advance schedule")
	}
	a.deliverScheduledAt(ctx, fake, now)
	if len(fake.messages) != 2 {
		t.Fatal("future job delivered early")
	}
	reply := a.postNow(postingCaller("guild", "123", true), now)
	if len(reply.embeds) != 1 || reply.embeds[0].Description != embed.Description || readNext() != nextPosting(now, "weekly").Unix() {
		t.Fatalf("post-now changed schedule or chart: %+v", reply)
	}
	if reply := a.postNow(postingCaller("guild", "123", false), now); !strings.Contains(reply.content, "permissions") {
		t.Fatalf("post-now permissions: %+v", reply)
	}
}

func TestPostingFeaturedRetryAndEmbedFirst(t *testing.T) {
	a := postingTestApp(t)
	ctx := context.Background()
	now := time.Now()
	post := serverFeaturedPost{GuildID: "guild", ChannelID: "456", Selection: serverFeaturedSelection{ID: "selection", Username: "listener", Artist: "Artist", Album: "Album", SelectedAt: now.Unix()}}
	state := serverFeaturedState{Frequency: "daily", ChannelID: "456", Pending: []serverFeaturedPost{post}}
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.store.setPreference(ctx, "guild:guild", serverFeaturedPreference, string(data)); err != nil {
		t.Fatal(err)
	}
	// An empty guild exercises conversion of a content-only chart reply to embeds.
	postingExec(t, a, "INSERT INTO autoposters VALUES('empty','789','monthly','tracks',?)", now.Unix()-1)
	fake := &postingFake{failed: true}
	a.deliverScheduledAt(ctx, fake, now)
	posts, err := a.pendingServerFeaturedPosts(ctx)
	if err != nil || len(posts) != 1 {
		t.Fatalf("failed feature consumed: %+v %v", posts, err)
	}
	for _, message := range fake.messages {
		if len(message.Embeds) != 1 || message.Content != "" || message.AllowedMentions == nil {
			t.Fatalf("embed-first delivery lost: %+v", message)
		}
	}
	if len(fake.messages) != 2 || fake.channels[0] != snowflake.ID(456) {
		t.Fatalf("featured/chart delivery: %+v", fake.channels)
	}
	fake.failed = false
	a.deliverScheduledAt(ctx, fake, now)
	posts, err = a.pendingServerFeaturedPosts(ctx)
	if err != nil || len(posts) != 0 {
		t.Fatalf("successful feature unacknowledged: %+v %v", posts, err)
	}
	a.deliverScheduledAt(ctx, fake, now)
	if len(fake.messages) != 4 {
		t.Fatal("delivered acknowledged feature or future chart twice")
	}
}
