package application

import (
	"context"
	"errors"
	"testing"
	"time"
)

func removalStore(t *testing.T) *accountStore {
	t.Helper()
	s, err := openStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.db.Close() })
	return s
}

func removalExec(t *testing.T, s *accountStore, query string, args ...any) {
	t.Helper()
	if _, err := s.db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func removalCount(t *testing.T, s *accountStore, query string, want int) {
	t.Helper()
	var got int
	if err := s.db.QueryRow(query).Scan(&got); err != nil || got != want {
		t.Errorf("%s: count=%d want=%d err=%v", query, got, want, err)
	}
}

func removalFixture(t *testing.T, s *accountStore) {
	t.Helper()
	removalExec(t, s, `
		INSERT INTO accounts VALUES('1','Cat'),('2','dog');
		INSERT INTO friends VALUES('1','dog'),('2','cat'),('2','fox');
		INSERT INTO preferences VALUES('1','session','fixture'),('2','session','other'),
			('member:g:1','roles','x'),('member:stale:1','roles','x'),
			('member:g:11','roles','y'),('guild:g','prefix','!');
		INSERT INTO guild_members VALUES('g','1',1),('g','2',1);
		INSERT INTO imported_listens VALUES('1',1,'A','B','T',1),('2',1,'A','B','T',1);
		INSERT INTO response_pages VALUES('a','1','{}','page',1),('b','2','{}','page',1);
		INSERT INTO game_scores VALUES('1','pixel',2),('2','pixel',3);
		INSERT INTO listens VALUES('Cat',1,'A','B','T',1),('dog',1,'A','B','T',1);
		INSERT INTO sync_state VALUES('Cat',1,0,1),('dog',1,0,1);
		INSERT INTO history_catchup VALUES('Cat',1,2),('dog',1,2);
		INSERT INTO history_jobs VALUES('Cat',1,''),('dog',1,'');
		INSERT INTO crowns VALUES('g','A','Cat',2,1),('g','B','dog',3,1);
		INSERT INTO crown_history VALUES('g','A','Cat','dog',2,1),
			('g','B','dog','Cat',3,1),('g','C','dog','fox',4,1);
		INSERT INTO featured_history VALUES('Cat','A','B','cover',1),('dog','A','B','cover',1);
		INSERT INTO games VALUES('channel','Cat','jumble','A','cover',0,1);
		INSERT INTO featured_webhooks VALUES('channel','fixture','fixture',1);
		INSERT INTO autoposters VALUES('g','channel','daily','album',1);
		INSERT INTO preferences VALUES('music-account:cat','music-scrobble:fixture','accepted'),
			('music-account:dog','music-scrobble:fixture','accepted'),
			('guild:g','crownseed:A','{"username":"Cat"}'),
			('guild:g','crownseed:B','{"username":"dog"}'),
			('guild:g','crownseed:broken','not json'),
			('guild:g','serverfeatured','{"frequency":"daily","channel_id":"channel","history":[{"username":"Cat"},{"username":"dog"}],"pending":[{"selection":{"username":"Cat"}},{"selection":{"username":"dog"}}]}');
	`)
}

func TestRemovalLifecycle(t *testing.T) {
	for _, shared := range []bool{false, true} {
		name := "unshared"
		if shared {
			name = "shared"
		}
		t.Run(name, func(t *testing.T) {
			s := removalStore(t)
			removalFixture(t, s)
			if shared {
				removalExec(t, s, "INSERT INTO accounts VALUES('3','cat')")
			}
			if ok, err := s.reserveJudge(context.Background(), "Cat", time.Now()); err != nil || !ok {
				t.Fatalf("judge fixture: ok=%v err=%v", ok, err)
			}
			removed, err := s.remove(context.Background(), "1")
			if err != nil || !removed {
				t.Fatalf("remove=%v err=%v", removed, err)
			}
			for _, table := range []string{"friends", "preferences", "imported_listens", "response_pages"} {
				removalCount(t, s, "SELECT COUNT(*) FROM "+table+" WHERE owner='1'", 0)
				want := 1
				if table == "friends" && shared {
					want = 2
				}
				removalCount(t, s, "SELECT COUNT(*) FROM "+table+" WHERE owner='2'", want)
			}
			for _, table := range []string{"accounts", "guild_members", "game_scores"} {
				removalCount(t, s, "SELECT COUNT(*) FROM "+table+" WHERE discord_id='1'", 0)
				removalCount(t, s, "SELECT COUNT(*) FROM "+table+" WHERE discord_id='2'", 1)
			}
			removalCount(t, s, "SELECT COUNT(*) FROM preferences WHERE owner IN ('member:g:1','member:stale:1')", 0)
			removalCount(t, s, "SELECT COUNT(*) FROM preferences WHERE owner='member:g:11'", 1)
			want := 0
			if shared {
				want = 1
			}
			for _, table := range []string{"listens", "sync_state", "history_catchup", "history_jobs",
				"crowns", "crown_history", "featured_history", "judge_usage"} {
				removalCount(t, s, "SELECT COUNT(*) FROM "+table+" WHERE lower(username)='cat'", want)
				if table != "judge_usage" {
					dogCount := 1
					if table == "crown_history" {
						dogCount = 2
					}
					removalCount(t, s, "SELECT COUNT(*) FROM "+table+" WHERE username='dog'", dogCount)
				}
			}
			removalCount(t, s, "SELECT COUNT(*) FROM crown_history WHERE previous_username='Cat'", want)
			removalCount(t, s, "SELECT COUNT(*) FROM preferences WHERE owner='music-account:cat'", want)
			removalCount(t, s, "SELECT COUNT(*) FROM preferences WHERE name='crownseed:A'", want)
			removalCount(t, s, "SELECT COUNT(*) FROM preferences WHERE name IN ('crownseed:B','crownseed:broken')", 2)
			removalCount(t, s, `SELECT json_array_length(value,'$.history') FROM preferences WHERE name='serverfeatured'`, want+1)
			removalCount(t, s, `SELECT json_array_length(value,'$.pending') FROM preferences WHERE name='serverfeatured'`, want+1)
			removalCount(t, s, `SELECT COUNT(*) FROM preferences WHERE name='serverfeatured'
				AND json_extract(value,'$.frequency')='daily' AND json_extract(value,'$.channel_id')='channel'`, 1)
			removalCount(t, s, "SELECT COUNT(*) FROM crown_history WHERE previous_username='fox'", 1)
			for _, table := range []string{"games", "featured_webhooks", "autoposters"} {
				removalCount(t, s, "SELECT COUNT(*) FROM "+table, 1)
			}
			if removed, err := s.remove(context.Background(), "1"); err != nil || removed {
				t.Fatalf("repeat remove=%v err=%v", removed, err)
			}
		})
	}
}

func TestRemovalUnlinkedAndLiteralMembership(t *testing.T) {
	s := removalStore(t)
	removalExec(t, s, `INSERT INTO preferences VALUES('1%_','x','x'),
		('member:g:1%_','roles','x'),('member:g:111','roles','keep');
		INSERT INTO game_scores VALUES('1%_','pixel',1);
		INSERT INTO friends VALUES('other','unknown')`)
	if removed, err := s.remove(context.Background(), "1%_"); err != nil || removed {
		t.Fatalf("unlinked remove=%v err=%v", removed, err)
	}
	removalCount(t, s, "SELECT COUNT(*) FROM preferences", 1)
	removalCount(t, s, "SELECT COUNT(*) FROM game_scores", 0)
	removalCount(t, s, "SELECT COUNT(*) FROM friends", 1)
}

func TestRemovalRollback(t *testing.T) {
	s := removalStore(t)
	removalFixture(t, s)
	removalExec(t, s, `CREATE TRIGGER reject_removal BEFORE DELETE ON featured_history
		BEGIN SELECT RAISE(ABORT,'fixture failure'); END`)
	if removed, err := s.remove(context.Background(), "1"); err == nil || removed {
		t.Fatalf("failed removal=%v err=%v", removed, err)
	}
	for _, table := range []string{"accounts", "guild_members", "game_scores"} {
		removalCount(t, s, "SELECT COUNT(*) FROM "+table+" WHERE discord_id='1'", 1)
	}
	removalCount(t, s, "SELECT COUNT(*) FROM preferences WHERE owner='member:g:1'", 1)
	removalCount(t, s, "SELECT COUNT(*) FROM friends", 3)
	removalCount(t, s, "SELECT COUNT(*) FROM listens", 2)
	removalCount(t, s, "SELECT COUNT(*) FROM history_jobs", 2)
}

func TestRemovalWaitsForHistoryWithoutHoldingConnection(t *testing.T) {
	s := removalStore(t)
	removalFixture(t, s)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	unlock, err := lockHistory(ctx, historyLockKey{s.db, "Cat"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if unlock != nil {
			unlock()
		}
	}()
	done := make(chan error, 1)
	go func() {
		removed, err := s.remove(ctx, "1")
		if err == nil && !removed {
			err = errors.New("account was not removed")
		}
		done <- err
	}()
	// Wait until removal has reached the history lock, without timing sleeps.
	for {
		historyLocks.Lock()
		entry := historyLocks.entries[historyLockKey{s.db, "Cat"}]
		waiting := entry != nil && entry.refs == 2
		historyLocks.Unlock()
		if waiting {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("removal did not wait: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(time.Millisecond):
		}
	}
	// Model the active sync's final commit while removal is waiting.
	state := historyState{before: 1, complete: true}
	if _, err := s.commitHistory(ctx, "Cat", historyFixture(1), &state); err != nil {
		t.Fatal(err)
	}
	unlock()
	unlock = nil
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	removalCount(t, s, "SELECT COUNT(*) FROM listens WHERE username='Cat'", 0)
	removalCount(t, s, "SELECT COUNT(*) FROM sync_state WHERE username='Cat'", 0)
	removalCount(t, s, "SELECT COUNT(*) FROM history_jobs WHERE username='Cat'", 0)
}

func TestRemovalCanceledHistoryWait(t *testing.T) {
	s := removalStore(t)
	removalFixture(t, s)
	unlock, err := lockHistory(context.Background(), historyLockKey{s.db, "Cat"})
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if removed, err := s.remove(ctx, "1"); removed || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("canceled remove=%v err=%v", removed, err)
	}
	removalCount(t, s, "SELECT COUNT(*) FROM accounts WHERE discord_id='1'", 1)
}
