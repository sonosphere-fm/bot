package application

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

func (l *sonosphere) lyricsGet(ctx context.Context, path string, target any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, l.lyricsRoot()+path, nil)
	if err != nil {
		return fmt.Errorf("invalid lyrics request")
	}
	req.Header.Set("User-Agent", l.lyricsIdentity)
	resp, err := l.http.Do(req)
	if err != nil {
		return fmt.Errorf("lrc.red could not be reached")
	}
	defer resp.Body.Close()
	if resp.StatusCode == 429 {
		return fmt.Errorf("lrc.red is rate-limiting requests; please try again later")
	}
	if resp.StatusCode != 200 {
		return fmt.Errorf("lrc.red returned HTTP %d", resp.StatusCode)
	}
	reader := io.LimitReader(resp.Body, 1<<20)
	if text, ok := target.(*string); ok {
		data, err := io.ReadAll(reader)
		*text = string(data)
		return err
	}
	return json.NewDecoder(reader).Decode(target)
}

func (l *sonosphere) lyricsRoot() string {
	if l.lyricsEndpoint != "" {
		return l.lyricsEndpoint
	}
	return "https://lrc.red"
}

func ttmlText(raw string) (string, error) {
	decoder := xml.NewDecoder(strings.NewReader(raw))
	var output, line strings.Builder
	inParagraph := false
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", fmt.Errorf("invalid lyric timing document")
		}
		switch node := token.(type) {
		case xml.StartElement:
			if node.Name.Local == "p" {
				inParagraph = true
				line.Reset()
			}
			if node.Name.Local == "br" && inParagraph {
				line.WriteByte('\n')
			}
		case xml.CharData:
			if inParagraph {
				line.Write(node)
			}
		case xml.EndElement:
			if node.Name.Local == "p" && inParagraph {
				if output.Len() > 0 {
					output.WriteByte('\n')
				}
				output.WriteString(strings.TrimSpace(line.String()))
				inParagraph = false
			}
		}
	}
	return output.String(), nil
}

func (a *application) lyrics(ctx context.Context, username, argument string) commandReply {
	if a.music.lyricsIdentity == "" {
		return commandReply{content: "Configure LRC_RED_CONTACT_EMAIL to enable lyrics. lrc.red requires an application name, link and contact email in every request."}
	}
	artist, title := "", ""
	if argument == "" {
		tracks, err := a.music.recent(ctx, username)
		if err != nil {
			return apiFailure(err)
		}
		if len(tracks) == 0 {
			return commandReply{content: "No recent track. Use Artist | Track."}
		}
		artist, title = tracks[0].Artist.Name, tracks[0].Name
	} else {
		parts := strings.SplitN(argument, "|", 2)
		if len(parts) != 2 {
			return commandReply{content: "Use Artist | Track, or leave empty for your latest track."}
		}
		artist, title = strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
	}
	var search struct {
		Hits []struct{ ISRC, Title, Artist string } `json:"hits"`
	}
	if err := a.music.lyricsGet(ctx, "/search.json?"+url.Values{"q": {artist + " " + title}}.Encode(), &search); err != nil {
		return commandReply{content: err.Error() + " • https://lrc.red"}
	}
	isrc := ""
	for _, hit := range search.Hits {
		if strings.EqualFold(strings.TrimSpace(hit.Artist), artist) && strings.EqualFold(strings.TrimSpace(hit.Title), title) {
			isrc = hit.ISRC
			break
		}
	}
	if isrc == "" {
		return commandReply{content: "No exact artist/track match found on lrc.red. Search: https://lrc.red/search?q=" + url.QueryEscape(artist+" "+title)}
	}
	if len(isrc) > 32 || strings.Trim(isrc, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789") != "" {
		return commandReply{content: "lrc.red returned an invalid recording identifier."}
	}
	var raw string
	if err := a.music.lyricsGet(ctx, "/s/"+isrc+".ttml", &raw); err != nil {
		return commandReply{content: err.Error() + " • https://lrc.red/s/" + isrc}
	}
	text, err := ttmlText(raw)
	if err != nil || strings.TrimSpace(text) == "" {
		return commandReply{content: "No readable lyrics available. View on lrc.red: https://lrc.red/s/" + isrc}
	}
	reply := analyticsEmbed(shortText(artist+" — "+title, 200), text)
	reply.embeds[0] = reply.embeds[0].WithURL("https://lrc.red/s/" + isrc).WithFooterText("Lyrics provided by lrc.red")
	reply.content = "Lyrics: https://lrc.red/s/" + isrc
	return reply
}
