package application

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

func seedTestApp(t *testing.T) (*application, context.Context) {
	t.Helper()
	a := testApp(t, func(http.ResponseWriter, *http.Request) { t.Error("unexpected network request") })
	ctx := context.WithValue(context.Background(), commandContextKey{}, commandContext{guild: "seed-guild", manager: true})
	return a, ctx
}

func seedTestSQL(t *testing.T, a *application, query string, args ...any) {
	t.Helper()
	if _, err := a.store.db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func seedTestCount(t *testing.T, a *application, want int, query string, args ...any) {
	t.Helper()
	var got int
	if err := a.store.db.QueryRow(query, args...).Scan(&got); err != nil || got != want {
		t.Fatalf("%s: got %d, want %d, err=%v", query, got, want, err)
	}
}

func seedTestListens(t *testing.T, a *application, ctx context.Context, id, name, artist string, count int, observed bool) {
	t.Helper()
	if err := a.store.link(ctx, id, name); err != nil {
		t.Fatal(err)
	}
	if observed {
		a.observeMember(ctx, "seed-guild", id)
	}
	items := make([]listen, count)
	for i := range items {
		items[i].Timestamp = int64(1700000000 + i)
		items[i].Metadata.Artist = artist
		items[i].Metadata.Track = fmt.Sprintf("Track %d", i)
	}
	if err := a.store.saveListens(ctx, name, items); err != nil {
		t.Fatal(err)
	}
}

func TestSeedCrownsPermissionsAndDisabled(t *testing.T) {
	a, ctx := seedTestApp(t)
	seedTestListens(t, a, ctx, "1", "cat", "Artist", 31, true)
	for _, command := range []string{"crownseeder", "killallseededcrowns", "crownhistory"} {
		if got := a.seedCrowns(context.Background(), "1", command, "Artist"); !strings.Contains(got.content, "servers") {
			t.Fatalf("DM %s: %+v", command, got)
		}
	}
	member := context.WithValue(ctx, commandContextKey{}, commandContext{guild: "seed-guild"})
	for _, command := range []string{"crownseeder", "killallseededcrowns"} {
		if got := a.seedCrowns(member, "1", command, ""); !strings.Contains(got.content, "permissions") {
			t.Fatalf("member %s: %+v", command, got)
		}
	}
	seedTestSQL(t, a, `INSERT INTO preferences VALUES(?,?,?)`, "guild:seed-guild", "crowns", "off")
	if got := a.seedCrowns(ctx, "1", "crownseeder", ""); !strings.Contains(got.content, "disabled") {
		t.Fatalf("disabled: %+v", got)
	}
	seedTestCount(t, a, 0, "SELECT COUNT(*) FROM crowns")
}

func TestSeedCrownsEligibilityAndDeterministicTies(t *testing.T) {
	a, ctx := seedTestApp(t)
	for _, user := range []struct{ id, name string }{
		{"1", "zeta"}, {"2", "alpha"}, {"3", "blocked"}, {"4", "wrong-role"}, {"5", "inactive"}, {"6", "outsider"},
	} {
		plays := 40
		if user.id > "2" {
			plays = 100
		}
		seedTestListens(t, a, ctx, user.id, user.name, "ArTiSt", plays, user.id != "6")
		seedTestSQL(t, a, `INSERT INTO preferences VALUES(?,?,?)`, "member:seed-guild:"+user.id, "roles", "listener")
	}
	for key, value := range map[string]string{"crownthreshold": "40", "crownroles": "listener", "crownblocked:3": "true", "crownactivitythreshold": "7"} {
		seedTestSQL(t, a, `INSERT INTO preferences VALUES(?,?,?)`, "guild:seed-guild", key, value)
	}
	seedTestSQL(t, a, `UPDATE preferences SET value=? WHERE owner=? AND name=?`, "other", "member:seed-guild:4", "roles")
	seedTestSQL(t, a, `UPDATE guild_members SET active_at=? WHERE discord_id=?`, time.Now().AddDate(0, 0, -8).Unix(), "5")
	seedTestListens(t, a, ctx, "2", "alpha", "below threshold", 39, true)
	seedTestListens(t, a, ctx, "2", "alpha", "Another Artist", 40, true)
	for run := 0; run < 2; run++ {
		got := a.seedCrowns(ctx, "1", "crownseeder", "")
		want := "Seeded 2"
		if run == 1 {
			want = "Seeded 0"
		}
		if !strings.Contains(got.content, want) {
			t.Fatalf("run %d: %+v", run, got)
		}
	}
	seedTestCount(t, a, 2, `SELECT COUNT(*) FROM crowns WHERE username='alpha' AND guild_id='seed-guild'`)
	seedTestCount(t, a, 2, "SELECT COUNT(*) FROM crown_history")
	seedTestCount(t, a, 2, `SELECT COUNT(*) FROM preferences WHERE name LIKE 'crownseed:%'`)
}

func TestSeedCrownsPreservesManualAndRequiresStrongerWinner(t *testing.T) {
	a, ctx := seedTestApp(t)
	for _, artist := range []string{"same", "equal", "stronger", "cached", "weaker", "quote'_%"} {
		seedTestListens(t, a, ctx, "1", "alpha", artist, 40, true)
		owner, plays := "manual", 40
		if artist == "same" {
			owner, plays = "alpha", 30
		}
		if artist == "stronger" {
			plays = 50
		}
		if artist == "cached" || artist == "weaker" || artist == "quote'_%" {
			plays = 30
		}
		seedTestSQL(t, a, `INSERT INTO crowns VALUES(?,?,?,?,?)`, "seed-guild", artist, owner, plays, 100)
	}
	seedTestListens(t, a, ctx, "2", "manual", "cached", 50, false)
	got := a.seedCrowns(ctx, "1", "crownseeder", "")
	if !strings.Contains(got.content, "Seeded 2") {
		t.Fatalf("seed: %+v", got)
	}
	seedTestCount(t, a, 4, `SELECT COUNT(*) FROM crowns WHERE claimed_at=100`)
	seedTestCount(t, a, 2, `SELECT COUNT(*) FROM crown_history WHERE previous_username='manual' AND username='alpha'`)
	got = a.seedCrowns(ctx, "1", "killallseededcrowns", "")
	if !strings.Contains(got.content, "Removed 2") {
		t.Fatalf("cleanup: %+v", got)
	}
	seedTestCount(t, a, 4, "SELECT COUNT(*) FROM crowns")
	seedTestCount(t, a, 2, "SELECT COUNT(*) FROM crown_history")
}

func TestSeedCrownsCleanupRejectsStaleMarkers(t *testing.T) {
	a, ctx := seedTestApp(t)
	for _, artist := range []string{"seed", "changed", "roundtrip", "updated", "history-reset"} {
		seedTestListens(t, a, ctx, "1", "alpha", artist, 31, true)
	}
	if got := a.seedCrowns(ctx, "1", "crownseeder", ""); !strings.Contains(got.content, "Seeded 5") {
		t.Fatalf("seed: %+v", got)
	}
	seedTestSQL(t, a, `UPDATE crowns SET username='manual' WHERE artist='changed'`)
	seedTestSQL(t, a, `UPDATE crowns SET plays=32 WHERE artist='updated'`)
	seedTestSQL(t, a, `INSERT INTO crown_history VALUES(?,?,?,?,?,?)`, "seed-guild", "roundtrip", "manual", "alpha", 32, time.Now().Unix())
	seedTestSQL(t, a, `INSERT INTO crown_history VALUES(?,?,?,?,?,?)`, "seed-guild", "roundtrip", "alpha", "manual", 31, time.Now().Unix())
	seedTestSQL(t, a, `DELETE FROM crown_history WHERE artist='history-reset'`)
	seedTestSQL(t, a, `INSERT INTO crowns VALUES(?,?,?,?,?)`, "other-guild", "seed", "alpha", 31, 100)
	seedTestSQL(t, a, `INSERT INTO preferences SELECT ?,name,value FROM preferences WHERE owner=? AND name=?`, "guild:other-guild", "guild:seed-guild", crownSeedPrefix+"seed")
	seedTestSQL(t, a, `INSERT INTO preferences VALUES(?,?,?)`, "guild:seed-guild", crownSeedPrefix+"corrupt", "invalid json")
	if got := a.seedCrowns(ctx, "1", "killallseededcrowns", ""); !strings.Contains(got.content, "Removed 1") {
		t.Fatalf("cleanup: %+v", got)
	}
	seedTestCount(t, a, 4, `SELECT COUNT(*) FROM crowns WHERE guild_id='seed-guild'`)
	seedTestCount(t, a, 1, `SELECT COUNT(*) FROM crowns WHERE guild_id='other-guild'`)
	seedTestCount(t, a, 0, `SELECT COUNT(*) FROM preferences WHERE owner='guild:seed-guild' AND name LIKE 'crownseed:%'`)
	seedTestCount(t, a, 1, `SELECT COUNT(*) FROM preferences WHERE owner='guild:other-guild'`)
}

func TestSeedCrownHistoryScopedAndOrdered(t *testing.T) {
	a, ctx := seedTestApp(t)
	artist := "artist'_%"
	seedTestSQL(t, a, `INSERT INTO crown_history VALUES(?,?,?,?,?,?)`, "seed-guild", artist, "alpha", "", 31, 100)
	seedTestSQL(t, a, `INSERT INTO crown_history VALUES(?,?,?,?,?,?)`, "seed-guild", artist, "beta", "alpha", 32, 100)
	seedTestSQL(t, a, `INSERT INTO crown_history VALUES(?,?,?,?,?,?)`, "other", artist, "outsider", "", 99, 101)
	member := context.WithValue(ctx, commandContextKey{}, commandContext{guild: "seed-guild"})
	got := a.seedCrowns(member, "unlinked", "crownhistory", strings.ToUpper(artist))
	if len(got.embeds) != 1 {
		t.Fatalf("history: %+v", got)
	}
	description := got.embeds[0].Description
	if strings.Contains(description, "outsider") || !strings.Contains(description, "Unclaimed → **alpha**") || strings.Index(description, "**beta**") > strings.Index(description, "**alpha**") {
		t.Fatalf("wrong transitions: %s", description)
	}
	for _, artist := range []string{"", "unknown"} {
		if got := a.seedCrowns(member, "1", "crownhistory", artist); got.content == "" {
			t.Fatalf("missing empty history response: %+v", got)
		}
	}
}

func TestSeedCrownsAwardsRollback(t *testing.T) {
	a, ctx := seedTestApp(t)
	seedTestListens(t, a, ctx, "1", "alpha", "artist", 31, true)
	seedTestSQL(t, a, `CREATE TRIGGER fail_seed BEFORE INSERT ON preferences WHEN NEW.name LIKE 'crownseed:%' BEGIN SELECT RAISE(ABORT,'seed failure'); END`)
	a.seedCrowns(ctx, "1", "crownseeder", "")
	seedTestCount(t, a, 0, "SELECT COUNT(*) FROM crowns")
	seedTestCount(t, a, 0, "SELECT COUNT(*) FROM crown_history")
	seedTestCount(t, a, 0, `SELECT COUNT(*) FROM preferences WHERE name LIKE 'crownseed:%'`)
}

func TestSeedCrownsCleanupRollback(t *testing.T) {
	a, ctx := seedTestApp(t)
	seedTestListens(t, a, ctx, "1", "alpha", "artist", 31, true)
	a.seedCrowns(ctx, "1", "crownseeder", "")
	seedTestSQL(t, a, `CREATE TRIGGER fail_cleanup BEFORE DELETE ON preferences WHEN OLD.name LIKE 'crownseed:%' BEGIN SELECT RAISE(ABORT,'cleanup failure'); END`)
	a.seedCrowns(ctx, "1", "killallseededcrowns", "")
	seedTestCount(t, a, 1, "SELECT COUNT(*) FROM crowns")
	seedTestCount(t, a, 1, "SELECT COUNT(*) FROM crown_history")
	seedTestCount(t, a, 1, `SELECT COUNT(*) FROM preferences WHERE name LIKE 'crownseed:%'`)
}
