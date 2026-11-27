package application

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/disgoorg/disgo/discord"
)

const lovedPageSize = 10

// loved reads the live loved-track list, independently of the listening cache.
func (a *application) loved(ctx context.Context, username, argument string) commandReply {
	page := 1
	if argument = strings.TrimSpace(argument); argument != "" {
		var err error
		page, err = strconv.Atoi(argument)
		if err != nil || page < 1 {
			return commandReply{content: "Use `/loved` or `/loved 2` with a positive page number."}
		}
	}
	var response struct {
		sonosphereError
		Loved *struct {
			Tracks []struct {
				Name   string `json:"name"`
				URL    string `json:"url"`
				Artist struct {
					Name string `json:"name"`
					Text string `json:"#text"`
					URL  string `json:"url"`
				} `json:"artist"`
			} `json:"track"`
			Attr struct {
				TotalPages string `json:"totalPages"`
				Total      string `json:"total"`
			} `json:"@attr"`
		} `json:"lovedtracks"`
	}
	params := url.Values{"user": {username}, "page": {strconv.Itoa(page)}, "limit": {strconv.Itoa(lovedPageSize)}}
	if err := a.music.readParameters(ctx, "user.getLovedTracks", params, &response); err != nil {
		if failure, ok := err.(*sonosphereError); ok && failure.Code == 17 {
			return commandReply{content: "That Sonosphere user's loved tracks are private."}
		}
		return apiFailure(err)
	}
	if response.Code != 0 {
		if response.Code == 29 {
			a.music.cooldown("")
		}
		if response.Code == 17 {
			return commandReply{content: "That Sonosphere user's loved tracks are private."}
		}
		return apiFailure(&response.sonosphereError)
	}
	if response.Loved == nil {
		return apiFailure(fmt.Errorf("Sonosphere response is missing loved tracks"))
	}
	loved := response.Loved
	pages, _ := strconv.Atoi(loved.Attr.TotalPages)
	if pages > 0 && page > pages {
		return commandReply{content: fmt.Sprintf("No loved tracks on page %d. Choose a page from 1 to %d.", page, pages)}
	}
	if len(loved.Tracks) == 0 {
		if page > 1 {
			return commandReply{content: fmt.Sprintf("No loved tracks on page %d. Try `/loved` for the first page.", page)}
		}
		return commandReply{content: "No loved tracks found for " + profileURL(username) + "."}
	}
	lines := make([]string, 0, min(len(loved.Tracks), lovedPageSize))
	for _, track := range loved.Tracks[:min(len(loved.Tracks), lovedPageSize)] {
		artist := track.Artist.Name
		if artist == "" {
			artist = track.Artist.Text
		}
		artistURL := "https://www.last.fm/music/" + url.PathEscape(artist)
		trackURL := artistURL + "/_/" + url.PathEscape(track.Name)
		line := lovedLink(artist, track.Artist.URL, artistURL) + " — " + lovedLink(track.Name, track.URL, trackURL)
		if len([]rune(line)) > 350 {
			line = lovedLabel(artist) + " — " + lovedLabel(track.Name)
		}
		lines = append(lines, line)
	}
	footer := fmt.Sprintf("Page %d", page)
	if pages > 0 {
		footer += fmt.Sprintf(" of %d", pages)
	}
	if total, err := strconv.Atoi(loved.Attr.Total); err == nil && total >= 0 {
		footer += fmt.Sprintf(" • %d loved tracks", total)
	}
	embed := discord.NewEmbed().WithTitle(shortText("Loved tracks — "+username, 200)).
		WithURL(profileURL(username)).WithColor(0xD51007).
		WithDescription(strings.Join(lines, "\n")).WithFooterText(footer)
	return commandReply{embeds: []discord.Embed{embed}}
}

func lovedLink(name, rawURL, fallback string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || len(rawURL) > 300 {
		rawURL = fallback
	}
	if len(rawURL) > 300 {
		return lovedLabel(name)
	}
	// Keep API-provided URLs from closing the Discord Markdown link.
	rawURL = strings.NewReplacer("(", "%28", ")", "%29", "<", "%3C", ">", "%3E", "\n", "%0A", "\r", "%0D").Replace(rawURL)
	return "[" + lovedLabel(name) + "](<" + rawURL + ">)"
}

func lovedLabel(name string) string {
	name = strings.Join(strings.Fields(name), " ")
	name = shortText(name, 70)
	return strings.NewReplacer("[", "\\[", "]", "\\]").Replace(name)
}
