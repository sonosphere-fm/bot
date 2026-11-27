package application

import (
	"context"
	"log/slog"
	"strings"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/snowflake/v2"
)

func (a *application) addFMReactions(ctx context.Context, client *bot.Client, caller commandContext, message snowflake.ID) {
	if client == nil || message == 0 {
		return
	}
	a.deliverFMReactions(ctx, caller, message, func(channel, message snowflake.ID, emoji string) error {
		return client.Rest.AddReaction(channel, message, emoji)
	})
}

func (a *application) fmReactions(ctx context.Context, caller commandContext) []string {
	reactions := a.store.preference(ctx, caller.id, "reactions")
	if reactions == "" && caller.guild != "" {
		reactions = a.store.preference(ctx, "guild:"+caller.guild, "reactions")
	}
	var result []string
	seen := map[string]bool{}
	for _, emoji := range strings.Fields(reactions) {
		if strings.HasPrefix(emoji, "<:") || strings.HasPrefix(emoji, "<a:") {
			parts := strings.Split(strings.Trim(emoji, "<>"), ":")
			if len(parts) == 3 {
				emoji = parts[1] + ":" + parts[2]
			}
		}
		if !seen[emoji] {
			seen[emoji] = true
			result = append(result, emoji)
		}
	}
	return result
}

func (a *application) deliverFMReactions(ctx context.Context, caller commandContext, message snowflake.ID, add func(snowflake.ID, snowflake.ID, string) error) {
	channel, err := snowflake.Parse(caller.channel)
	if err != nil || channel == 0 || message == 0 {
		return
	}
	for _, emoji := range a.fmReactions(ctx, caller) {
		if ctx.Err() != nil {
			return
		}
		if err = add(channel, message, emoji); err != nil {
			slog.Warn("add automatic reaction", "error", err)
		}
	}
}
