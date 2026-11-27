package application

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/disgoorg/disgo/discord"
)

var linkCommands = []struct{ name, description string }{
	{"loved", "Show your loved tracks from Sonosphere; optional page number."},
	{"lyrics", "Show lyrics from lrc.red: Artist | Track, or your latest track."},
	{"spotify", "Find your current or searched track on Spotify."},
	{"applemusic", "Find your current or searched track on Apple Music."},
	{"youtube", "Find your current or searched track on YouTube."},
	{"genius", "Find lyrics for your current or searched track on Genius."},
	{"rateyourmusic", "Search an album or artist on Rate Your Music."},
	{"cover", "Show cover art for Artist | Album, or your latest album."},
	{"outofsync", "Help with missing Sonosphere listening data."},
	{"frequently-asked", "Common questions about Sono Bot."},
}

func isLinkCommand(name string) bool {
	for _, item := range linkCommands {
		if item.name == name {
			return true
		}
	}
	return false
}

func (a *application) linkCommand(ctx context.Context, username, command, argument string) commandReply {
	if command == "loved" {
		return a.loved(ctx, username, argument)
	}
	if command == "lyrics" {
		return a.lyrics(ctx, username, argument)
	}
	if command == "outofsync" {
		return commandReply{content: "Check your player is connected to Sonosphere and listening is public. Spotify updates can take about a minute. /fm reads fresh data; statistical commands use the local cache, refreshed with /update. https://sonosphere.fm"}
	}
	if command == "frequently-asked" {
		return commandReply{content: "**No tracks?** Check Sonosphere scrobbling and account privacy.\n**Missing statistics?** Run /update repeatedly until all history is cached.\n**Account authorization?** /login links a public profile; /connect authorizes writes.\n**Text commands?** Mention the bot, or enable Message Content Intent for prefix commands.\n**Remove my data?** /remove deletes the bot's saved account data."}
	}
	if argument == "" {
		tracks, err := a.music.recent(ctx, username)
		if err != nil {
			return apiFailure(err)
		}
		if len(tracks) == 0 {
			return commandReply{content: "No recent track available. Provide a search query."}
		}
		track := tracks[0]
		if command == "cover" {
			for i := len(track.Images) - 1; i >= 0; i-- {
				if safeImageURL(track.Images[i].URL) {
					return commandReply{embeds: []discord.Embed{discord.NewEmbed().WithTitle(shortText(track.Album.Name, 200)).WithImage(track.Images[i].URL)}}
				}
			}
			argument = track.Artist.Name + " | " + track.Album.Name
		} else {
			argument = track.Artist.Name + " " + track.Name
		}
	}
	if command == "cover" {
		parts := strings.SplitN(argument, "|", 2)
		if len(parts) != 2 {
			return commandReply{content: "Use Artist | Album, or leave the query empty for your latest album."}
		}
		cover := a.music.albumCover(ctx, strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1]))
		if cover == "" {
			return commandReply{content: "No cover art found for that album."}
		}
		return commandReply{embeds: []discord.Embed{discord.NewEmbed().WithTitle(shortText(parts[1], 200)).WithImage(cover)}}
	}
	query := url.QueryEscape(argument)
	link := ""
	switch command {
	case "spotify":
		link = "https://open.spotify.com/search/" + url.PathEscape(argument)
	case "applemusic":
		link = "https://music.apple.com/us/search?term=" + query
	case "youtube":
		link = "https://www.youtube.com/results?search_query=" + query
	case "genius":
		link = "https://genius.com/search?q=" + query
	case "rateyourmusic":
		link = "https://rateyourmusic.com/search?searchterm=" + query
	}
	return commandReply{content: fmt.Sprintf("%s search: <%s>", command, link)}
}
