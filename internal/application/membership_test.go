package application

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

type membershipAPI struct {
	rest.Rest
	get func(snowflake.ID, int, snowflake.ID) ([]discord.Member, error)
}

func (m membershipAPI) GetMembers(g snowflake.ID, n int, after snowflake.ID, _ ...rest.RequestOpt) ([]discord.Member, error) {
	return m.get(g, n, after)
}

func membershipApp(t *testing.T) *application {
	t.Helper()
	s, err := openStore(filepath.Join(t.TempDir(), "membership.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.db.Close() })
	return &application{store: s}
}

func membershipExec(t *testing.T, a *application, query string, args ...any) {
	t.Helper()
	if _, err := a.store.db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func membershipCount(t *testing.T, a *application, query string, want int) {
	t.Helper()
	var got int
	if err := a.store.db.QueryRow(query).Scan(&got); err != nil || got != want {
		t.Fatalf("%s: got %d, want %d, error %v", query, got, want, err)
	}
}

func membershipUser(id snowflake.ID, roles ...snowflake.ID) discord.Member {
	return discord.Member{User: discord.User{ID: id}, RoleIDs: roles}
}

func membershipManager() context.Context {
	return context.WithValue(context.Background(), commandContextKey{}, commandContext{guild: "42", manager: true})
}

func TestMembershipRefreshPaginationAndAuthoritativeRoles(t *testing.T) {
	a := membershipApp(t)
	membershipExec(t, a, `INSERT INTO guild_members VALUES('42','1',123),('42','2000',456),('43','2000',789)`)
	membershipExec(t, a, `INSERT INTO accounts VALUES('2000','departed')`)
	membershipExec(t, a, `INSERT INTO crowns VALUES('42','artist','departed',10,1),('43','artist','departed',10,1)`)
	membershipExec(t, a, `INSERT INTO preferences VALUES('member:42:1','roles','99'),('member:42:2000','roles','99')`)
	calls := 0
	api := membershipAPI{get: func(g snowflake.ID, limit int, after snowflake.ID) ([]discord.Member, error) {
		calls++
		if g != 42 || limit != 1000 {
			t.Fatalf("unexpected request %d %d", g, limit)
		}
		if calls == 1 {
			if after != 0 {
				t.Fatal("initial cursor")
			}
			page := make([]discord.Member, 1000)
			for i := range page {
				page[i] = membershipUser(snowflake.ID(i + 1))
			}
			return page, nil
		}
		if after != 1000 {
			t.Fatalf("cursor %d", after)
		}
		return []discord.Member{membershipUser(1001, 7, 8)}, nil
	}}
	reply := a.refreshMembers(membershipManager(), &bot.Client{Rest: api}, "42")
	if !strings.Contains(reply.content, "1001") || calls != 2 {
		t.Fatalf("%+v calls %d", reply, calls)
	}
	membershipCount(t, a, `SELECT COUNT(*) FROM guild_members WHERE guild_id='42'`, 1001)
	membershipCount(t, a, `SELECT active_at FROM guild_members WHERE guild_id='42' AND discord_id='1'`, 123)
	membershipCount(t, a, `SELECT active_at FROM guild_members WHERE guild_id='42' AND discord_id='1001'`, 0)
	if roles := a.store.preference(context.Background(), "member:42:1", "roles"); roles != "" {
		t.Fatal(roles)
	}
	if roles := a.store.preference(context.Background(), "member:42:1001", "roles"); roles != "7 8" {
		t.Fatal(roles)
	}
	membershipCount(t, a, `SELECT COUNT(*) FROM preferences WHERE owner='member:42:2000'`, 0)
	membershipCount(t, a, `SELECT COUNT(*) FROM crowns WHERE guild_id='42'`, 0)
	membershipCount(t, a, `SELECT COUNT(*) FROM crowns WHERE guild_id='43'`, 1)
	membershipCount(t, a, `SELECT COUNT(*) FROM accounts`, 1)
}

func TestMembershipRefreshFailureAndAuthorization(t *testing.T) {
	for _, mode := range []string{"partial", "repeated", "cancelled", "denied", "wrong-guild"} {
		t.Run(mode, func(t *testing.T) {
			a := membershipApp(t)
			membershipExec(t, a, `INSERT INTO guild_members VALUES('42','9999',12)`)
			membershipExec(t, a, `INSERT INTO preferences VALUES('member:42:9999','roles','5')`)
			calls := 0
			api := membershipAPI{get: func(_ snowflake.ID, _ int, after snowflake.ID) ([]discord.Member, error) {
				calls++
				if after > 0 && mode == "partial" {
					return nil, errors.New("Discord failed")
				}
				page := make([]discord.Member, 1000)
				for i := range page {
					page[i] = membershipUser(snowflake.ID(i+1), 9)
				}
				return page, nil
			}}
			ctx := membershipManager()
			if mode == "denied" {
				ctx = context.Background()
			}
			if mode == "wrong-guild" {
				ctx = context.WithValue(ctx, commandContextKey{}, commandContext{guild: "43", manager: true})
			}
			if mode == "cancelled" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			a.refreshMembers(ctx, &bot.Client{Rest: api}, "42")
			if (mode == "denied" || mode == "wrong-guild" || mode == "cancelled") && calls != 0 {
				t.Fatal("unexpected API call")
			}
			membershipCount(t, a, `SELECT COUNT(*) FROM guild_members`, 1)
			if got := a.store.preference(context.Background(), "member:42:9999", "roles"); got != "5" {
				t.Fatal(got)
			}
		})
	}
}

func TestMembershipTransactionRollback(t *testing.T) {
	a := membershipApp(t)
	membershipExec(t, a, `INSERT INTO guild_members VALUES('42','9',12)`)
	membershipExec(t, a, `CREATE TRIGGER fail_remove BEFORE DELETE ON guild_members BEGIN SELECT RAISE(ABORT,'test failure'); END`)
	if err := a.replaceGuildMembers(context.Background(), "42", []discord.Member{membershipUser(1, 2)}); err == nil {
		t.Fatal("expected rollback")
	}
	membershipCount(t, a, `SELECT COUNT(*) FROM guild_members WHERE discord_id='9'`, 1)
	membershipCount(t, a, `SELECT COUNT(*) FROM guild_members WHERE discord_id='1'`, 0)
	membershipCount(t, a, `SELECT COUNT(*) FROM preferences`, 0)
}

func TestMembershipEmptyRosterAndSharedAccount(t *testing.T) {
	a := membershipApp(t)
	membershipExec(t, a, `INSERT INTO accounts VALUES('1','shared'),('2','shared')`)
	membershipExec(t, a, `INSERT INTO guild_members VALUES('42','1',12),('42','2',13)`)
	membershipExec(t, a, `INSERT INTO crowns VALUES('42','artist','shared',10,1)`)
	a.onMemberLeave(&events.GuildMemberLeave{GuildID: 42, User: discord.User{ID: 1}})
	membershipCount(t, a, `SELECT COUNT(*) FROM crowns`, 1)
	api := membershipAPI{get: func(_ snowflake.ID, _ int, _ snowflake.ID) ([]discord.Member, error) {
		return nil, nil
	}}
	reply := a.refreshMembers(membershipManager(), &bot.Client{Rest: api}, "42")
	if !strings.Contains(reply.content, "Refreshed 0") {
		t.Fatal(reply.content)
	}
	membershipCount(t, a, `SELECT COUNT(*) FROM guild_members`, 0)
	membershipCount(t, a, `SELECT COUNT(*) FROM crowns`, 0)
	membershipCount(t, a, `SELECT COUNT(*) FROM accounts`, 2)
}

func TestMembershipEventsAndGuildRemoval(t *testing.T) {
	a := membershipApp(t)
	member := &events.GenericGuildMember{GuildID: 42, Member: membershipUser(1, 5)}
	a.onMemberJoin(&events.GuildMemberJoin{GenericGuildMember: member})
	membershipExec(t, a, `UPDATE guild_members SET active_at=123`)
	member.Member = membershipUser(1)
	a.onMemberUpdate(&events.GuildMemberUpdate{GenericGuildMember: member})
	membershipCount(t, a, `SELECT active_at FROM guild_members`, 123)
	if got := a.store.preference(context.Background(), "member:42:1", "roles"); got != "" {
		t.Fatal(got)
	}
	membershipExec(t, a, `INSERT INTO accounts VALUES('1','listener')`)
	membershipExec(t, a, `INSERT INTO crowns VALUES('42','artist','listener',10,1)`)
	a.onMemberLeave(&events.GuildMemberLeave{GuildID: 42, User: discord.User{ID: 1}})
	membershipCount(t, a, `SELECT COUNT(*) FROM crowns`, 0)
	membershipCount(t, a, `SELECT COUNT(*) FROM guild_members`, 0)
	membershipCount(t, a, `SELECT COUNT(*) FROM accounts`, 1)
	for _, guild := range []string{"42", "420"} {
		membershipExec(t, a, `INSERT INTO guild_members VALUES(?,'1',1)`, guild)
		membershipExec(t, a, `INSERT INTO crowns VALUES(?,'artist','listener',10,1)`, guild)
		membershipExec(t, a, `INSERT INTO crown_history VALUES(?,'artist','listener','previous',10,1)`, guild)
		membershipExec(t, a, `INSERT INTO autoposters VALUES(?,'2','daily','artists',1)`, guild)
		membershipExec(t, a, `INSERT INTO preferences VALUES(?,'roles','5'),(?,'prefix','!')`, "member:"+guild+":1", "guild:"+guild)
	}
	membershipExec(t, a, `INSERT INTO preferences VALUES('1','global','keep')`)
	membershipExec(t, a, `INSERT INTO listens VALUES('listener',1,'a','b','c',0)`)
	a.onGuildLeave(&events.GuildLeave{GenericGuild: &events.GenericGuild{GuildID: 42}})
	for _, table := range []string{"guild_members", "crowns", "crown_history", "autoposters"} {
		membershipCount(t, a, fmt.Sprintf("SELECT COUNT(*) FROM %s WHERE guild_id='42'", table), 0)
		membershipCount(t, a, fmt.Sprintf("SELECT COUNT(*) FROM %s WHERE guild_id='420'", table), 1)
	}
	membershipCount(t, a, `SELECT COUNT(*) FROM preferences`, 3)
	membershipCount(t, a, `SELECT COUNT(*) FROM accounts`, 1)
	membershipCount(t, a, `SELECT COUNT(*) FROM listens`, 1)
	if _, err := a.store.username(context.Background(), "1"); errors.Is(err, sql.ErrNoRows) {
		t.Fatal("account removed")
	}
}
