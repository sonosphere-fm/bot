package application

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func serverFeaturedTestContext(guild string, manager bool) context.Context {
	return context.WithValue(context.Background(), commandContextKey{}, commandContext{guild: guild, manager: manager})
}

func seedServerFeaturedListener(t *testing.T, a *application, guild, id, username, album string, at time.Time) {
	t.Helper()
	ctx := context.Background()
	if err := a.store.link(ctx, id, username); err != nil {
		t.Fatal(err)
	}
	a.observeMember(ctx, guild, id)
	_, err := a.store.db.ExecContext(ctx, `INSERT INTO listens(username,listened_at,artist,album,track) VALUES(?,?,?,?,?)`, username, at.Unix(), "Artist", album, "Track")
	if err != nil {
		t.Fatal(err)
	}
}

func readServerFeaturedTestState(t *testing.T, a *application, guild string) serverFeaturedState {
	t.Helper()
	state, _, err := a.loadServerFeatured(context.Background(), guild)
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func TestServerFeaturedConfiguration(t *testing.T) {
	a := testApp(t, func(http.ResponseWriter, *http.Request) { t.Error("unexpected HTTP request") })
	ctx := serverFeaturedTestContext("one", true)
	for _, input := range []string{"", "weekly", "off 123", "hourly nope", "daily 0", "hourly 123 extra"} {
		a.serverFeatured(ctx, "serverfeatured", input)
		if state := readServerFeaturedTestState(t, a, "one"); state.Frequency != "" {
			t.Fatalf("invalid input %q changed config: %+v", input, state)
		}
	}
	if got := a.serverFeatured(serverFeaturedTestContext("one", false), "serverfeatured", "hourly"); !strings.Contains(got.content, "permissions") {
		t.Fatalf("non-manager response: %+v", got)
	}
	if got := a.serverFeatured(context.Background(), "serverfeatured", "hourly"); !strings.Contains(got.content, "in a server") {
		t.Fatalf("DM response: %+v", got)
	}
	a.serverFeatured(ctx, "serverfeatured", "daily <#123456789>")
	state := readServerFeaturedTestState(t, a, "one")
	if state.Frequency != "daily" || state.ChannelID != "123456789" {
		t.Fatalf("config = %+v", state)
	}
	a.serverFeatured(ctx, "serverfeatured", "hourly")
	if state := readServerFeaturedTestState(t, a, "one"); state.ChannelID != "" || state.Frequency != "hourly" {
		t.Fatalf("display-only config = %+v", state)
	}
	a.serverFeatured(ctx, "serverfeatured", "off")
	if state := readServerFeaturedTestState(t, a, "one"); state.Frequency != "off" {
		t.Fatalf("off config = %+v", state)
	}
	if got := a.serverFeatured(ctx, "showserverfeatured", ""); !strings.Contains(got.content, "No server featured selection") {
		t.Fatalf("empty display = %+v", got)
	}
	if got := a.serverFeatured(ctx, "serverfeaturedlog", ""); !strings.Contains(got.content, "No server featured history") {
		t.Fatalf("empty history = %+v", got)
	}
	for _, command := range serverFeaturedCommands {
		if !isServerFeaturedCommand(command.name) {
			t.Fatal("command not recognized:", command.name)
		}
	}
	if isServerFeaturedCommand("featured") {
		t.Fatal("global command recognized as server command")
	}
}

func TestServerFeaturedIndependentRotationAndDelivery(t *testing.T) {
	var requests atomic.Int32
	a := testApp(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Query().Get("method") != "album.getInfo" || r.URL.Query().Get("album") != "Shared album" {
			t.Error("unexpected cover request", r.URL.Query())
		}
		fmt.Fprint(w, `{"album":{"image":[{"#text":"https://example.com/cover.jpg"}]}}`)
	})
	ctx := context.Background()
	now := time.Now()
	seedServerFeaturedListener(t, a, "one", "1", "shared", "Shared album", now)
	a.observeMember(ctx, "two", "1")
	a.serverFeatured(serverFeaturedTestContext("one", true), "serverfeatured", "hourly 111")
	a.serverFeatured(serverFeaturedTestContext("two", true), "serverfeatured", "daily 222")
	if err := a.rotateServerFeatured(ctx); err != nil {
		t.Fatal(err)
	}
	for _, guild := range []string{"one", "two"} {
		state := readServerFeaturedTestState(t, a, guild)
		if len(state.History) != 1 || state.History[0].Username != "shared" {
			t.Fatalf("guild %s = %+v", guild, state)
		}
		viewer := serverFeaturedTestContext(guild, false)
		if got := a.serverFeatured(viewer, "showserverfeatured", ""); len(got.embeds) != 1 || got.embeds[0].Image == nil {
			t.Fatalf("display = %+v", got)
		}
		if got := a.serverFeatured(viewer, "serverfeaturedlog", ""); len(got.embeds) != 1 || !strings.Contains(got.embeds[0].Description, "Shared album") {
			t.Fatalf("history = %+v", got)
		}
	}
	if err := a.rotateServerFeatured(ctx); err != nil || requests.Load() != 1 {
		t.Fatalf("early rotation: requests=%d err=%v", requests.Load(), err)
	}
	posts, err := a.pendingServerFeaturedPosts(ctx)
	if err != nil || len(posts) != 2 || posts[0].ChannelID != "111" || posts[1].ChannelID != "222" {
		t.Fatalf("pending = %+v, err=%v", posts, err)
	}
	if len(posts[0].reply().embeds) != 1 {
		t.Fatal("missing delivery embed")
	}
	// Recreating the application does not consume or lose pending jobs.
	restarted := &application{store: a.store, music: a.music}
	if again, err := restarted.pendingServerFeaturedPosts(ctx); err != nil || len(again) != 2 {
		t.Fatalf("persisted posts=%+v err=%v", again, err)
	}
	for i := 0; i < 2; i++ {
		if err := restarted.acknowledgeServerFeaturedPost(ctx, "one", posts[0].Selection.ID); err != nil {
			t.Fatal(err)
		}
	}
	remaining, err := a.pendingServerFeaturedPosts(ctx)
	if err != nil || len(remaining) != 1 || remaining[0].GuildID != "two" {
		t.Fatalf("ack affected wrong server: %+v err=%v", remaining, err)
	}
	a.serverFeatured(serverFeaturedTestContext("two", true), "serverfeatured", "off")
	remaining, err = a.pendingServerFeaturedPosts(ctx)
	if err != nil || len(remaining) != 0 || len(readServerFeaturedTestState(t, a, "two").History) != 1 {
		t.Fatalf("off did not cancel pending or retain history: %+v err=%v", remaining, err)
	}
}

func TestServerFeaturedEligibilityRecentAlbumsAndCovers(t *testing.T) {
	a := testApp(t, func(w http.ResponseWriter, r *http.Request) {
		album := r.URL.Query().Get("album")
		switch album {
		case "No cover":
			fmt.Fprint(w, `{"album":{"image":[]}}`)
		case "Good":
			fmt.Fprint(w, `{"album":{"image":[{"#text":"https://example.com/good.jpg"}]}}`)
		default:
			t.Error("ineligible album requested:", album)
		}
	})
	ctx := context.Background()
	now := time.Now()
	seedServerFeaturedListener(t, a, "one", "1", "blocked", "Blocked", now)
	seedServerFeaturedListener(t, a, "one", "2", "stale", "Old", now.AddDate(0, 0, -31))
	seedServerFeaturedListener(t, a, "other", "3", "outsider", "Outside", now)
	seedServerFeaturedListener(t, a, "one", "4", "noart", "No cover", now)
	seedServerFeaturedListener(t, a, "one", "5", "good", "Good", now)
	if err := a.store.setPreference(ctx, "guild:one", "blocked:1", "true"); err != nil {
		t.Fatal(err)
	}
	a.serverFeatured(serverFeaturedTestContext("one", true), "serverfeatured", "hourly")
	if err := a.rotateServerFeatured(ctx); err != nil {
		t.Fatal(err)
	}
	state := readServerFeaturedTestState(t, a, "one")
	if len(state.History) != 1 || state.History[0].Username != "good" || len(state.Pending) != 0 {
		t.Fatalf("selection=%+v", state)
	}
	// Due but only the same covered listener/album exists: skip, never force a repeat.
	state.History[0].SelectedAt = now.Add(-2 * time.Hour).Unix()
	_, raw, _ := a.loadServerFeatured(ctx, "one")
	if saved, err := a.saveServerFeatured(ctx, "one", raw, state); err != nil || !saved {
		t.Fatalf("save=%v err=%v", saved, err)
	}
	if err := a.rotateServerFeatured(ctx); err != nil || len(readServerFeaturedTestState(t, a, "one").History) != 1 {
		t.Fatalf("repeat selected: %v", err)
	}
}

func TestServerFeaturedRepeatPolicy(t *testing.T) {
	now := time.Now()
	candidate := serverFeaturedSelection{Username: "listener", Artist: "Artist", Album: "Album"}
	for _, tc := range []struct {
		name    string
		history []serverFeaturedSelection
		want    bool
	}{
		{"listener case insensitive", []serverFeaturedSelection{{Username: "LISTENER"}}, true},
		{"album case insensitive", []serverFeaturedSelection{{Artist: "ARTIST", Album: "ALBUM", SelectedAt: now.Unix()}}, true},
		{"same title different artist", []serverFeaturedSelection{{Artist: "Other", Album: "Album", SelectedAt: now.Unix()}}, false},
		{"expired album", []serverFeaturedSelection{{Artist: "Artist", Album: "Album", SelectedAt: now.AddDate(0, 0, -15).Unix()}}, false},
		{"listener outside last twenty", append(make([]serverFeaturedSelection, 20), serverFeaturedSelection{Username: "listener"}), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := serverFeaturedRepeated(candidate, tc.history, now); got != tc.want {
				t.Fatalf("repeated=%v want=%v", got, tc.want)
			}
		})
	}
}

func TestServerFeaturedIntervalsAndStaleWorkers(t *testing.T) {
	a := testApp(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"album":{"image":[{"#text":"https://example.com/cover.jpg"}]}}`)
	})
	ctx := context.Background()
	now := time.Now()
	seedServerFeaturedListener(t, a, "one", "1", "new", "New", now)
	old := serverFeaturedSelection{ID: "old", Username: "old", Artist: "Other", Album: "Old", SelectedAt: now.Add(-2 * time.Hour).Unix()}
	state := serverFeaturedState{Frequency: "daily", History: []serverFeaturedSelection{old}}
	if saved, err := a.saveServerFeatured(ctx, "one", "", state); err != nil || !saved {
		t.Fatalf("save=%v err=%v", saved, err)
	}
	if err := a.rotateServerFeatured(ctx); err != nil || len(readServerFeaturedTestState(t, a, "one").History) != 1 {
		t.Fatalf("daily rotated early: %v", err)
	}
	a.serverFeatured(serverFeaturedTestContext("one", true), "serverfeatured", "hourly 123")
	records, err := a.serverFeaturedRecords(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Two workers holding the same snapshot must create one history entry/job.
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := a.rotateOneServerFeatured(ctx, records[0], now); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	state = readServerFeaturedTestState(t, a, "one")
	if len(state.History) != 2 || len(state.Pending) != 1 {
		t.Fatalf("overlapping workers duplicated selection: %+v", state)
	}
	// A previously fetched worker cannot undo a manager disabling the feature.
	a.serverFeatured(serverFeaturedTestContext("one", true), "serverfeatured", "off")
	if err := a.rotateOneServerFeatured(ctx, records[0], now); err != nil {
		t.Fatal(err)
	}
	state = readServerFeaturedTestState(t, a, "one")
	if state.Frequency != "off" || len(state.Pending) != 0 || len(state.History) != 2 {
		t.Fatalf("stale worker overwrote config: %+v", state)
	}
}

func TestServerFeaturedMalformedStateDoesNotBlockOtherServers(t *testing.T) {
	a := testApp(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"album":{"image":[{"#text":"https://example.com/cover.jpg"}]}}`)
	})
	ctx := context.Background()
	seedServerFeaturedListener(t, a, "healthy", "1", "listener", "Album", time.Now())
	a.serverFeatured(serverFeaturedTestContext("healthy", true), "serverfeatured", "hourly 123")
	if err := a.store.setPreference(ctx, "guild:broken", serverFeaturedPreference, "{broken"); err != nil {
		t.Fatal(err)
	}
	if err := a.rotateServerFeatured(ctx); err == nil || !strings.Contains(err.Error(), "broken") {
		t.Fatalf("expected contextual decode error, got %v", err)
	}
	if len(readServerFeaturedTestState(t, a, "healthy").History) != 1 {
		t.Fatal("bad server prevented healthy rotation")
	}
	posts, err := a.pendingServerFeaturedPosts(ctx)
	if err == nil || len(posts) != 1 {
		t.Fatalf("partial pending results=%+v err=%v", posts, err)
	}
	if got := a.serverFeatured(serverFeaturedTestContext("broken", false), "showserverfeatured", ""); len(got.embeds) > 0 || got.content == "" {
		t.Fatalf("malformed JSON silently treated as empty: %+v", got)
	}
}
