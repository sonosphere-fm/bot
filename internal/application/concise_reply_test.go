package application

import (
	"testing"

	"github.com/disgoorg/disgo/discord"
)

func TestConciseReplyRemovesBoilerplate(t *testing.T) {
	original := analyticsEmbed("Profile • cat", "25 plays • 3 artists")
	reply := conciseReply(original)
	if reply.embeds[0].Title != "Profile — cat" || reply.embeds[0].Description != "25 plays — 3 artists" || reply.embeds[0].Footer != nil {
		t.Fatalf("unexpected presentation: %+v", reply.embeds[0])
	}
	if original.embeds[0].Footer == nil || original.embeds[0].Title != "Profile • cat" {
		t.Fatal("presentation changed the original response")
	}
	panel := helpPanel("123", 0, 0)
	if !panel.flags.Has(discord.MessageFlagIsComponentsV2) || len(panel.embeds) != 0 {
		t.Fatal("help lost its component-only layout")
	}
}
