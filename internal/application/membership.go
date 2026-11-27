package application

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

// Serialize snapshots and gateway mutations so a leave received during a refresh
// is applied after the snapshot, rather than resurrecting a departed member.
var membershipMu sync.Mutex

// refreshMembers requires the caller's server-management context. Register the
// command in the dispatcher and pass the interaction/message context through.
// Discord requires the privileged SERVER MEMBERS intent for GetMembers.
func (a *application) refreshMembers(ctx context.Context, client *bot.Client, guild string) commandReply {
	caller, _ := ctx.Value(commandContextKey{}).(commandContext)
	if guild == "" {
		return commandReply{content: "This command is only available in a server."}
	}
	if !caller.manager || caller.guild != guild {
		return commandReply{content: "Server management permissions are required."}
	}
	guildID, err := snowflake.Parse(guild)
	if err != nil || guildID == 0 {
		return commandReply{content: "Invalid Discord server ID."}
	}
	if client == nil || client.Rest == nil {
		return commandReply{content: "Discord client is unavailable."}
	}
	membershipMu.Lock()
	defer membershipMu.Unlock()
	members, err := fetchGuildMembers(ctx, client.Rest, guildID)
	if err != nil {
		slog.Warn("refresh guild members", "guild", guild, "error", err)
		return commandReply{content: "Could not fetch all server members; membership was not changed. Enable the Server Members intent and try again."}
	}
	if err = a.replaceGuildMembers(ctx, guild, members); err != nil {
		return storageFailure(err)
	}
	return commandReply{content: fmt.Sprintf("Refreshed %d server members and their roles.", len(members))}
}

func fetchGuildMembers(ctx context.Context, api rest.Rest, guild snowflake.ID) ([]discord.Member, error) {
	var members []discord.Member
	var after snowflake.ID
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		page, err := api.GetMembers(guild, 1000, after, rest.WithCtx(ctx))
		if err != nil {
			return nil, err
		}
		if len(page) > 1000 {
			return nil, fmt.Errorf("oversized member page")
		}
		// Discord returns members in ascending user-ID order. Reject malformed
		// or repeated pages rather than interpreting them as a complete roster.
		for _, member := range page {
			if member.User.ID <= after {
				return nil, fmt.Errorf("member pagination did not advance")
			}
			after = member.User.ID
			members = append(members, member)
		}
		if len(page) < 1000 {
			return members, nil
		}
	}
}

func saveGuildMember(ctx context.Context, tx *sql.Tx, guild string, member discord.Member) error {
	id := member.User.ID.String()
	// Membership/role changes are not evidence of listening or command activity.
	if _, err := tx.ExecContext(ctx, `INSERT INTO guild_members(guild_id,discord_id,active_at) VALUES(?,?,0) ON CONFLICT(guild_id,discord_id) DO NOTHING`, guild, id); err != nil {
		return err
	}
	roles := make([]string, len(member.RoleIDs))
	for i, role := range member.RoleIDs {
		roles[i] = role.String()
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO preferences(owner,name,value) VALUES(?,'roles',?) ON CONFLICT(owner,name) DO UPDATE SET value=excluded.value`, "member:"+guild+":"+id, strings.Join(roles, " "))
	return err
}

func removeGuildMember(ctx context.Context, tx *sql.Tx, guild, id string) error {
	// Crowns belong to a linked username, but membership belongs to Discord IDs.
	// Keep a crown if another current member still represents that account.
	_, err := tx.ExecContext(ctx, `DELETE FROM guild_members WHERE guild_id=? AND discord_id=?`, guild, id)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM preferences WHERE owner=?`, "member:"+guild+":"+id); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM crowns WHERE guild_id=? AND username IN (SELECT username FROM accounts WHERE discord_id=?) AND NOT EXISTS(SELECT 1 FROM accounts a JOIN guild_members m ON m.discord_id=a.discord_id WHERE m.guild_id=? AND a.username=crowns.username)`, guild, id, guild)
	return err
}

func (a *application) replaceGuildMembers(ctx context.Context, guild string, members []discord.Member) error {
	tx, err := a.store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	present := make(map[string]bool, len(members))
	for _, member := range members {
		if err = saveGuildMember(ctx, tx, guild, member); err != nil {
			return err
		}
		present[member.User.ID.String()] = true
	}
	rows, err := tx.QueryContext(ctx, `SELECT discord_id FROM guild_members WHERE guild_id=?`, guild)
	if err != nil {
		return err
	}
	var departed []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			break
		}
		if !present[id] {
			departed = append(departed, id)
		}
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return err
	}
	for _, id := range departed {
		if err = removeGuildMember(ctx, tx, guild, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// membershipEvent gives gateway writes a bounded lifetime and a transaction.
func (a *application) membershipEvent(guild string, change func(context.Context, *sql.Tx) error) {
	membershipMu.Lock()
	defer membershipMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	tx, err := a.store.db.BeginTx(ctx, nil)
	if err == nil {
		defer tx.Rollback()
		err = change(ctx, tx)
		if err == nil {
			err = tx.Commit()
		}
	}
	if err != nil {
		slog.Error("persist guild membership event", "guild", guild, "error", err)
	}
}

func (a *application) onMemberJoin(event *events.GuildMemberJoin) {
	a.membershipEvent(event.GuildID.String(), func(ctx context.Context, tx *sql.Tx) error {
		return saveGuildMember(ctx, tx, event.GuildID.String(), event.Member)
	})
}

func (a *application) onMemberUpdate(event *events.GuildMemberUpdate) {
	a.membershipEvent(event.GuildID.String(), func(ctx context.Context, tx *sql.Tx) error {
		return saveGuildMember(ctx, tx, event.GuildID.String(), event.Member)
	})
}

func (a *application) onMemberLeave(event *events.GuildMemberLeave) {
	a.membershipEvent(event.GuildID.String(), func(ctx context.Context, tx *sql.Tx) error {
		return removeGuildMember(ctx, tx, event.GuildID.String(), event.User.ID.String())
	})
}

// GuildLeave is distinct from GuildUnavailable: temporary outages must not
// erase server state. Only guild-scoped data is removed when the bot leaves.
func (a *application) onGuildLeave(event *events.GuildLeave) {
	guild := event.GuildID.String()
	a.membershipEvent(guild, func(ctx context.Context, tx *sql.Tx) error {
		for _, table := range []string{"guild_members", "crowns", "crown_history", "autoposters"} {
			if _, err := tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE guild_id=?", guild); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM preferences WHERE owner=? OR substr(owner,1,length(?))=?`, "guild:"+guild, "member:"+guild+":", "member:"+guild+":")
		return err
	})
}
