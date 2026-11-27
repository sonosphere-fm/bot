package application

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
)

func (a *application) prepareReply(ctx context.Context, id string, reply commandReply) commandReply {
	reply = conciseReply(reply)
	reply = embedReply(reply)
	for i := range reply.embeds {
		reply.embeds[i].Fields = compactEmbedFields(reply.embeds[i].Fields)
	}
	if len(reply.embeds) == 0 {
		return reply
	}
	// Never send an invalid embed, including replies with their own controls.
	if len(reply.embeds) != 1 || len(reply.components) > 0 {
		total := 0
		for _, embed := range reply.embeds {
			if !validResponseEmbed(embed) {
				return responseTooLarge(reply)
			}
			total += embedTextLength(embed)
		}
		if len(reply.embeds) > 10 || total > 6000 {
			return responseTooLarge(reply)
		}
		return reply
	}
	embed := reply.embeds[0]
	if !validResponseEmbed(embed) {
		// Metadata and fields repeat on every page, so they must fit on their own.
		base := embed
		base.Description = ""
		if !validResponseEmbed(base) {
			return responseTooLarge(reply)
		}
		limit := min(4096, 6000-embedTextLength(base)-64)
		if limit < 2 || strings.ContainsRune(embed.Description, '\x00') {
			return responseTooLarge(reply)
		}
		pages := splitDescription(embed.Description, limit)
		if len(pages) < 2 {
			return responseTooLarge(reply)
		}
		var nonce [12]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			return responseTooLarge(reply)
		}
		key := hex.EncodeToString(nonce[:])
		data, err := json.Marshal(embed)
		if err != nil {
			return responseTooLarge(reply)
		}
		_, err = a.store.db.ExecContext(ctx, "INSERT INTO response_pages(token,owner,embed,pages,expires_at) VALUES(?,?,?,?,?)", key, id, string(data), strings.Join(pages, "\x00"), time.Now().Add(24*time.Hour).Unix())
		if err != nil {
			slog.Error("persist response pages", "error", err)
			return responseTooLarge(reply)
		}
		embed = responsePage(embed, pages[0], 0, len(pages))
		reply.embeds = []discord.Embed{embed}
		reply.components = pageButtons(key, 0, len(pages), id)
	}
	return reply
}

func conciseReply(reply commandReply) commandReply {
	clean := func(text string) string { return strings.ReplaceAll(text, " • ", " — ") }
	reply.content = clean(reply.content)
	reply.embeds = append([]discord.Embed(nil), reply.embeds...)
	for i := range reply.embeds {
		e := &reply.embeds[i]
		e.Title, e.Description = clean(e.Title), clean(e.Description)
		if e.Footer != nil {
			footer := *e.Footer
			if strings.HasPrefix(footer.Text, "Cached history only;") {
				e.Footer = nil
			} else {
				footer.Text = clean(footer.Text)
				e.Footer = &footer
			}
		}
		if e.Author != nil {
			author := *e.Author
			author.Name = clean(author.Name)
			e.Author = &author
		}
		e.Fields = append([]discord.EmbedField(nil), e.Fields...)
		for j := range e.Fields {
			e.Fields[j].Name, e.Fields[j].Value = clean(e.Fields[j].Name), clean(e.Fields[j].Value)
		}
	}
	return reply
}

// Short metadata shares a row; prose and multiline lists retain the full width.
func compactEmbedFields(fields []discord.EmbedField) []discord.EmbedField {
	result := append([]discord.EmbedField(nil), fields...)
	for i := range result {
		inline := discordTextLength(result[i].Name) <= 32 && discordTextLength(result[i].Value) <= 90 && !strings.ContainsAny(result[i].Value, "\n\r")
		result[i].Inline = &inline
	}
	return result
}

func responseTooLarge(reply commandReply) commandReply {
	reply.embeds = nil
	reply.components = nil
	reply.content = "This response is too large to display safely. Try a narrower query or a shorter period."
	return embedReply(reply)
}

// Normalize presentation at the delivery boundary, including legacy commands,
// captions on generated files, and failures that previously returned plain text.
func embedReply(reply commandReply) commandReply {
	if reply.content == "" {
		return reply
	}
	embed := noticeEmbed(reply.content)
	reply.content = ""
	if len(reply.embeds) == 0 && len(reply.files) == 1 && strings.HasSuffix(reply.files[0].name, ".png") {
		embed = embed.WithImage("attachment://" + reply.files[0].name)
	}
	reply.embeds = append([]discord.Embed{embed}, reply.embeds...)
	return reply
}

func noticeEmbed(text string) discord.Embed {
	return discord.NewEmbed().WithTitle("Sonosphere").WithDescription(text).WithColor(0x6E80E8)
}

// Discord counts UTF-16 code units; astral characters consume two units.
func discordTextLength(text string) int {
	n := 0
	for _, r := range text {
		n++
		if r > 0xffff {
			n++
		}
	}
	return n
}

func embedTextLength(embed discord.Embed) int {
	n := discordTextLength(embed.Title) + discordTextLength(embed.Description)
	if embed.Footer != nil {
		n += discordTextLength(embed.Footer.Text)
	}
	if embed.Author != nil {
		n += discordTextLength(embed.Author.Name)
	}
	for _, field := range embed.Fields {
		n += discordTextLength(field.Name) + discordTextLength(field.Value)
	}
	return n
}

func validResponseEmbed(embed discord.Embed) bool {
	if discordTextLength(embed.Title) > 256 || discordTextLength(embed.Description) > 4096 || len(embed.Fields) > 25 || embedTextLength(embed) > 6000 {
		return false
	}
	if embed.Footer != nil && discordTextLength(embed.Footer.Text) > 2048 {
		return false
	}
	if embed.Author != nil && discordTextLength(embed.Author.Name) > 256 {
		return false
	}
	for _, field := range embed.Fields {
		if field.Name == "" || field.Value == "" || discordTextLength(field.Name) > 256 || discordTextLength(field.Value) > 1024 {
			return false
		}
	}
	return true
}

func responsePage(embed discord.Embed, description string, index, count int) discord.Embed {
	embed.Description = description
	label := fmt.Sprintf("Page %d / %d", index+1, count)
	footer := discord.EmbedFooter{}
	if embed.Footer != nil {
		footer = *embed.Footer
	}
	// Put attribution first, and retain its icon without mutating the template.
	if footer.Text != "" {
		label = strings.ReplaceAll(footer.Text, " • ", " — ") + " — " + label
	}
	if discordTextLength(label) <= 2048 {
		footer.Text = label
	}
	embed.Footer = &footer
	return embed
}

func splitDescription(text string, limit int) []string {
	if limit < 2 || text == "" {
		return nil
	}
	var pages []string
	for text != "" {
		end, units, newline := 0, 0, 0
		for pos, r := range text {
			width := 1
			if r > 0xffff {
				width = 2
			}
			if units+width > limit {
				break
			}
			units += width
			end = pos + len(string(r))
			if r == '\n' {
				newline = end
			}
		}
		if end < len(text) && newline > 0 {
			end = newline
		}
		pages = append(pages, text[:end])
		text = text[end:]
	}
	return pages
}

func pageButtons(token string, page, count int, owner string) []discord.LayoutComponent {
	return []discord.LayoutComponent{discord.NewActionRow(
		discord.NewSecondaryButton("Previous", "page:"+token+":"+strconv.Itoa(page-1)).WithDisabled(page == 0),
		discord.NewSecondaryButton("Next", "page:"+token+":"+strconv.Itoa(page+1)).WithDisabled(page >= count-1),
	)}
}

func parsePageControl(custom string) (string, int, error) {
	parts := strings.Split(custom, ":")
	if len(parts) != 3 || parts[0] != "page" || len(parts[1]) != 24 {
		return "", 0, fmt.Errorf("invalid page control")
	}
	if _, err := hex.DecodeString(parts[1]); err != nil {
		return "", 0, fmt.Errorf("invalid page token")
	}
	index, err := strconv.Atoi(parts[2])
	if err != nil || index < 0 || strconv.Itoa(index) != parts[2] {
		return "", 0, fmt.Errorf("invalid page index")
	}
	return parts[1], index, nil
}

func (a *application) loadResponsePage(ctx context.Context, token string, index int, user string) (discord.Embed, string, int, error) {
	var owner, raw, pagesText string
	err := a.store.db.QueryRowContext(ctx, "SELECT owner,embed,pages FROM response_pages WHERE token=? AND expires_at>?", token, time.Now().Unix()).Scan(&owner, &raw, &pagesText)
	if err != nil {
		return discord.Embed{}, "", 0, fmt.Errorf("This page control has expired. Run the command again.")
	}
	if owner != user {
		return discord.Embed{}, "", 0, fmt.Errorf("Only the requester can change pages.")
	}
	pages := strings.Split(pagesText, "\x00")
	var embed discord.Embed
	if index < 0 || index >= len(pages) || pages[index] == "" || json.Unmarshal([]byte(raw), &embed) != nil {
		return discord.Embed{}, "", 0, fmt.Errorf("This page control is invalid. Run the command again.")
	}
	embed = responsePage(embed, pages[index], index, len(pages))
	if !validResponseEmbed(embed) {
		return discord.Embed{}, "", 0, fmt.Errorf("This page cannot be displayed safely. Run the command again.")
	}
	return embed, owner, len(pages), nil
}

func (a *application) onComponent(event *events.ComponentInteractionCreate) {
	if a.mergedComponent(event) {
		return
	}
	custom := event.Data.CustomID()
	if strings.HasPrefix(custom, "help:") || strings.HasPrefix(custom, "helppage:") {
		parts := strings.Split(custom, ":")
		if len(parts) < 2 || parts[1] != event.User().ID.String() {
			_ = event.CreateMessage(discord.NewMessageCreate().WithContent("Run help to open your own command browser.").WithEphemeral(true))
			return
		}
		category, page := 0, 0
		if parts[0] == "help" {
			data, ok := event.Data.(discord.StringSelectMenuInteractionData)
			if !ok || len(data.Values) != 1 {
				return
			}
			category, _ = strconv.Atoi(data.Values[0])
		} else if len(parts) == 4 {
			category, _ = strconv.Atoi(parts[2])
			page, _ = strconv.Atoi(parts[3])
		} else {
			return
		}
		reply := helpPanel(parts[1], category, page)
		_ = event.UpdateMessage(discord.NewMessageUpdate().WithFlags(reply.flags).WithComponents(reply.components...).WithAllowedMentions(&discord.AllowedMentions{}))
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if strings.HasPrefix(custom, "authconfirm:") {
		owner := strings.TrimPrefix(custom, "authconfirm:")
		if owner != event.User().ID.String() {
			_ = event.CreateMessage(discord.NewMessageCreate().WithEmbeds(noticeEmbed("Only the requester can authorize this account.")).WithEphemeral(true))
			return
		}
		if err := event.DeferCreateMessage(true); err != nil {
			return
		}
		reply := a.prepareReply(ctx, owner, a.sessionCommand(ctx, owner, "connect", ""))
		_, _ = event.Client().Rest.UpdateInteractionResponse(event.ApplicationID(), event.Token(), discord.NewMessageUpdate().WithEmbeds(reply.embeds...).WithComponents(reply.components...).WithAllowedMentions(&discord.AllowedMentions{}))
		return
	}
	if strings.HasPrefix(custom, "fmsetting:") {
		parts := strings.Split(custom, ":")
		if len(parts) != 3 || parts[1] != event.User().ID.String() {
			_ = event.CreateMessage(discord.NewMessageCreate().WithEmbeds(noticeEmbed("Only the requester can change these settings.")).WithEphemeral(true))
			return
		}
		data, ok := event.Data.(discord.StringSelectMenuInteractionData)
		if !ok {
			return
		}
		reply := a.selectFMSetting(ctx, parts[1], parts[2], data.Values)
		reply = a.prepareReply(ctx, parts[1], reply)
		_ = event.UpdateMessage(discord.NewMessageUpdate().WithEmbeds(reply.embeds...).WithComponents(reply.components...))
		return
	}
	if strings.HasPrefix(custom, "delete:") {
		owner := strings.TrimPrefix(custom, "delete:")
		if !validDiscordSelectorID(owner) || owner != event.User().ID.String() {
			_ = event.CreateMessage(discord.NewMessageCreate().WithEmbeds(noticeEmbed("Only the requester can delete this response.")).WithEphemeral(true))
			return
		}
		if err := event.DeferUpdateMessage(); err != nil {
			return
		}
		if event.Message.Flags.Has(discord.MessageFlagEphemeral) {
			_ = event.Client().Rest.DeleteInteractionResponse(event.ApplicationID(), event.Token())
			return
		}
		if err := event.Client().Rest.DeleteMessage(event.Channel().ID(), event.Message.ID); err != nil {
			slog.Error("delete response", "error", err)
		}
		return
	}
	if !strings.HasPrefix(custom, "page:") {
		return
	}
	token, index, err := parsePageControl(custom)
	if err != nil {
		_ = event.CreateMessage(discord.NewMessageCreate().WithEmbeds(noticeEmbed("This page control is invalid. Run the command again.")).WithEphemeral(true))
		return
	}
	embed, owner, count, err := a.loadResponsePage(ctx, token, index, event.User().ID.String())
	if err != nil {
		_ = event.CreateMessage(discord.NewMessageCreate().WithEmbeds(noticeEmbed(err.Error())).WithEphemeral(true))
		return
	}
	if err = event.UpdateMessage(discord.NewMessageUpdate().WithEmbeds(embed).WithComponents(pageButtons(token, index, count, owner)...)); err != nil {
		slog.Error("update response page", "error", err)
	}
}
