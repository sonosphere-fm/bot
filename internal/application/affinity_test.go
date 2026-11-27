package application

import (
	"context"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func affinityTestApp(t *testing.T) (*application, context.Context) {
	t.Helper()
	store, err := openStore(filepath.Join(t.TempDir(), "affinity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.db.Close() })
	ctx := context.WithValue(context.Background(), commandContextKey{}, commandContext{guild: "here", id: "self"})
	return &application{store: store}, ctx
}

func affinityTestMember(t *testing.T, a *application, ctx context.Context, id, name, guild string) {
	t.Helper()
	if err := a.store.link(ctx, id, name); err != nil {
		t.Fatal(err)
	}
	a.observeMember(ctx, guild, id)
}

func affinityTestListens(t *testing.T, a *application, ctx context.Context, name string, timestamp int64, artists ...string) {
	t.Helper()
	var items []listen
	for i, artist := range artists {
		item := listen{Timestamp: timestamp + int64(i)}
		item.Metadata.Artist = artist
		item.Metadata.Track = "Song"
		items = append(items, item)
	}
	if err := a.store.saveListens(ctx, name, items); err != nil {
		t.Fatal(err)
	}
}

func affinityTestDescription(t *testing.T, reply commandReply) string {
	t.Helper()
	if len(reply.embeds) != 1 {
		t.Fatalf("expected ranking embed: %+v", reply)
	}
	return reply.embeds[0].Description
}

func TestAffinityCosine(t *testing.T) {
	self := affinityVector{"a": 2, "b": 1}
	for _, tc := range []struct {
		name   string
		other  affinityVector
		want   float64
		shared int
	}{
		{"proportional", affinityVector{"a": 20, "b": 10}, 1, 2},
		{"nonshared penalized", affinityVector{"a": 2, "b": 1, "c": 10}, math.Sqrt(5.0 / 105), 2},
		{"disjoint", affinityVector{"c": 3}, 0, 0},
		{"empty", affinityVector{}, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, shared := affinitySimilarity(self, tc.other)
			if math.Abs(got-tc.want) > 1e-12 || shared != tc.shared {
				t.Fatalf("got %v/%d, want %v/%d", got, shared, tc.want, tc.shared)
			}
		})
	}
}

func TestAffinityRankingIsolationAndDeduplication(t *testing.T) {
	a, ctx := affinityTestApp(t)
	stamp := time.Now().Add(-time.Hour).Unix()
	for _, m := range []struct{ id, name, guild string }{
		{"self", "Self", "here"}, {"alias", "SELF", "here"},
		{"best", "Best", "here"}, {"duplicate", "best", "here"},
		{"poor", "Poor", "here"}, {"outside", "Outsider", "elsewhere"},
	} {
		affinityTestMember(t, a, ctx, m.id, m.name, m.guild)
	}
	affinityTestListens(t, a, ctx, "Self", stamp, " A ", "a", "B", " ")
	affinityTestListens(t, a, ctx, "Best", stamp, "A", "a", "b")
	affinityTestListens(t, a, ctx, "Poor", stamp, "a", "c", "c", "c", "c")
	affinityTestListens(t, a, ctx, "Outsider", stamp, "a", "a", "b")
	desc := affinityTestDescription(t, a.affinity(ctx, "self", "recent"))
	if !strings.Contains(desc, "**1.** Best — **100.0%**") || !strings.Contains(desc, "**2.** Poor") {
		t.Fatalf("incorrect normalized ranking: %s", desc)
	}
	if strings.Contains(desc, "Outsider") || strings.Contains(desc, "Self") || strings.Contains(desc, "SELF") || strings.Contains(desc, "**3.**") {
		t.Fatalf("isolation/self/dedup failure: %s", desc)
	}
	if !strings.Contains(desc, "Cached") || !strings.Contains(desc, "last 30 days") {
		t.Fatalf("missing cache/window label: %s", desc)
	}
}

func TestAffinityEligibility(t *testing.T) {
	a, ctx := affinityTestApp(t)
	stamp := time.Now().Add(-time.Hour).Unix()
	for _, name := range []string{"self", "allowed", "blocked", "wrongrole", "badrole", "crownblocked", "inactive"} {
		affinityTestMember(t, a, ctx, name, name, "here")
		affinityTestListens(t, a, ctx, name, stamp, "Artist")
	}
	for _, p := range []struct{ owner, key, value string }{
		{"guild:here", "allowedroles", "yes"},
		{"guild:here", "blockedroles", "no"},
		{"guild:here", "blocked:blocked", "true"},
		{"guild:here", "crownblocked:crownblocked", "true"},
		{"guild:here", "crownroles", "crown-only"},
		{"guild:here", "fmbotactivitythreshold", "1"},
		{"inactive", "bot-active", "1"},
		{"member:here:allowed", "roles", "yes"},
		{"member:here:blocked", "roles", "yes"},
		{"member:here:badrole", "roles", "yes no"},
		{"member:here:crownblocked", "roles", "yes"},
		{"member:here:inactive", "roles", "yes"},
	} {
		if err := a.store.setPreference(ctx, p.owner, p.key, p.value); err != nil {
			t.Fatal(err)
		}
	}
	desc := affinityTestDescription(t, a.affinity(ctx, "self", "alltime"))
	if !strings.Contains(desc, "**1.** allowed") || !strings.Contains(desc, "**2.** crownblocked") || strings.Contains(desc, "**3.**") {
		t.Fatalf("eligibility filters not honored: %s", desc)
	}
}

func TestAffinityPeriodsAndImportedHistory(t *testing.T) {
	a, ctx := affinityTestApp(t)
	affinityTestMember(t, a, ctx, "self", "self", "here")
	affinityTestMember(t, a, ctx, "other", "other", "here")
	stamp := time.Now().Add(-60 * 24 * time.Hour).Unix()
	affinityTestListens(t, a, ctx, "self", stamp, "Artist")
	_, err := a.store.db.ExecContext(ctx, `INSERT INTO imported_listens VALUES(?,?,?,?,?,?)`,
		"other", stamp, "artist", "Album", "Song", 0)
	if err != nil {
		t.Fatal(err)
	}
	if reply := a.affinity(ctx, "self", ""); !strings.Contains(reply.content, "no cached artist listens") {
		t.Fatalf("recent should exclude old history: %+v", reply)
	}
	desc := affinityTestDescription(t, a.affinity(ctx, "self", " ALLTIME "))
	if !strings.Contains(desc, "other — **100.0%**") || !strings.Contains(desc, "all time") {
		t.Fatalf("imported history missing: %s", desc)
	}
}

func TestAffinityNoSharedArtistsAndErrors(t *testing.T) {
	a, ctx := affinityTestApp(t)
	affinityTestMember(t, a, ctx, "other", "other", "here")
	stamp := time.Now().Add(-time.Hour).Unix()
	affinityTestListens(t, a, ctx, "self", stamp, "A")
	affinityTestListens(t, a, ctx, "other", stamp, "B")
	if reply := a.affinity(ctx, "self", "recent"); !strings.Contains(reply.content, "No shared artists") {
		t.Fatalf("disjoint histories: %+v", reply)
	}
	if reply := a.affinity(context.Background(), "self", ""); !strings.Contains(reply.content, "only available in a server") {
		t.Fatalf("DM guard: %+v", reply)
	}
	if reply := a.affinity(ctx, "self", "weekly"); !strings.Contains(reply.content, "Use recent") {
		t.Fatalf("period validation: %+v", reply)
	}
	if reply := a.affinity(ctx, "", "recent"); !strings.Contains(reply.content, "/login") {
		t.Fatalf("missing account: %+v", reply)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if reply := a.affinity(cancelled, "self", "recent"); reply.content == "" || len(reply.embeds) != 0 {
		t.Fatalf("cancelled query should fail: %+v", reply)
	}
	a.store.db.Close()
	if reply := a.affinity(ctx, "self", "recent"); reply.content == "" || len(reply.embeds) != 0 {
		t.Fatalf("storage error should fail: %+v", reply)
	}
}
