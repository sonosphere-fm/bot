package application

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/gateway"
)

// Parent wiring (these helpers are opt-in; defining them does not install them):
//
//  1. In main.go build opts containing the existing gateway/message/command/
//     component options, using gateway.WithIntents(membershipIntents(intents)...).
//     Then opts = append(opts, app.membershipClientOptions()...) and pass
//     disgo.New(token, opts...). Do not add a GuildUnavailable cleanup listener.
//  2. In registry.go append membershipCommands to allCommands' groups. Ensure
//     the global slash-command total remains within Discord's 100-command cap.
//     acceptsOptions should return false for refreshmembers; it takes no args.
//  3. In execute, after both disabled-command checks and before isGuildCommand:
//
//     if reply, handled := a.membershipCommand(ctx, command); handled {
//         return reply
//     }
//
//  4. Replace both commands.go observeMember calls with observeGuildActivity
//     and log returned errors. For text commands, call observeBotActivity after
//     parseMention succeeds; for slash commands call it after building caller
//     context. Also call it when checkGuess accepts a game response, if desired.
//     Log its returned error too. Remove the bot-active write in the legacy
//     observeMember before any other production caller can use that helper.
//  5. Use a five-minute command timeout for refreshmembers in BOTH handlers;
//     retain the existing slash defer and clientContextKey/commandContextKey.
//     Register the updated slash commands through the normal deployment path.
//
// Limits: REST pagination is not a point-in-time Discord snapshot. membershipMu
// serializes local writes, but cannot recover missed gateway events or impose
// gateway sequence order on concurrently dispatched listener goroutines. A
// reconnect/resume failure needs another full refresh; no startup backfill or
// automatic resync is installed here. While a refresh holds membershipMu, other
// guilds' membership writes also wait. The old observeMember bypasses that lock;
// replace its production calls as above. Membership/role events preserve activity
// timestamps, and fetching a roster supplies no historical activity information.

// membershipIntents preserves the caller's intents and adds the intents needed
// for member mutations and genuine guild leaves (not temporary unavailability).
// Enable Server Members Intent in the Discord developer portal as well.
func membershipIntents(intents []gateway.Intents) []gateway.Intents {
	result := append([]gateway.Intents(nil), intents...)
	return append(result, gateway.IntentGuilds, gateway.IntentGuildMembers)
}

// membershipClientOptions must be appended to the options passed to disgo.New.
// Apply gateway.WithIntents(membershipIntents(intents)...) separately, retaining
// the application's message, command and component listeners.
func (a *application) membershipClientOptions() []bot.ConfigOpt {
	return []bot.ConfigOpt{
		bot.WithEventListenerFunc(a.onMemberJoin),
		bot.WithEventListenerFunc(a.onMemberUpdate),
		bot.WithEventListenerFunc(a.onMemberLeave),
		bot.WithEventListenerFunc(a.onGuildLeave),
	}
}

// Add this definition to allCommands, then route execute through
// membershipCommand AFTER channel/server disabled-command checks and BEFORE
// linked-account lookup or generic guild-command dispatch. Neither a linked
// music account nor an argument is required. Slash handlers should defer first
// and give refreshmembers a longer context (for example five minutes).
var membershipCommands = []commandDefinition{
	{"refreshmembers", "Refresh this server's complete member list and roles (server managers only)."},
}

func (a *application) membershipCommand(ctx context.Context, command string) (commandReply, bool) {
	if command != "refreshmembers" {
		return commandReply{}, false
	}
	caller, _ := ctx.Value(commandContextKey{}).(commandContext)
	client, _ := ctx.Value(clientContextKey{}).(*bot.Client)
	return a.refreshMembers(ctx, client, caller.guild), true
}

// observeGuildActivity replaces observeMember for human guild messages and
// guild command invocations. It deliberately does not update bot-active.
// A nil roles slice means unknown; an empty non-nil slice clears cached roles.
func (a *application) observeGuildActivity(ctx context.Context, guild, id string) error {
	if guild == "" || id == "" {
		return nil
	}
	membershipMu.Lock()
	defer membershipMu.Unlock()
	tx, err := a.store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = recordGuildActivity(ctx, tx, guild, id, time.Now().Unix()); err != nil {
		return err
	}
	return tx.Commit()
}

func recordGuildActivity(ctx context.Context, tx *sql.Tx, guild, id string, at int64) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO guild_members(guild_id,discord_id,active_at) VALUES(?,?,?) ON CONFLICT(guild_id,discord_id) DO UPDATE SET active_at=excluded.active_at`, guild, id, at)
	if err != nil {
		return err
	}
	caller, _ := ctx.Value(commandContextKey{}).(commandContext)
	if caller.guild != guild || caller.id != id || caller.roles == nil {
		return nil
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO preferences(owner,name,value) VALUES(?,'roles',?) ON CONFLICT(owner,name) DO UPDATE SET value=excluded.value`, "member:"+guild+":"+id, strings.Join(caller.roles, " "))
	return err
}

// observeBotActivity is called only after recognizing a bot command or a valid
// game guess, including in DMs. It does not imply membership in any guild.
func (a *application) observeBotActivity(ctx context.Context, id string) error {
	if id == "" {
		return nil
	}
	return a.store.setPreference(ctx, id, "bot-active", strconv.FormatInt(time.Now().Unix(), 10))
}
