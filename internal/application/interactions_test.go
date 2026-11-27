package application

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
)

func TestSplitDescriptionPreservesText(t *testing.T) {
	for _, text := range []string{"\n\nhello\n\nworld\n", strings.Repeat("😀", 50), strings.Repeat("abc\n", 100), "a\n" + strings.Repeat("b", 80)} {
		pages := splitDescription(text, 10)
		if strings.Join(pages, "") != text {
			t.Fatalf("split changed text %q", text)
		}
		for _, page := range pages {
			if page == "" || discordTextLength(page) > 10 {
				t.Fatalf("invalid page %q", page)
			}
		}
	}
	for _, limit := range []int{-1, 0, 1} {
		if got := splitDescription("😀", limit); len(got) != 0 {
			t.Fatalf("invalid limit %d produced %v", limit, got)
		}
	}
}

func TestPrepareReplyPaginationAttribution(t *testing.T) {
	app := testApp(t, func(http.ResponseWriter, *http.Request) { t.Error("unexpected API call") })
	ctx := context.Background()
	original := discord.NewEmbed().WithTitle("Lyrics").WithDescription(strings.Repeat("😀\n", 2000)).WithURL("https://lrc.red/s/test").WithFooterText("Lyrics provided by lrc.red")
	reply := app.prepareReply(ctx, "123", commandReply{embeds: []discord.Embed{original}})
	if len(reply.embeds) != 1 || len(reply.components) != 1 {
		t.Fatalf("missing pagination: %+v", reply)
	}
	var token string
	if err := app.store.db.QueryRow("SELECT token FROM response_pages").Scan(&token); err != nil {
		t.Fatal(err)
	}
	var restored strings.Builder
	for i := 0; ; i++ {
		embed, owner, count, err := app.loadResponsePage(ctx, token, i, "123")
		if err != nil {
			t.Fatal(err)
		}
		if owner != "123" || !validResponseEmbed(embed) || embed.URL != original.URL || !strings.HasPrefix(embed.Footer.Text, original.Footer.Text+" — Page ") {
			t.Fatalf("page lost metadata or exceeded limits: %+v", embed)
		}
		restored.WriteString(embed.Description)
		if i+1 == count {
			break
		}
	}
	if restored.String() != original.Description || original.Footer.Text != "Lyrics provided by lrc.red" {
		t.Fatal("pagination mutated original content")
	}
	if _, _, _, err := app.loadResponsePage(ctx, token, 0, "456"); err == nil || !strings.Contains(err.Error(), "Only the requester") {
		t.Fatalf("non-owner access: %v", err)
	}
	for _, index := range []int{-1, 100000} {
		if _, _, _, err := app.loadResponsePage(ctx, token, index, "123"); err == nil {
			t.Fatal("accepted invalid page index")
		}
	}
	if _, err := app.store.db.Exec("UPDATE response_pages SET expires_at=?", time.Now().Add(-time.Minute).Unix()); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := app.loadResponsePage(ctx, token, 0, "123"); err == nil {
		t.Fatal("accepted expired control")
	}
}

func TestPrepareReplyLimits(t *testing.T) {
	app := testApp(t, func(http.ResponseWriter, *http.Request) {})
	for _, embed := range []discord.Embed{
		discord.NewEmbed().WithTitle(strings.Repeat("x", 257)),
		discord.NewEmbed().WithFooterText(strings.Repeat("x", 2049)),
		discord.NewEmbed().WithDescription(strings.Repeat("x", 7000)).WithFields(discord.EmbedField{Name: "field", Value: strings.Repeat("x", 1025)}),
	} {
		reply := app.prepareReply(context.Background(), "123", commandReply{embeds: []discord.Embed{embed}})
		if reply.content != "" || len(reply.embeds) != 1 || !validResponseEmbed(reply.embeds[0]) || !strings.Contains(reply.embeds[0].Description, "too large") {
			t.Fatalf("unsafe embed accepted: %+v", reply)
		}
	}
	// Total text can exceed 6000 even with a legal description.
	embed := discord.NewEmbed().WithDescription(strings.Repeat("x", 4000)).WithFooterText(strings.Repeat("f", 2000)).WithTitle("Help")
	reply := app.prepareReply(context.Background(), "123", commandReply{embeds: []discord.Embed{embed}})
	if len(reply.embeds) != 1 || !validResponseEmbed(reply.embeds[0]) || len(reply.components) != 1 {
		t.Fatalf("aggregate limit was not paginated safely: %+v", reply)
	}
	// Full attribution remains intact when no footer room remains for a counter.
	full := discord.NewEmbed().WithFooterText(strings.Repeat("f", 2048))
	page := responsePage(full, "text", 0, 2)
	if page.Footer.Text != full.Footer.Text || !validResponseEmbed(page) {
		t.Fatal("full footer was truncated")
	}
}

func TestPageControlValidation(t *testing.T) {
	token := strings.Repeat("ab", 12)
	if got, index, err := parsePageControl("page:" + token + ":2"); err != nil || got != token || index != 2 {
		t.Fatalf("valid control: %q, %d, %v", got, index, err)
	}
	for _, custom := range []string{"page:", "page:bad:0", "page:" + strings.Repeat("zz", 12) + ":0", "page:" + token + ":-1", "page:" + token + ":+1", "page:" + token + ":01", "page:" + token + ":99999999999999999999999", "page:" + token + ":0:extra"} {
		if _, _, err := parsePageControl(custom); err == nil {
			t.Errorf("accepted %q", custom)
		}
	}
}

func TestCorruptResponsePage(t *testing.T) {
	app := testApp(t, func(http.ResponseWriter, *http.Request) {})
	raw, err := json.Marshal(discord.NewEmbed().WithTitle("Help"))
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ embed, pages string }{{"{", "page"}, {string(raw), ""}, {string(raw), strings.Repeat("x", 4097)}} {
		_, err := app.store.db.Exec("INSERT OR REPLACE INTO response_pages VALUES(?,?,?,?,?)", "test", "123", row.embed, row.pages, time.Now().Add(time.Hour).Unix())
		if err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := app.loadResponsePage(context.Background(), "test", 0, "123"); err == nil {
			t.Fatalf("accepted corrupt row: %+v", row)
		}
	}
}
