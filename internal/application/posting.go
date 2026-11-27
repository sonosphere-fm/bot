package application

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

type clientContextKey struct{}

var postingCommands = []commandDefinition{
	{"addwebhook", "Create a featured webhook in this channel."},
	{"testwebhook", "Post the current featured selection to this channel's saved webhook."},
	{"autoposter", "Schedule server charts: weekly|monthly artists|albums|tracks; now to preview, off to remove."},
}

func isPostingCommand(name string) bool {
	for _, item := range postingCommands {
		if item.name == name {
			return true
		}
	}
	return false
}

func (a *application) postingCommand(ctx context.Context, command, argument string) commandReply {
	caller, _ := ctx.Value(commandContextKey{}).(commandContext)
	if caller.guild == "" || !caller.manager {
		return commandReply{content: "Server management permissions are required."}
	}
	channel, err := snowflake.Parse(caller.channel)
	if err != nil {
		return commandReply{content: "Invalid channel."}
	}
	if command == "autoposter" {
		if argument == "now" {
			return a.postNow(ctx, time.Now())
		}
		if argument == "off" {
			_, err = a.store.db.ExecContext(ctx, "DELETE FROM autoposters WHERE guild_id=? AND channel_id=?", caller.guild, caller.channel)
			if err != nil {
				return storageFailure(err)
			}
			return commandReply{content: "Autoposter removed from this channel."}
		}
		parts := strings.Fields(argument)
		if len(parts) != 2 || (parts[0] != "weekly" && parts[0] != "monthly") || (parts[1] != "artists" && parts[1] != "albums" && parts[1] != "tracks") {
			return commandReply{content: "Use weekly|monthly artists|albums|tracks, or off."}
		}
		result, err := a.store.db.ExecContext(ctx, `INSERT INTO autoposters(guild_id,channel_id,frequency,kind,next_at)
			SELECT ?,?,?,?,? WHERE (SELECT COUNT(*) FROM autoposters WHERE guild_id=? AND channel_id<>?)<10
			ON CONFLICT(guild_id,channel_id) DO UPDATE SET frequency=excluded.frequency,kind=excluded.kind,next_at=excluded.next_at`, caller.guild, caller.channel, parts[0], parts[1], nextPosting(time.Now(), parts[0]).Unix(), caller.guild, caller.channel)
		if err != nil {
			return storageFailure(err)
		}
		if count, err := result.RowsAffected(); err != nil {
			return storageFailure(err)
		} else if count == 0 {
			return commandReply{content: "This server already has ten scheduled posts. Remove one first."}
		}
		return commandReply{content: "Scheduled server " + parts[1] + " " + parts[0] + " in this channel (UTC)."}
	}
	client, _ := ctx.Value(clientContextKey{}).(*bot.Client)
	if client == nil {
		return commandReply{content: "Discord client unavailable."}
	}
	if command == "addwebhook" {
		webhook, err := client.Rest.CreateWebhook(channel, discord.WebhookCreate{Name: "Sonosphere Featured"})
		if err != nil {
			return commandReply{content: "Could not create webhook. Check the bot has Manage Webhooks permission."}
		}
		_, err = a.store.db.ExecContext(ctx, `INSERT INTO featured_webhooks(channel_id,webhook_id,token,last_featured) VALUES(?,?,?,0) ON CONFLICT(channel_id) DO UPDATE SET webhook_id=excluded.webhook_id,token=excluded.token`, caller.channel, webhook.ID().String(), webhook.Token)
		if err != nil {
			return storageFailure(err)
		}
		return commandReply{content: "Featured webhook saved. New global selections will be posted here."}
	}
	var webhookID, token string
	if err = a.store.db.QueryRowContext(ctx, "SELECT webhook_id,token FROM featured_webhooks WHERE channel_id=?", caller.channel).Scan(&webhookID, &token); err != nil {
		return commandReply{content: "Run addwebhook in this channel first."}
	}
	reply := a.featuredCommand(ctx, "featured")
	if len(reply.embeds) == 0 {
		return reply
	}
	id, err := snowflake.Parse(webhookID)
	if err != nil {
		return commandReply{content: "Invalid saved webhook."}
	}
	_, err = client.Rest.CreateWebhookMessage(id, token, discord.NewWebhookMessageCreate().WithEmbeds(reply.embeds...).WithAllowedMentions(&discord.AllowedMentions{}), rest.CreateWebhookMessageParams{})
	if err != nil {
		return commandReply{content: "Webhook delivery failed. Check that it still exists."}
	}
	return commandReply{content: "Featured webhook test delivered."}
}

func nextPosting(now time.Time, frequency string) time.Time {
	now = now.UTC()
	if frequency == "monthly" {
		return time.Date(now.Year(), now.Month()+1, 1, 0, 0, 0, 0, time.UTC)
	}
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	days := (8 - int(now.Weekday())) % 7
	if days == 0 {
		days = 7
	}
	return day.AddDate(0, 0, days)
}

func (a *application) deliverScheduled(ctx context.Context, client *bot.Client) {
	a.deliverScheduledAt(ctx, client.Rest, time.Now())
}

func (a *application) deliverScheduledAt(ctx context.Context, sender rest.Rest, now time.Time) {
	posts, postErr := a.pendingServerFeaturedPosts(ctx)
	if postErr != nil {
		slog.Warn("load server featured posts", "error", postErr)
	}
	for _, post := range posts {
		channel, err := snowflake.Parse(post.ChannelID)
		if err != nil {
			continue
		}
		reply := post.reply()
		reply = a.prepareReply(ctx, "", reply)
		_, err = sender.CreateMessage(channel, discord.NewMessageCreate().WithEmbeds(reply.embeds...).WithComponents(reply.components...).WithAllowedMentions(&discord.AllowedMentions{}))
		if err == nil {
			_ = a.acknowledgeServerFeaturedPost(ctx, post.GuildID, post.Selection.ID)
		}
	}
	rows, err := a.store.db.QueryContext(ctx, "SELECT guild_id,channel_id,frequency,kind FROM autoposters WHERE next_at<=?", now.Unix())
	if err != nil {
		return
	}
	type job struct{ guild, channel, frequency, kind string }
	var jobs []job
	for rows.Next() {
		var item job
		if rows.Scan(&item.guild, &item.channel, &item.frequency, &item.kind) == nil {
			jobs = append(jobs, item)
		}
	}
	rows.Close()
	for _, item := range jobs {
		reply := a.scheduledChart(ctx, item.guild, item.frequency, item.kind, now)
		channel, err := snowflake.Parse(item.channel)
		if err != nil {
			continue
		}
		reply = a.prepareReply(ctx, "", reply)
		_, err = sender.CreateMessage(channel, discord.NewMessageCreate().WithEmbeds(reply.embeds...).WithComponents(reply.components...).WithAllowedMentions(&discord.AllowedMentions{}))
		if err == nil {
			_, _ = a.store.db.ExecContext(ctx, "UPDATE autoposters SET next_at=? WHERE guild_id=? AND channel_id=?", nextPosting(now, item.frequency).Unix(), item.guild, item.channel)
		}
	}
	var selected int64
	if a.store.db.QueryRowContext(ctx, "SELECT COALESCE(MAX(selected_at),0) FROM featured_history").Scan(&selected) != nil || selected == 0 {
		return
	}
	reply := a.featuredCommand(ctx, "featured")
	if len(reply.embeds) == 0 {
		return
	}
	rows, err = a.store.db.QueryContext(ctx, "SELECT channel_id,webhook_id,token FROM featured_webhooks WHERE last_featured<?", selected)
	if err != nil {
		return
	}
	type destination struct{ channel, id, token string }
	var destinations []destination
	for rows.Next() {
		var item destination
		if rows.Scan(&item.channel, &item.id, &item.token) == nil {
			destinations = append(destinations, item)
		}
	}
	rows.Close()
	for _, item := range destinations {
		id, err := snowflake.Parse(item.id)
		if err != nil {
			continue
		}
		_, err = sender.CreateWebhookMessage(id, item.token, discord.NewWebhookMessageCreate().WithEmbeds(reply.embeds...).WithAllowedMentions(&discord.AllowedMentions{}), rest.CreateWebhookMessageParams{})
		if err == nil {
			_, _ = a.store.db.ExecContext(ctx, "UPDATE featured_webhooks SET last_featured=? WHERE channel_id=?", selected, item.channel)
		}
	}
}

// postingPeriod is the last complete UTC calendar week (Monday start) or month.
func postingPeriod(now time.Time, frequency string) timeRange {
	now = now.UTC()
	end := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	start := end
	if frequency == "monthly" {
		end = time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
		start = end.AddDate(0, -1, 0)
	} else {
		end = end.AddDate(0, 0, -(int(now.Weekday())+6)%7)
		start = end.AddDate(0, 0, -7)
	}
	return timeRange{from: start.Unix(), to: end.Unix(), label: start.Format("2006-01-02") + " to " + end.Format("2006-01-02") + " (exclusive, UTC)"}
}

func (a *application) scheduledChart(ctx context.Context, guild, frequency, kind string, now time.Time) commandReply {
	fields := map[string]string{"artists": "artist", "albums": "album", "tracks": "track"}
	field, ok := fields[kind]
	if !ok || (frequency != "weekly" && frequency != "monthly") {
		return commandReply{content: "Invalid saved autoposter configuration."}
	}
	users, err := a.eligibleUsers(ctx, guild, false)
	if err != nil {
		return storageFailure(err)
	}
	if len(users) == 0 {
		return commandReply{content: "No eligible linked members observed yet."}
	}
	period := postingPeriod(now, frequency)
	args := make([]any, 0, len(users)+2)
	for _, user := range users {
		args = append(args, user)
	}
	args = append(args, period.from, period.to)
	rows, err := a.store.db.QueryContext(ctx, `SELECT `+field+`,COUNT(*) FROM effective_listens WHERE username IN (`+strings.TrimSuffix(strings.Repeat("?,", len(users)), ",")+`) AND listened_at>=? AND listened_at<? GROUP BY `+field+` ORDER BY COUNT(*) DESC, `+field+` LIMIT 20`, args...)
	if err != nil {
		return storageFailure(err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var name string
		var count int64
		if err := rows.Scan(&name, &count); err != nil {
			return storageFailure(err)
		}
		lines = append(lines, fmt.Sprintf("**%d.** %s — **%d**", len(lines)+1, shortText(name, 130), count))
	}
	if err := rows.Err(); err != nil {
		return storageFailure(err)
	}
	return analyticsEmbed("Server "+kind+" • "+period.label, strings.Join(lines, "\n"))
}

// postNow returns a native response without changing the saved schedule.
// Callers deliver it through prepareReply like any other command reply.
func (a *application) postNow(ctx context.Context, now time.Time) commandReply {
	caller, _ := ctx.Value(commandContextKey{}).(commandContext)
	if caller.guild == "" || !caller.manager {
		return commandReply{content: "Server management permissions are required."}
	}
	var frequency, kind string
	if err := a.store.db.QueryRowContext(ctx, "SELECT frequency,kind FROM autoposters WHERE guild_id=? AND channel_id=?", caller.guild, caller.channel).Scan(&frequency, &kind); err != nil {
		return commandReply{content: "Schedule an autoposter in this channel first."}
	}
	return a.scheduledChart(ctx, caller.guild, frequency, kind, now)
}
