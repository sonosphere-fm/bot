package application

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	api "sono-bot/internal/sonosphere"
	"strconv"
	"strings"
	"sync"
	"time"
)

type sonosphere struct {
	apiKey          string
	secret          string
	lyricsIdentity  string
	lyricsEndpoint  string
	endpoint        string
	http            *http.Client
	mu              sync.Mutex
	nextCall        time.Time
	requestInterval time.Duration
	shared          *api.Client
}

func newSonosphere(key string) *sonosphere {
	return &sonosphere{
		apiKey: key, endpoint: "https://sonosphere.fm/2.0/",
		requestInterval: 250 * time.Millisecond,
		http:            &http.Client{Timeout: 10 * time.Second},
	}
}

type sonosphereError struct {
	Code    int    `json:"error"`
	Message string `json:"message"`
}

func (e *sonosphereError) Error() string { return fmt.Sprintf("Sonosphere error %d", e.Code) }

type recentTrack struct {
	Name   string `json:"name"`
	Artist struct {
		Name string `json:"#text"`
	} `json:"artist"`
	Album struct {
		Name string `json:"#text"`
	} `json:"album"`
	Images []struct {
		URL string `json:"#text"`
	} `json:"image"`
	Attr struct {
		NowPlaying string `json:"nowplaying"`
	} `json:"@attr"`
	Date struct {
		Unix string `json:"uts"`
	} `json:"date"`
}

func (l *sonosphere) wait(ctx context.Context) error {
	l.mu.Lock()
	start := time.Now()
	if l.nextCall.After(start) {
		start = l.nextCall
	}
	l.nextCall = start.Add(l.requestInterval)
	l.mu.Unlock()

	timer := time.NewTimer(time.Until(start))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (l *sonosphere) request(ctx context.Context, method, username string, target any) error {
	return l.callAPI(ctx, method, url.Values{"user": {username}, "limit": {"1"}}, false, target)
}

func (l *sonosphere) apiClient() *api.Client {
	l.mu.Lock()
	defer l.mu.Unlock()
	base := strings.TrimSuffix(strings.TrimRight(l.endpoint, "/"), "/2.0")
	if l.shared == nil || l.shared.BaseURL != base || l.shared.HTTP != l.http || l.shared.Secret != l.secret {
		client := api.New(l.apiKey, l.secret)
		client.BaseURL, client.HTTP = base, l.http
		l.shared = client
	}
	return l.shared
}

func (l *sonosphere) callAPI(ctx context.Context, method string, params url.Values, signed bool, target any) error {
	if err := l.wait(ctx); err != nil {
		return err
	}
	ttl := time.Minute
	if signed || method == "user.getRecentTracks" {
		ttl = 0
	}
	err := l.apiClient().Call(ctx, method, params, signed, signed, ttl, target)
	var failure *api.APIError
	if errors.As(err, &failure) {
		if failure.Code == 29 {
			if failure.RetryAfter <= 0 {
				l.cooldown("")
			} else {
				l.cooldown(fmt.Sprint(max(1, int(failure.RetryAfter.Seconds())+1)))
			}
		}
		return &sonosphereError{Code: failure.Code}
	}
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("Sonosphere request failed")
	}
	return nil
}

func (l *sonosphere) cooldown(header string) {
	delay := 30 * time.Second
	if seconds, err := strconv.Atoi(header); err == nil && seconds > 0 {
		delay = time.Duration(min(seconds, 300)) * time.Second
	} else if date, err := http.ParseTime(header); err == nil && date.After(time.Now()) {
		delay = min(time.Until(date), 5*time.Minute)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if until := time.Now().Add(delay); until.After(l.nextCall) {
		l.nextCall = until
	}
}

func (l *sonosphere) user(ctx context.Context, username string) (string, error) {
	var response struct {
		User struct {
			Name string `json:"name"`
		} `json:"user"`
	}
	if err := l.request(ctx, "user.getInfo", username, &response); err != nil {
		return "", err
	}
	if response.User.Name == "" {
		return "", errors.New("Sonosphere returned an empty user")
	}
	return response.User.Name, nil
}

func (l *sonosphere) recent(ctx context.Context, username string) ([]recentTrack, error) {
	var response struct {
		Recent struct {
			Tracks []recentTrack `json:"track"`
		} `json:"recenttracks"`
	}
	err := l.request(ctx, "user.getRecentTracks", username, &response)
	if err == nil && len(response.Recent.Tracks) > 0 {
		track := &response.Recent.Tracks[0]
		for i := range track.Images {
			track.Images[i].URL = l.imageURL(track.Images[i].URL)
		}
		if track.Attr.NowPlaying == "true" && !hasArtwork(*track) {
			l.addNowPlayingArtwork(ctx, username, track)
		}
	}
	return response.Recent.Tracks, err
}

func hasArtwork(track recentTrack) bool {
	for _, image := range track.Images {
		if safeImageURL(image.URL) {
			return true
		}
	}
	return false
}

func (l *sonosphere) imageURL(raw string) string {
	base, err := url.Parse(l.endpoint)
	if err != nil || raw == "" {
		return ""
	}
	image, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return base.ResolveReference(image).String()
}

// Artwork is optional: a failed lookup must not prevent the track from being shown.
func (l *sonosphere) addNowPlayingArtwork(ctx context.Context, username string, track *recentTrack) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := l.wait(ctx); err != nil {
		return
	}
	endpoint, err := url.Parse(l.endpoint)
	if err != nil {
		return
	}
	endpoint.Path = "/api/user/nowplaying"
	endpoint.RawQuery = url.Values{"name": {username}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return
	}
	req.Header.Set("User-Agent", "SonoBot/1.0")
	resp, err := l.http.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests {
		l.cooldown(resp.Header.Get("Retry-After"))
	}
	if resp.StatusCode != http.StatusOK {
		return
	}
	var snapshot struct {
		NowPlaying *struct {
			Title    string `json:"title"`
			Artist   string `json:"artist"`
			ImageURL string `json:"imageUrl"`
		} `json:"nowPlaying"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&snapshot) != nil || snapshot.NowPlaying == nil {
		return
	}
	playing := snapshot.NowPlaying
	if !strings.EqualFold(strings.TrimSpace(playing.Title), strings.TrimSpace(track.Name)) ||
		!strings.EqualFold(strings.TrimSpace(playing.Artist), strings.TrimSpace(track.Artist.Name)) {
		return
	}
	image := l.imageURL(playing.ImageURL)
	if safeImageURL(image) {
		track.Images = append(track.Images, struct {
			URL string `json:"#text"`
		}{URL: image})
	}
}
