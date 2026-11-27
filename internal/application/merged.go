package application

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/snowflake/v2"

	framework "sono-bot/internal/bot"
	"sono-bot/internal/commands"
	index "sono-bot/internal/store"
)

var mergedBots sync.Map // *application -> *framework.Bot

func (a *application) startMerged() (*framework.Bot, error) {
	st, err := index.Attach(a.store.db)
	if err != nil {
		return nil, err
	}
	if _, err := a.store.db.Exec(`CREATE TRIGGER IF NOT EXISTS merged_account_removed
	 AFTER DELETE ON accounts BEGIN
	 DELETE FROM users WHERE discord_id=CAST(old.discord_id AS INTEGER);
	 DELETE FROM user_artists WHERE user_id=CAST(old.discord_id AS INTEGER);
	 DELETE FROM user_albums WHERE user_id=CAST(old.discord_id AS INTEGER);
	 DELETE FROM user_tracks WHERE user_id=CAST(old.discord_id AS INTEGER);
	 DELETE FROM guild_users WHERE user_id=CAST(old.discord_id AS INTEGER);
	 DELETE FROM indexed_friends WHERE user_id=CAST(old.discord_id AS INTEGER);
	 DELETE FROM indexed_crowns WHERE user_id=CAST(old.discord_id AS INTEGER);
	 DELETE FROM shortcuts WHERE user_id=CAST(old.discord_id AS INTEGER);
	 END;
	 CREATE TRIGGER IF NOT EXISTS merged_account_switched
	 AFTER UPDATE OF username ON accounts WHEN old.username<>new.username BEGIN
	 DELETE FROM user_artists WHERE user_id=CAST(old.discord_id AS INTEGER);
	 DELETE FROM user_albums WHERE user_id=CAST(old.discord_id AS INTEGER);
	 DELETE FROM user_tracks WHERE user_id=CAST(old.discord_id AS INTEGER);
	 UPDATE users SET username=new.username,last_indexed=0
	 WHERE discord_id=CAST(old.discord_id AS INTEGER);
	 END;`); err != nil {
		return nil, err
	}
	if base := strings.TrimRight(os.Getenv("SONOSPHERE_BASE_URL"), "/"); base != "" {
		a.music.endpoint = base + "/2.0/"
	}
	client := a.music.apiClient()
	b := framework.New(framework.Config{Prefix: envDefault("SONOSBOT_PREFIX", ".")}, client, st, slog.Default())
	commands.All(b)
	for _, command := range b.Commands() {
		canonical := command.Name
		if mapped, ok := mergedCanonical[canonical]; ok {
			canonical = mapped
		}
		if !knownCommand(canonical) {
			continue
		}
		for _, alias := range command.Aliases {
			if _, exists := commandAliases[alias]; !exists && !knownCommand(alias) {
				commandAliases[alias] = canonical
			}
		}
	}
	mergedBots.Store(a, b)
	return b, nil
}

func envDefault(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func (a *application) mergedBot() *framework.Bot {
	value, ok := mergedBots.Load(a)
	if !ok {
		return nil
	}
	return value.(*framework.Bot)
}

// Existing commands keep their history/import semantics. Every imported variant
// is also available as `live COMMAND`, with its original typed text parser.
func (a *application) mergedCommand(ctx context.Context, owner, name, argument string) (commandReply, bool) {
	b := a.mergedBot()
	if b == nil {
		return commandReply{}, false
	}
	switch name {
	case "similar", "whoknowsgenre", "sonosphere", "serversettings":
	case "live":
		name, argument, _ = strings.Cut(strings.TrimSpace(argument), " ")
		if name == "" {
			return commandReply{content: "Use live COMMAND [options] for API-backed Sonosphere commands; live help lists them."}, true
		}
	default:
		return commandReply{}, false
	}
	cmd, ok := b.Lookup(name)
	if !ok {
		return commandReply{content: "Unknown live command. Use live help."}, true
	}
	name = cmd.Name
	if strings.EqualFold(strings.TrimSpace(argument), "help") {
		argument, name = name, "help"
	}
	if reason := a.commandRestriction(ctx, name); reason != "" {
		return commandReply{content: reason}, true
	}
	// Account lifecycle and administration always use the existing canonical
	// storage so imported commands cannot fork links or bypass role restrictions.
	if mapped, ok := mergedCanonical[name]; ok {
		return a.execute(ctx, owner, mapped, argument), true
	}
	if name == "serversettings" {
		return a.settingsOverview(ctx, owner, "server"), true
	}
	if err := a.syncMergedState(ctx); err != nil {
		return storageFailure(err), true
	}
	caller, _ := ctx.Value(commandContextKey{}).(commandContext)
	id, err := snowflake.Parse(owner)
	if err != nil {
		return commandReply{content: "A valid Discord account is required."}, true
	}
	if _, err := a.store.username(ctx, owner); err == nil {
		b.MarkRegistered(int64(id), true)
	}
	in := framework.Invocation{Author: discord.User{ID: id, Username: owner}, Raw: argument, Manager: caller.manager}
	if caller.guild != "" {
		in.GuildID, _ = snowflake.Parse(caller.guild)
	}
	if caller.channel != "" {
		in.ChannelID, _ = snowflake.Parse(caller.channel)
	}
	response, err := b.Invoke(ctx, name, in)
	if err != nil {
		var userError *framework.UserError
		if errors.As(err, &userError) {
			return commandReply{content: userError.Msg}, true
		}
		if errors.Is(err, framework.ErrNotRegistered) {
			return commandReply{content: "Link your account with /login first."}, true
		}
		return apiFailure(err), true
	}
	reply := commandReply{content: response.Content, embeds: response.Embeds, components: response.Components}
	for _, file := range response.Files {
		data, err := io.ReadAll(file.Reader)
		if err != nil {
			return commandReply{content: "Could not read generated image."}, true
		}
		reply.files = append(reply.files, generatedFile{name: file.Name, data: bytes.Clone(data)})
	}
	return reply, true
}

var mergedCanonical = map[string]string{
	"login": "login", "remove": "remove", "update": "update", "u": "update", "index": "update",
	"settings": "settings", "mode": "mode", "md": "mode", "fmmode": "mode",
	"refreshmembers": "refreshmembers", "refreshserver": "refreshmembers",
	"shortcuts": "shortcuts", "sc": "shortcuts", "userreactions": "userreactions", "ur": "userreactions",
	"prefix": "prefix", "block": "block", "unblock": "unblock", "blockedmembers": "blockedmembers",
	"togglecommand": "toggleservercommand", "serverreactions": "serverreactions",
	"crowns": "crowns", "crown": "crown", "crownleaderboard": "crownleaderboard",
	"togglecrowns": "togglecrowns", "crownthreshold": "crownthreshold", "killcrown": "killcrown",
	"killallcrowns": "killallcrowns", "removeusercrowns": "removeusercrowns", "crownblock": "crownblock",
	"jumble": "jumble", "pixel": "pixel", "addfriends": "addfriend", "removefriends": "removefriend",
	"love": "love", "unlove": "unlove", "scrobble": "scrobble",
	"removeallfriends": "removeallfriends",
	"whoknows":         "whoknows", "whoknowsalbum": "whoknowsalbum", "whoknowstrack": "whoknowstrack",
	"globalwhoknows": "globalwhoknows", "globalwhoknowsalbum": "globalwhoknowsalbum", "globalwhoknowstrack": "globalwhoknowstrack",
	"serverartists": "serverartists", "serveralbums": "serveralbums", "servertracks": "servertracks",
}

// Derive the imported read model transactionally from canonical account data.
// Private imports never enter the API index; canonical commands retain full
// history and import-aware statistics.
func (a *application) syncMergedState(ctx context.Context) error {
	tx, err := a.store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	statements := []string{
		`DELETE FROM users WHERE NOT EXISTS(SELECT 1 FROM accounts a WHERE a.discord_id=CAST(users.discord_id AS TEXT))`,
		`DELETE FROM user_artists WHERE user_id NOT IN(SELECT discord_id FROM users)`,
		`DELETE FROM user_albums WHERE user_id NOT IN(SELECT discord_id FROM users)`,
		`DELETE FROM user_tracks WHERE user_id NOT IN(SELECT discord_id FROM users)`,
		`DELETE FROM user_artists WHERE user_id IN(SELECT u.discord_id FROM users u JOIN accounts a ON a.discord_id=CAST(u.discord_id AS TEXT) WHERE u.username<>a.username)`,
		`DELETE FROM user_albums WHERE user_id IN(SELECT u.discord_id FROM users u JOIN accounts a ON a.discord_id=CAST(u.discord_id AS TEXT) WHERE u.username<>a.username)`,
		`DELETE FROM user_tracks WHERE user_id IN(SELECT u.discord_id FROM users u JOIN accounts a ON a.discord_id=CAST(u.discord_id AS TEXT) WHERE u.username<>a.username)`,
		`INSERT INTO users(discord_id,username,session_key,fm_mode,timezone,reactions,created_at)
		 SELECT CAST(a.discord_id AS INTEGER),a.username,
		 COALESCE((SELECT value FROM preferences WHERE owner=a.discord_id AND name='session'),''),
		 COALESCE((SELECT value FROM preferences WHERE owner=a.discord_id AND name='mode'),'embedfull'),
		 COALESCE((SELECT value FROM preferences WHERE owner=a.discord_id AND name='timezone'),'UTC'),
		 COALESCE((SELECT value FROM preferences WHERE owner=a.discord_id AND name='userreactions'),''),unixepoch()
		 FROM accounts a WHERE true ON CONFLICT(discord_id) DO UPDATE SET
		 last_indexed=CASE WHEN users.username<>excluded.username THEN 0 ELSE users.last_indexed END,
		 username=excluded.username,session_key=excluded.session_key,fm_mode=excluded.fm_mode,
		 timezone=excluded.timezone,reactions=excluded.reactions`,
		`DELETE FROM guild_users`,
		`INSERT INTO guild_users(guild_id,user_id,display_name,last_seen,blocked,crown_blocked)
		 SELECT CAST(g.guild_id AS INTEGER),CAST(g.discord_id AS INTEGER),a.username,g.active_at,
		 COALESCE((SELECT value='true' FROM preferences WHERE owner='guild:'||g.guild_id AND name='blocked:'||g.discord_id),0),
		 COALESCE((SELECT value='true' FROM preferences WHERE owner='guild:'||g.guild_id AND name='crownblocked:'||g.discord_id),0)
		 FROM guild_members g JOIN accounts a ON a.discord_id=g.discord_id`,
		`DELETE FROM indexed_friends`,
		`INSERT INTO indexed_friends(user_id,username) SELECT CAST(owner AS INTEGER),username FROM friends`,
		`INSERT INTO guilds(guild_id,prefix,crown_threshold,reactions)
		 SELECT DISTINCT CAST(guild_id AS INTEGER),
		 COALESCE((SELECT value FROM preferences WHERE owner='guild:'||g.guild_id AND name='prefix'),''),
		 COALESCE((SELECT CAST(value AS INTEGER) FROM preferences WHERE owner='guild:'||g.guild_id AND name='crownthreshold'),30),
		 COALESCE((SELECT value FROM preferences WHERE owner='guild:'||g.guild_id AND name='serverreactions'),'')
		 FROM guild_members g WHERE true ON CONFLICT(guild_id) DO UPDATE SET
		 prefix=excluded.prefix,crown_threshold=excluded.crown_threshold,reactions=excluded.reactions`,
	}
	for _, query := range statements {
		if _, err := tx.ExecContext(ctx, query); err != nil {
			return fmt.Errorf("synchronize imported read model: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return a.syncMergedEligibility(ctx)
}

func (a *application) syncMergedEligibility(ctx context.Context) error {
	rows, err := a.store.db.QueryContext(ctx, `SELECT DISTINCT guild_id FROM guild_members`)
	if err != nil {
		return err
	}
	var guilds []string
	for rows.Next() {
		var guild string
		if err := rows.Scan(&guild); err != nil {
			rows.Close()
			return err
		}
		guilds = append(guilds, guild)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, guild := range guilds {
		names, err := a.eligibleUsers(ctx, guild, false)
		if err != nil {
			return err
		}
		if _, err := a.store.db.ExecContext(ctx, `UPDATE guild_users SET blocked=1 WHERE guild_id=?`, guild); err != nil {
			return err
		}
		for _, name := range names {
			_, err := a.store.db.ExecContext(ctx, `UPDATE guild_users SET blocked=0 WHERE guild_id=? AND user_id IN(SELECT discord_id FROM users WHERE username=?)`, guild, name)
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func (a *application) mergedIndexer(ctx context.Context) {
	b := a.mergedBot()
	if b == nil {
		return
	}
	maxAge := 48 * time.Hour
	if hours, err := strconv.Atoi(os.Getenv("SONOSBOT_INDEX_MAX_AGE_HOURS")); err == nil && hours > 0 {
		maxAge = time.Duration(hours) * time.Hour
	}
	ticker := time.NewTicker(10 * time.Minute)
	defer ticker.Stop()
	for {
		if err := a.syncMergedState(ctx); err != nil {
			slog.Warn("synchronize library index", "error", err)
		} else if users, err := b.Store.StaleUsers(ctx, maxAge, 25); err == nil {
			for _, user := range users {
				if ctx.Err() != nil {
					return
				}
				job, cancel := context.WithTimeout(ctx, 3*time.Minute)
				err := b.IndexUser(job, &user)
				cancel()
				if err != nil {
					slog.Warn("index Sonosphere library", "error", err)
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (a *application) mergedComponent(e *events.ComponentInteractionCreate) bool {
	if !strings.HasPrefix(e.Data.CustomID(), "pg:") {
		return false
	}
	if b := a.mergedBot(); b != nil {
		b.HandleComponent(e)
	}
	return true
}
