package application

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/disgoorg/disgo/discord"
)

func TestDefaultEmbedPresentation(t *testing.T) {
	app := testApp(t, func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected request") })
	for _, text := range []string{"Pong!", "Run /login first.", "Couldn't load artwork.", "Full history sync queued/running."} {
		reply := app.prepareReply(context.Background(), "123", commandReply{content: text})
		if reply.content != "" || len(reply.embeds) != 1 || reply.embeds[0].Description != text || !validResponseEmbed(reply.embeds[0]) {
			t.Fatalf("not embedded: %+v", reply)
		}
	}
	reply := app.prepareReply(context.Background(), "123", commandReply{content: "Guess the album!", files: []generatedFile{{name: "pixel.png"}}})
	if reply.embeds[0].Image == nil || reply.embeds[0].Image.URL != "attachment://pixel.png" || len(reply.files) != 1 {
		t.Fatal("generated image not embedded")
	}
	existing := discord.NewEmbed().WithTitle("Existing").WithDescription("Data")
	reply = app.prepareReply(context.Background(), "123", commandReply{content: "Caption", embeds: []discord.Embed{existing}})
	if reply.content != "" || len(reply.embeds) != 2 || reply.embeds[1].Title != "Existing" {
		t.Fatal("existing embed lost")
	}
}

func TestLongTextReplyPaginatesAsEmbed(t *testing.T) {
	app := testApp(t, func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected request") })
	reply := app.prepareReply(context.Background(), "123", commandReply{content: strings.Repeat("Long response line\n", 400)})
	if reply.content != "" || len(reply.embeds) != 1 || !validResponseEmbed(reply.embeds[0]) || len(reply.components) == 0 {
		t.Fatalf("long text not safely embedded: %+v", reply)
	}
}
