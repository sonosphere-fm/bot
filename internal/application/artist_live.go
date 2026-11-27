package application

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/disgoorg/disgo/discord"
)

type apiCount string

func (n *apiCount) UnmarshalJSON(data []byte) error {
	value := strings.Trim(string(data), "\"")
	if value == "null" || value == "" {
		return nil
	}
	if _, err := strconv.ParseUint(value, 10, 64); err != nil {
		return fmt.Errorf("invalid API playcount")
	}
	*n = apiCount(value)
	return nil
}

func (a *application) liveArtist(ctx context.Context, username, argument string) commandReply {
	if strings.EqualFold(strings.TrimSpace(argument), "random") {
		if err := a.store.db.QueryRowContext(ctx, "SELECT artist FROM effective_listens WHERE username=? GROUP BY artist ORDER BY random() LIMIT 1", username).Scan(&argument); err != nil {
			return commandReply{content: "No cached artists to choose from. Run update or provide an artist name."}
		}
	}
	if strings.TrimSpace(argument) == "" {
		tracks, err := a.music.recent(ctx, username)
		if err != nil {
			return apiFailure(err)
		}
		if len(tracks) == 0 {
			return commandReply{content: "Provide an artist name; no recent track is available."}
		}
		argument = tracks[0].Artist.Name
	}
	var response struct {
		Error  int `json:"error"`
		Artist struct {
			Name  string `json:"name"`
			Stats struct {
				User      apiCount `json:"userplaycount"`
				Listeners apiCount `json:"listeners"`
				Plays     apiCount `json:"playcount"`
			} `json:"stats"`
		} `json:"artist"`
	}
	err := a.music.readParameters(ctx, "artist.getInfo", url.Values{"artist": {argument}, "username": {username}, "autocorrect": {"1"}}, &response)
	if err != nil {
		return apiFailure(err)
	}
	if response.Error != 0 {
		return apiFailure(&sonosphereError{Code: response.Error})
	}
	if response.Artist.Name == "" {
		return commandReply{content: "Sonosphere couldn't find that artist."}
	}
	artist := response.Artist
	description := "Your playcount is not supplied by Sonosphere for this artist."
	if artist.Stats.User != "" {
		description = "**" + string(artist.Stats.User) + " plays** by " + embedText(username) + " (live Sonosphere total)"
	}
	if artist.Stats.Listeners != "" {
		description += "\n" + string(artist.Stats.Listeners) + " listeners"
	}
	if artist.Stats.Plays != "" {
		description += " • " + string(artist.Stats.Plays) + " total scrobbles"
	}
	var first, last int64
	if err := a.store.db.QueryRowContext(ctx, `SELECT COALESCE(MIN(listened_at),0),COALESCE(MAX(listened_at),0) FROM effective_listens WHERE username=? AND lower(artist)=lower(?)`, username, artist.Name).Scan(&first, &last); err == nil && first > 0 {
		description += fmt.Sprintf("\nEarliest cached listen: <t:%d:f>\nLatest cached listen: <t:%d:f>", first, last)
	}
	embed := discord.NewEmbed().WithTitle(shortText(artist.Name, 200)).WithDescription(description).WithColor(0x6E80E8).WithFooterText("Artist information and playcount fetched live from Sonosphere; dates use cached history")
	return commandReply{embeds: []discord.Embed{embed}}
}

var _ json.Unmarshaler = (*apiCount)(nil)
