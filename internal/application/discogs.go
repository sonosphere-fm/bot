package application

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/disgoorg/disgo/discord"
)

// Integration contract (command registration/dispatch is deliberately separate):
// discogs set PUBLIC_USERNAME, discogs unlink, discogs status, discogs value on|off;
// collection [artist:TEXT | title:TEXT | format:TEXT] (filters combine with AND).
// id is the requesting Discord user; username is NOT a Discogs account fallback.
// A public link is an unverified bookmark, not ownership verification or OAuth.
// Discogs exposes only public collection data anonymously. Private collections
// and collection value require an authorized token; OAuth is not implemented.
//
// Optional personal tokens MUST be passed in a dedicated private slash option,
// never concatenated into argument. The future interaction handler must defer
// ephemerally BEFORE invoking discogsPrivateSlashContext and must exclude the
// option from all request/command logs. Discord still receives that slash option.
// Tokens live only in the request context, are never persisted, and must be sent
// again for each private collection read. Do not use this hook for text commands.
type discogsTokenKey struct{}
type discogsAPIKey struct{}

func discogsPrivateSlashContext(ctx context.Context, token string) context.Context {
	ctx = context.WithValue(ctx, privateResponseKey{}, true)
	return context.WithValue(ctx, discogsTokenKey{}, token)
}

const (
	discogsPageSize  = 100
	discogsMaxPages  = 5
	discogsMaxShown  = 10
	discogsUserAgent = "SonoBot/1.0 (Discogs collection integration)"
)

type discogsAPI struct {
	http  *http.Client
	root  string
	mu    sync.Mutex
	after time.Time
}

var defaultDiscogsAPI = &discogsAPI{http: &http.Client{Timeout: 15 * time.Second}, root: "https://api.discogs.com"}

func discogsClient(ctx context.Context) *discogsAPI {
	if client, ok := ctx.Value(discogsAPIKey{}).(*discogsAPI); ok {
		return client
	}
	return defaultDiscogsAPI
}

// Serialize requests and retain a process-wide cooldown; never automatically
// retry a 429. No raw HTTP errors/bodies/headers are returned or logged, because
// a remote server or transport can reflect Authorization into an error.
func (d *discogsAPI) get(ctx context.Context, path, token string, target any) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if time.Now().Before(d.after) {
		return errors.New("Discogs is rate-limiting requests; try again later.")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.root+path, nil)
	if err != nil {
		return errors.New("Could not create the Discogs request.")
	}
	req.Header.Set("User-Agent", discogsUserAgent)
	req.Header.Set("Accept", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Discogs token="+token)
	}
	client := *d.http
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return errors.New("Discogs could not be reached.")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests || resp.Header.Get("X-Discogs-Ratelimit-Remaining") == "0" {
		d.after = time.Now().Add(discogsRetryDelay(resp.Header.Get("Retry-After")))
	}
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return errors.New("Discogs denied access. The collection may be private or the personal token may be invalid; public linking does not grant access.")
	case http.StatusNotFound:
		return errors.New("Discogs user or collection not found.")
	case http.StatusTooManyRequests:
		return errors.New("Discogs is rate-limiting requests; try again later.")
	default:
		return errors.New("Discogs is unavailable; try again later.")
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, (2<<20)+1))
	if err != nil || len(data) > 2<<20 || json.Unmarshal(data, target) != nil {
		return errors.New("Discogs returned an invalid response.")
	}
	if token != "" && strings.Contains(string(data), token) {
		return errors.New("Discogs returned an unsafe response.")
	}
	return nil
}

func discogsRetryDelay(raw string) time.Duration {
	if seconds, err := strconv.Atoi(raw); err == nil && seconds > 0 {
		return time.Duration(min(seconds, 86400)) * time.Second
	}
	if date, err := http.ParseTime(raw); err == nil && time.Until(date) > 0 {
		return min(time.Until(date), 24*time.Hour)
	}
	return time.Minute
}

func discogsUsername(name string) bool {
	return len(name) > 0 && len(name) <= 100 && strings.Trim(name, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_.-") == "" && name != "." && name != ".."
}

func (a *application) discogsCommand(ctx context.Context, id, username, command, argument string) commandReply {
	_ = username // A Sonosphere username must never become an implicit Discogs link.
	if id == "" || a.store == nil {
		return commandReply{content: "A Discord account is required for Discogs settings."}
	}
	token, _ := ctx.Value(discogsTokenKey{}).(string)
	private, _ := ctx.Value(privateResponseKey{}).(bool)
	if token != "" && (!private || len(token) > 256 || strings.Trim(token, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-") != "") {
		return commandReply{content: "Use a valid personal token only in the dedicated private slash option."}
	}
	if command == "discogs" {
		return a.discogsSettings(ctx, id, strings.TrimSpace(argument))
	}
	if command != "collection" {
		return commandReply{content: discogsHelp}
	}
	filters, err := discogsFilters(argument)
	if err != nil {
		return commandReply{content: err.Error()}
	}
	name := a.store.preference(ctx, id, "discogs:username")
	if !discogsUsername(name) {
		return commandReply{content: "Link a public Discogs username first with `/discogs set PUBLIC_USERNAME`."}
	}
	return a.discogsCollection(ctx, id, name, token, filters)
}

const discogsHelp = "Use `/discogs set PUBLIC_USERNAME`, `/discogs unlink`, `/discogs status`, or `/discogs value on|off`. Browse with `/collection artist:NAME | title:TITLE | format:Vinyl`. Public linking is unverified, not OAuth. Never put a personal token in command text; use only the dedicated private slash option."

func (a *application) discogsSettings(ctx context.Context, id, argument string) commandReply {
	parts := strings.Fields(argument)
	if len(parts) == 0 {
		return commandReply{content: discogsHelp}
	}
	switch {
	case len(parts) == 2 && parts[0] == "set" && discogsUsername(parts[1]):
		// Validate access before replacing a link; a private slash token can
		// authorize this read, but is not proof of ownership of the named user.
		var page discogsCollectionPage
		path := "/users/" + url.PathEscape(parts[1]) + "/collection/folders/0/releases?per_page=1&page=1"
		token, _ := ctx.Value(discogsTokenKey{}).(string)
		if err := discogsClient(ctx).get(ctx, path, token, &page); err != nil {
			return commandReply{content: err.Error()}
		}
		if !page.valid(1) {
			return commandReply{content: "Discogs returned an invalid collection response."}
		}
		if err := a.store.setPreference(ctx, id, "discogs:username", parts[1]); err != nil {
			return commandReply{content: "Could not save Discogs settings."}
		}
		return commandReply{content: "Public Discogs link saved (unverified; not OAuth). No token is stored. Collection value is shown only when explicitly enabled with `/discogs value on`."}
	case len(parts) == 1 && parts[0] == "unlink":
		_, err := a.store.db.ExecContext(ctx, "DELETE FROM preferences WHERE owner=? AND name IN ('discogs:username','discogs:value')", id)
		if err != nil {
			return commandReply{content: "Could not remove Discogs settings."}
		}
		return commandReply{content: "Discogs link and value preference removed. No personal token was stored."}
	case len(parts) == 1 && parts[0] == "status":
		name := a.store.preference(ctx, id, "discogs:username")
		if !discogsUsername(name) {
			return commandReply{content: "No Discogs link. " + discogsHelp}
		}
		value := "off"
		if a.store.preference(ctx, id, "discogs:value") == "on" {
			value = "on"
		}
		return commandReply{content: "Public Discogs link: https://www.discogs.com/user/" + url.PathEscape(name) + " (unverified; not OAuth). Value display: " + value + ". Private access requires a personal token for each private slash request; no token is stored."}
	case len(parts) == 2 && parts[0] == "value" && (parts[1] == "on" || parts[1] == "off"):
		if err := a.store.setPreference(ctx, id, "discogs:value", parts[1]); err != nil {
			return commandReply{content: "Could not save Discogs settings."}
		}
		return commandReply{content: "Discogs value display: " + parts[1] + ". Value requires an authorized personal token in a private slash request."}
	default:
		return commandReply{content: discogsHelp}
	}
}

type discogsFilter struct{ field, text string }

func discogsFilters(argument string) ([]discogsFilter, error) {
	var filters []discogsFilter
	if strings.TrimSpace(argument) == "" {
		return filters, nil
	}
	if len(argument) > 500 {
		return nil, errors.New("Collection filters are too long.")
	}
	for _, part := range strings.Split(argument, "|") {
		key, text, ok := strings.Cut(strings.TrimSpace(part), ":")
		key, text = strings.ToLower(strings.TrimSpace(key)), strings.ToLower(strings.TrimSpace(text))
		if !ok || text == "" || (key != "artist" && key != "title" && key != "format") || len(filters) >= 3 {
			return nil, errors.New("Use `/collection artist:NAME | title:TITLE | format:Vinyl` with up to three nonempty filters.")
		}
		filters = append(filters, discogsFilter{key, text})
	}
	return filters, nil
}

type discogsRelease struct {
	ID    int `json:"id"`
	Basic struct {
		ID      int    `json:"id"`
		Title   string `json:"title"`
		Artists []struct {
			Name string `json:"name"`
		} `json:"artists"`
		Formats []struct {
			Name         string   `json:"name"`
			Descriptions []string `json:"descriptions"`
		} `json:"formats"`
	} `json:"basic_information"`
}

func (r discogsRelease) labels() (string, string) {
	var artists, formats []string
	for _, artist := range r.Basic.Artists {
		artists = append(artists, artist.Name)
	}
	for _, format := range r.Basic.Formats {
		formats = append(formats, format.Name)
		formats = append(formats, format.Descriptions...)
	}
	return strings.Join(artists, ", "), strings.Join(formats, ", ")
}

func (r discogsRelease) matches(filters []discogsFilter) bool {
	artist, format := r.labels()
	values := map[string]string{"artist": artist, "title": r.Basic.Title, "format": format}
	for _, filter := range filters {
		if !strings.Contains(strings.ToLower(values[filter.field]), filter.text) {
			return false
		}
	}
	return true
}

type discogsCollectionPage struct {
	Pagination *struct {
		Page  int `json:"page"`
		Pages int `json:"pages"`
		Items int `json:"items"`
	} `json:"pagination"`
	Releases *[]discogsRelease `json:"releases"`
}

func (p discogsCollectionPage) valid(page int) bool {
	return p.Pagination != nil && p.Releases != nil && p.Pagination.Page == page && p.Pagination.Pages >= 0 && p.Pagination.Items >= 0 && (p.Pagination.Pages >= page || (page == 1 && p.Pagination.Items == 0))
}

func (a *application) discogsCollection(ctx context.Context, id, name, token string, filters []discogsFilter) commandReply {
	// Bound the entire command, including all pages and optional value request.
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	base := "/users/" + url.PathEscape(name) + "/collection"
	client := discogsClient(ctx)
	var lines []string
	scanned, matches, total, pages := 0, 0, 0, 1
	for page := 1; page <= min(pages, discogsMaxPages); page++ {
		var result discogsCollectionPage
		path := fmt.Sprintf("%s/folders/0/releases?per_page=%d&page=%d", base, discogsPageSize, page)
		if err := client.get(ctx, path, token, &result); err != nil {
			return commandReply{content: err.Error()}
		}
		if !result.valid(page) || len(*result.Releases) > discogsPageSize {
			return commandReply{content: "Discogs returned an invalid collection response."}
		}
		pages, total = max(result.Pagination.Pages, 1), result.Pagination.Items
		for _, release := range *result.Releases {
			scanned++
			if !release.matches(filters) {
				continue
			}
			matches++
			if len(lines) < discogsMaxShown {
				artist, format := release.labels()
				lines = append(lines, fmt.Sprintf("%s — %s (%s)", discogsLabel(artist, 50), discogsLabel(release.Basic.Title, 70), discogsLabel(format, 45)))
			}
		}
	}
	if len(lines) == 0 {
		lines = append(lines, "No matching releases in the scanned collection pages.")
	}
	footer := fmt.Sprintf("%d matches • showing %d • scanned %d of %d releases", matches, min(matches, discogsMaxShown), scanned, total)
	if pages > discogsMaxPages || scanned < total {
		footer += " • partial scan (maximum 5 pages / 500 releases); matches are not a collection-wide total"
	}
	if a.store.preference(ctx, id, "discogs:value") == "on" {
		lines = append(lines, discogsValue(ctx, client, base, token))
	}
	embed := discord.NewEmbed().WithTitle("Discogs collection — " + name).
		WithURL("https://www.discogs.com/user/" + url.PathEscape(name) + "/collection").
		WithDescription(strings.Join(lines, "\n")).WithFooterText(footer).WithColor(0x333333)
	return commandReply{embeds: []discord.Embed{embed}}
}

func discogsValue(ctx context.Context, client *discogsAPI, base, token string) string {
	if token == "" {
		return "Collection value unavailable: use an authorized personal token in a private slash request."
	}
	var value struct{ Minimum, Median, Maximum string }
	if err := client.get(ctx, base+"/value", token, &value); err != nil {
		return "Collection value unavailable. " + err.Error()
	}
	if value.Minimum == "" || value.Median == "" || value.Maximum == "" {
		return "Collection value unavailable."
	}
	return "Whole-collection estimated value (not filtered): " + discogsLabel(value.Minimum, 40) + " / " + discogsLabel(value.Median, 40) + " / " + discogsLabel(value.Maximum, 40) + " (minimum / median / maximum)."
}

func discogsLabel(text string, limit int) string {
	text = shortText(strings.Join(strings.Fields(text), " "), limit)
	return strings.NewReplacer("\\", "\\\\", "*", "\\*", "_", "\\_", "`", "\\`", "[", "\\[", "]", "\\]", "@", "＠", "<", "‹", ">", "›", "|", "\\|").Replace(text)
}
