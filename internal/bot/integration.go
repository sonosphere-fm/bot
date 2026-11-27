package bot

import (
	"context"
	"fmt"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/snowflake/v2"
)

// Invocation lets the application share its gateway, authorization and delivery
// boundary with imported handlers without opening a second Discord connection.
type Invocation struct {
	Author             discord.User
	GuildID, ChannelID snowflake.ID
	Arguments          map[string]any
	Raw                string
	Slash, Manager     bool
}

func (b *Bot) Invoke(ctx context.Context, name string, in Invocation) (Response, error) {
	cmd, ok := b.Lookup(name)
	if !ok {
		return Response{}, fmt.Errorf("unknown command %q", name)
	}
	args := in.Arguments
	if args == nil {
		args = cmd.parseText(in.Raw)
	}
	permissions := discord.Permissions(0)
	if in.Manager {
		permissions = discord.PermissionManageGuild
	}
	c := &Ctx{
		Context: ctx, B: b, Cmd: cmd, Author: in.Author,
		AuthorName: in.Author.EffectiveName(), GuildID: in.GuildID,
		ChannelID: in.ChannelID, Slash: in.Slash, Prefix: b.Cfg.Prefix,
		args: args, perms: &permissions,
	}
	if cmd.GuildOnly && in.GuildID == 0 {
		return Response{}, Errorf("This command can only be used in a server.")
	}
	if cmd.Admin && !in.Manager {
		return Response{}, Errorf("You need the Manage Server permission to use this command.")
	}
	var response Response
	c.responseSink = func(r Response) (*discord.Message, error) {
		response = r
		return &discord.Message{}, nil
	}
	err := cmd.Run(c)
	return response, err
}

func (b *Bot) HandleComponent(e *events.ComponentInteractionCreate) {
	b.onComponent(e)
}
