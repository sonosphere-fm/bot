package application

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// SpotifyRemoteConfig is supplied by main; this file never reads environment files.
// EncryptionKey must be a stable, independently generated 32-byte secret.
// RedirectURI must exactly match the URI registered in the Spotify developer app.
// With ListenAddress empty, mount the returned server.Handler in an existing server.
// Otherwise the helper binds synchronously and serves until ctx is cancelled.
type SpotifyRemoteConfig struct {
	Store                                *accountStore
	ClientID, RedirectURI, ListenAddress string
	EncryptionKey                        []byte
	HTTPClient                           *http.Client
	APIBaseURL, TokenURL, AuthorizeURL   string
}

type spotifyRemote struct {
	config SpotifyRemoteConfig
	aead   cipher.AEAD
	client *http.Client
	locks  sync.Map
	done   chan struct{}
}

var spotifyRemotes sync.Map // *accountStore -> *spotifyRemote; initialized by main

const spotifyCredentialName = "spotify:credentials:v1"
const spotifyPendingName = "spotify:oauth:v1"
const spotifyScopes = "user-read-playback-state user-modify-playback-state user-library-read user-library-modify"

var spotifyRemoteCommands = []commandDefinition{
	{"remote", "Privately connect, inspect, or disconnect Spotify remote control."},
	{"play", "Resume Spotify or play a track URL, URI, or search result."},
	{"queue", "Add a Spotify track URL, URI, or search result to your queue."},
	{"pause", "Pause your active Spotify device."},
	{"skip", "Skip to the next Spotify track."},
	{"previous", "Return to the previous Spotify track."},
	{"like", "Save a track to Spotify; defaults to the currently playing track."},
	{"unlike", "Remove a track from Spotify saved tracks; defaults to current playback."},
}

func isSpotifyRemoteCommand(command string) bool {
	for _, definition := range spotifyRemoteCommands {
		if definition.name == command {
			return true
		}
	}
	return false
}

type spotifyToken struct {
	Access    string `json:"access_token"`
	Refresh   string `json:"refresh_token"`
	Type      string `json:"token_type"`
	Scope     string `json:"scope"`
	ExpiresIn int64  `json:"expires_in"`
	ExpiresAt int64  `json:"expires_at"`
}

type spotifyPending struct {
	State, Verifier string
	ExpiresAt       int64
}

func startSpotifyOAuth(ctx context.Context, config SpotifyRemoteConfig) (*http.Server, error) {
	_, server, err := startSpotifyRemote(ctx, config)
	return server, err
}

func startSpotifyRemote(ctx context.Context, config SpotifyRemoteConfig) (*spotifyRemote, *http.Server, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if config.Store == nil || config.Store.db == nil || len(config.EncryptionKey) != 32 {
		return nil, nil, errors.New("Spotify requires a SQL store and a 32-byte encryption key")
	}
	if config.APIBaseURL == "" {
		config.APIBaseURL = "https://api.spotify.com/v1"
	}
	if config.TokenURL == "" {
		config.TokenURL = "https://accounts.spotify.com/api/token"
	}
	if config.AuthorizeURL == "" {
		config.AuthorizeURL = "https://accounts.spotify.com/authorize"
	}
	for _, endpoint := range []string{config.APIBaseURL, config.TokenURL, config.AuthorizeURL} {
		if !spotifySafeURL(endpoint) {
			return nil, nil, errors.New("Spotify endpoints require HTTPS (HTTP is allowed only on loopback)")
		}
	}
	if config.RedirectURI != "" {
		u, err := url.Parse(config.RedirectURI)
		if err != nil || !spotifySafeURL(config.RedirectURI) || u.RawQuery != "" || u.Fragment != "" || u.Path == "" || config.ClientID == "" {
			return nil, nil, errors.New("Spotify OAuth requires a client ID and an absolute callback URI with a path and no query")
		}
	} else if config.ListenAddress != "" {
		return nil, nil, errors.New("Spotify listener requires a redirect URI")
	}
	block, err := aes.NewCipher(config.EncryptionKey)
	if err != nil {
		return nil, nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, nil, err
	}
	client := &http.Client{Timeout: 15 * time.Second}
	if config.HTTPClient != nil {
		*client = *config.HTTPClient
	}
	// Do not forward bearer tokens or authorization codes through redirects.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	s := &spotifyRemote{config: config, aead: aead, client: client, done: make(chan struct{})}
	server := &http.Server{Handler: http.HandlerFunc(s.callback), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 20 * time.Second}
	var listener net.Listener
	if config.ListenAddress != "" {
		listener, err = net.Listen("tcp", config.ListenAddress)
		if err != nil {
			return nil, nil, fmt.Errorf("bind Spotify callback: %w", err)
		}
		server.Addr = listener.Addr().String()
	}
	if _, loaded := spotifyRemotes.LoadOrStore(config.Store, s); loaded {
		if listener != nil {
			_ = listener.Close()
		}
		return nil, nil, errors.New("Spotify remote already configured for this store")
	}
	if listener != nil {
		go func() { _ = server.Serve(listener) }()
	}
	go func() {
		defer close(s.done)
		<-ctx.Done()
		spotifyRemotes.CompareAndDelete(config.Store, s)
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if server.Shutdown(shutdown) != nil {
			_ = server.Close()
		}
	}()
	return s, server, nil
}

func spotifySafeURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return u.Scheme == "https" || (u.Scheme == "http" && ip != nil && ip.IsLoopback())
}

func (s *spotifyRemote) lock(owner string) func() {
	value, _ := s.locks.LoadOrStore(owner, &sync.Mutex{})
	mu := value.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

func (s *spotifyRemote) save(ctx context.Context, owner, name string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	nonce := make([]byte, s.aead.NonceSize())
	if _, err = rand.Read(nonce); err != nil {
		return err
	}
	sealed := s.aead.Seal(nonce, nonce, data, []byte(owner+"\x00"+name))
	_, err = s.config.Store.db.ExecContext(ctx, `INSERT INTO preferences(owner,name,value) VALUES(?,?,?) ON CONFLICT(owner,name) DO UPDATE SET value=excluded.value`, owner, name, base64.RawURLEncoding.EncodeToString(sealed))
	return err
}

func (s *spotifyRemote) load(ctx context.Context, owner, name string, target any) error {
	var encoded string
	err := s.config.Store.db.QueryRowContext(ctx, `SELECT value FROM preferences WHERE owner=? AND name=?`, owner, name).Scan(&encoded)
	if err != nil {
		return err
	}
	sealed, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil || len(sealed) < s.aead.NonceSize() {
		return errors.New("invalid Spotify credentials")
	}
	n := s.aead.NonceSize()
	data, err := s.aead.Open(nil, sealed[:n], sealed[n:], []byte(owner+"\x00"+name))
	if err != nil {
		return errors.New("cannot decrypt Spotify credentials")
	}
	return json.Unmarshal(data, target)
}

func (s *spotifyRemote) clear(ctx context.Context, owner string) error {
	_, err := s.config.Store.db.ExecContext(ctx, `DELETE FROM preferences WHERE owner=? AND name IN (?,?)`, owner, spotifyCredentialName, spotifyPendingName)
	return err
}

type spotifyHTTPError struct {
	Status     int
	RetryAfter string
}

func (e *spotifyHTTPError) Error() string {
	switch e.Status {
	case 401:
		return "Spotify authorization expired or was revoked; use remote connect again."
	case 403:
		return "Spotify denied this action. Check granted scopes, app access, and Spotify Premium for playback control."
	case 404:
		return "Spotify has no active playback device or could not find that resource. Open Spotify and start playback first."
	case 429:
		if seconds, err := strconv.Atoi(e.RetryAfter); err == nil && seconds >= 0 {
			return fmt.Sprintf("Spotify rate limited this request; retry after %d seconds.", seconds)
		}
		return "Spotify rate limited this request; try again later."
	default:
		return fmt.Sprintf("Spotify request failed (HTTP %d).", e.Status)
	}
}

func (s *spotifyRemote) request(ctx context.Context, method, endpoint, token, contentType string, body []byte, target any) (int, error) {
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, errors.New("could not create Spotify request")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return 0, errors.New("Spotify request could not be completed")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, &spotifyHTTPError{resp.StatusCode, resp.Header.Get("Retry-After")}
	}
	if resp.StatusCode == 204 || target == nil {
		return resp.StatusCode, nil
	}
	if err = json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(target); err != nil {
		return resp.StatusCode, errors.New("Spotify returned an invalid response")
	}
	return resp.StatusCode, nil
}

func (s *spotifyRemote) exchange(ctx context.Context, form url.Values) (spotifyToken, error) {
	form.Set("client_id", s.config.ClientID)
	var token spotifyToken
	_, err := s.request(ctx, http.MethodPost, s.config.TokenURL, "", "application/x-www-form-urlencoded", []byte(form.Encode()), &token)
	if err != nil {
		return token, err
	}
	if token.Access == "" || !strings.EqualFold(token.Type, "Bearer") || token.ExpiresIn <= 0 || token.ExpiresIn > 31536000 {
		return token, errors.New("Spotify returned an incomplete token response")
	}
	token.ExpiresAt = time.Now().Unix() + token.ExpiresIn
	return token, nil
}

func (s *spotifyRemote) refresh(ctx context.Context, owner string, token *spotifyToken) error {
	if token.Refresh == "" || s.config.ClientID == "" {
		return &spotifyHTTPError{Status: 401}
	}
	next, err := s.exchange(ctx, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {token.Refresh}})
	if err != nil {
		var failure *spotifyHTTPError
		if errors.As(err, &failure) && (failure.Status == 400 || failure.Status == 401) {
			return errors.New("Spotify could not refresh authorization; use remote connect again.")
		}
		return err
	}
	if next.Refresh == "" {
		next.Refresh = token.Refresh
	}
	if next.Scope == "" {
		next.Scope = token.Scope
	}
	if err = s.save(ctx, owner, spotifyCredentialName, next); err != nil {
		return errors.New("could not save refreshed Spotify credentials")
	}
	*token = next
	return nil
}

func (s *spotifyRemote) api(ctx context.Context, owner string, token *spotifyToken, method, path string, body []byte, target any) (int, error) {
	if token.ExpiresAt != 0 && token.ExpiresAt <= time.Now().Add(30*time.Second).Unix() {
		if err := s.refresh(ctx, owner, token); err != nil {
			return 0, err
		}
	}
	status, err := s.request(ctx, method, strings.TrimRight(s.config.APIBaseURL, "/")+path, token.Access, "application/json", body, target)
	if status == 401 && token.Refresh != "" {
		if err = s.refresh(ctx, owner, token); err != nil {
			return status, err
		}
		return s.request(ctx, method, strings.TrimRight(s.config.APIBaseURL, "/")+path, token.Access, "application/json", body, target)
	}
	return status, err
}

func (a *application) spotifyCommand(ctx context.Context, id, command, argument string) commandReply {
	caller, ok := ctx.Value(commandContextKey{}).(commandContext)
	private, _ := ctx.Value(privateResponseKey{}).(bool)
	if !ok || id == "" || caller.id != id || !private {
		return commandReply{content: "Spotify remote requires a private interaction with your explicit caller identity."}
	}
	value, ok := spotifyRemotes.Load(a.store)
	if !ok {
		return commandReply{content: "Spotify remote is not configured by the operator."}
	}
	s := value.(*spotifyRemote)
	unlock := s.lock(id)
	defer unlock()
	argument = strings.TrimSpace(argument)
	if command == "remote" {
		return s.remote(ctx, id, argument)
	}
	switch command {
	case "play", "queue", "pause", "skip", "previous", "like", "unlike":
	default:
		return commandReply{content: "Unknown Spotify remote command."}
	}
	var token spotifyToken
	if err := s.load(ctx, id, spotifyCredentialName, &token); err != nil {
		return commandReply{content: "Connect Spotify privately with remote connect first (or reconnect if credentials cannot be decrypted)."}
	}
	text, err := s.control(ctx, id, &token, command, argument)
	if err != nil {
		return commandReply{content: err.Error()}
	}
	return commandReply{content: text}
}

func spotifyRandom() (string, error) {
	data := make([]byte, 32)
	_, err := rand.Read(data)
	return base64.RawURLEncoding.EncodeToString(data), err
}

func (s *spotifyRemote) remote(ctx context.Context, owner, argument string) commandReply {
	if argument == "disconnect" {
		if err := s.clear(ctx, owner); err != nil {
			return commandReply{content: "Could not remove Spotify credentials."}
		}
		return commandReply{content: "Spotify credentials removed from this bot. To revoke the grant, remove the app in your Spotify account settings."}
	}
	if strings.HasPrefix(argument, "token ") {
		access := strings.TrimSpace(strings.TrimPrefix(argument, "token "))
		if access == "" || strings.ContainsAny(access, "\r\n\t ") || len(access) > 8192 {
			return commandReply{content: "Provide a valid bearer token privately using remote token TOKEN."}
		}
		// Verify before persisting; never include the supplied token in any response.
		var profile struct {
			ID string `json:"id"`
		}
		if _, err := s.request(ctx, http.MethodGet, strings.TrimRight(s.config.APIBaseURL, "/")+"/me", access, "", nil, &profile); err != nil {
			return commandReply{content: err.Error()}
		}
		if profile.ID == "" {
			return commandReply{content: "Spotify returned an incomplete account response; token was not saved."}
		}
		if err := s.save(ctx, owner, spotifyCredentialName, spotifyToken{Access: access, Type: "Bearer"}); err != nil {
			return commandReply{content: "Could not save Spotify credentials."}
		}
		return commandReply{content: "Spotify token connected. Manually supplied tokens cannot refresh; reconnect when it expires."}
	}
	if argument == "connect" {
		if s.config.ClientID == "" || s.config.RedirectURI == "" {
			return commandReply{content: "OAuth is not configured. The operator must supply a Spotify client ID and callback URI; you can also use remote token TOKEN privately."}
		}
		state, err := spotifyRandom()
		if err != nil {
			return commandReply{content: "Could not generate Spotify authorization state."}
		}
		verifier, err := spotifyRandom()
		if err != nil {
			return commandReply{content: "Could not generate Spotify PKCE verifier."}
		}
		pending := spotifyPending{state, verifier, time.Now().Add(10 * time.Minute).Unix()}
		if err = s.save(ctx, owner, spotifyPendingName, pending); err != nil {
			return commandReply{content: "Could not save Spotify authorization state."}
		}
		digest := sha256.Sum256([]byte(verifier))
		query := url.Values{"client_id": {s.config.ClientID}, "response_type": {"code"}, "redirect_uri": {s.config.RedirectURI}, "scope": {spotifyScopes}, "state": {state}, "code_challenge_method": {"S256"}, "code_challenge": {base64.RawURLEncoding.EncodeToString(digest[:])}}
		return commandReply{content: "Authorize Spotify in your browser (link expires in 10 minutes): " + s.config.AuthorizeURL + "?" + query.Encode()}
	}
	if argument != "" {
		return commandReply{content: "Use remote connect, remote token TOKEN, or remote disconnect."}
	}
	var token spotifyToken
	if err := s.load(ctx, owner, spotifyCredentialName, &token); err != nil {
		return commandReply{content: "Spotify is not connected. Use remote connect or remote token TOKEN privately."}
	}
	return commandReply{content: "Spotify credentials are saved. Commands: play [track/search], queue TRACK, pause, skip, previous, like [TRACK], unlike [TRACK]. Playback control requires an active Spotify device and Premium."}
}

func (s *spotifyRemote) callback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	u, _ := url.Parse(s.config.RedirectURI)
	if u == nil || u.Path == "" || r.URL.Path != u.Path {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		http.Error(w, "Method not allowed", 405)
		return
	}
	state := r.URL.Query().Get("state")
	if len(state) != 43 {
		http.Error(w, "Invalid OAuth state", 400)
		return
	}
	owner, pending, err := s.findPending(r.Context(), state)
	if err != nil {
		http.Error(w, "Invalid or expired OAuth state", 400)
		return
	}
	unlock := s.lock(owner)
	defer unlock()
	// Re-read under the owner lock so simultaneous callbacks cannot replay a code.
	var current spotifyPending
	if s.load(r.Context(), owner, spotifyPendingName, &current) != nil || current.State != pending.State || current.ExpiresAt <= time.Now().Unix() {
		http.Error(w, "Invalid or expired OAuth state", 400)
		return
	}
	if _, err = s.config.Store.db.ExecContext(r.Context(), `DELETE FROM preferences WHERE owner=? AND name=?`, owner, spotifyPendingName); err != nil {
		http.Error(w, "Could not consume OAuth state", 500)
		return
	}
	if r.URL.Query().Get("error") != "" {
		http.Error(w, "Spotify authorization was declined. Run remote connect to try again.", 400)
		return
	}
	code := r.URL.Query().Get("code")
	if code == "" || len(code) > 8192 {
		http.Error(w, "Missing authorization code; run remote connect again.", 400)
		return
	}
	token, err := s.exchange(r.Context(), url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {s.config.RedirectURI}, "code_verifier": {pending.Verifier}})
	if err != nil {
		http.Error(w, "Spotify authorization exchange failed; run remote connect again.", 502)
		return
	}
	if err = s.save(r.Context(), owner, spotifyCredentialName, token); err != nil {
		http.Error(w, "Could not save Spotify authorization", 500)
		return
	}
	_, _ = io.WriteString(w, "Spotify connected. You can close this window and return to Discord.")
}

func (s *spotifyRemote) findPending(ctx context.Context, state string) (string, spotifyPending, error) {
	// Pending states are encrypted like credentials; no bearer material is indexed in plaintext.
	rows, err := s.config.Store.db.QueryContext(ctx, `SELECT owner FROM preferences WHERE name=?`, spotifyPendingName)
	if err != nil {
		return "", spotifyPending{}, err
	}
	var owners []string
	for rows.Next() {
		var owner string
		if err = rows.Scan(&owner); err != nil {
			break
		}
		owners = append(owners, owner)
	}
	rowErr := rows.Err()
	_ = rows.Close() // release SQLite's single connection before load
	if err != nil {
		return "", spotifyPending{}, err
	}
	if rowErr != nil {
		return "", spotifyPending{}, rowErr
	}
	for _, owner := range owners {
		var pending spotifyPending
		if s.load(ctx, owner, spotifyPendingName, &pending) == nil && pending.State == state && pending.ExpiresAt > time.Now().Unix() {
			return owner, pending, nil
		}
	}
	return "", spotifyPending{}, sql.ErrNoRows
}

type spotifyTrack struct {
	ID      string `json:"id"`
	URI     string `json:"uri"`
	Name    string `json:"name"`
	Artists []struct {
		Name string `json:"name"`
	} `json:"artists"`
}

func (t spotifyTrack) label() string {
	var artists []string
	for _, artist := range t.Artists {
		artists = append(artists, artist.Name)
	}
	return shortText(t.Name+" — "+strings.Join(artists, ", "), 200)
}

var spotifyTrackID = regexp.MustCompile(`^[A-Za-z0-9]{22}$`)

func spotifyParseTrackID(argument string) (string, bool) {
	id := strings.TrimPrefix(argument, "spotify:track:")
	if u, err := url.Parse(argument); err == nil && u.Scheme == "https" && u.Host == "open.spotify.com" {
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(parts) == 2 && parts[0] == "track" {
			id = parts[1]
		}
	}
	return id, spotifyTrackID.MatchString(id)
}

func (s *spotifyRemote) track(ctx context.Context, owner string, token *spotifyToken, argument string) (spotifyTrack, error) {
	var track spotifyTrack
	if argument == "" {
		var playback struct {
			Item spotifyTrack `json:"item"`
		}
		status, err := s.api(ctx, owner, token, http.MethodGet, "/me/player/currently-playing", nil, &playback)
		if err != nil {
			return track, err
		}
		if status == 204 || !spotifyTrackID.MatchString(playback.Item.ID) {
			return track, errors.New("No Spotify track is currently playing.")
		}
		return playback.Item, nil
	}
	if id, ok := spotifyParseTrackID(argument); ok {
		_, err := s.api(ctx, owner, token, http.MethodGet, "/tracks/"+id, nil, &track)
		if err != nil {
			return track, err
		}
	} else {
		if strings.HasPrefix(argument, "spotify:") || strings.Contains(argument, "://") {
			return track, errors.New("Use a Spotify track URI, track URL, or search text.")
		}
		var result struct {
			Tracks struct {
				Items []spotifyTrack `json:"items"`
			} `json:"tracks"`
		}
		_, err := s.api(ctx, owner, token, http.MethodGet, "/search?"+url.Values{"q": {argument}, "type": {"track"}, "limit": {"1"}}.Encode(), nil, &result)
		if err != nil {
			return track, err
		}
		if len(result.Tracks.Items) == 0 {
			return track, errors.New("No Spotify track matched that search.")
		}
		track = result.Tracks.Items[0]
	}
	if !spotifyTrackID.MatchString(track.ID) || track.Name == "" {
		return track, errors.New("Spotify returned incomplete track metadata.")
	}
	track.URI = "spotify:track:" + track.ID
	return track, nil
}

func (s *spotifyRemote) control(ctx context.Context, owner string, token *spotifyToken, command, argument string) (string, error) {
	method, path, text := http.MethodPut, "", ""
	var body []byte
	switch command {
	case "pause":
		path, text = "/me/player/pause", "Spotify paused."
	case "skip":
		method, path, text = http.MethodPost, "/me/player/next", "Spotify skipped to the next track."
	case "previous":
		method, path, text = http.MethodPost, "/me/player/previous", "Spotify returned to the previous track."
	case "play":
		path, text = "/me/player/play", "Spotify playback resumed."
		if argument == "" {
			break
		}
		fallthrough
	case "queue", "like", "unlike":
		if command == "queue" && argument == "" {
			return "", errors.New("Use queue TRACK (a search, Spotify track URI, or URL).")
		}
		track, err := s.track(ctx, owner, token, argument)
		if err != nil {
			return "", err
		}
		text = "Spotify confirmed " + command + ": " + track.label()
		switch command {
		case "play":
			body, _ = json.Marshal(map[string]any{"uris": []string{track.URI}})
		case "queue":
			method, path = http.MethodPost, "/me/player/queue?"+url.Values{"uri": {track.URI}}.Encode()
		case "like", "unlike":
			path = "/me/tracks"
			if command == "unlike" {
				method = http.MethodDelete
			}
			body, _ = json.Marshal(map[string]any{"ids": []string{track.ID}})
		}
	}
	if argument != "" && (command == "pause" || command == "skip" || command == "previous") {
		return "", errors.New("This Spotify command does not take an argument.")
	}
	_, err := s.api(ctx, owner, token, method, path, body, nil)
	return text, err
}
