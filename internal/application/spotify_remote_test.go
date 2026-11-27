package application

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const spotifyTestID = "0123456789ABCDEFGHIJKL"
const spotifyTestTrack = `{"id":"0123456789ABCDEFGHIJKL","uri":"spotify:track:0123456789ABCDEFGHIJKL","name":"Song","artists":[{"name":"Artist"}]}`

func spotifyTestContext(owner string) context.Context {
	ctx := context.WithValue(context.Background(), commandContextKey{}, commandContext{id: owner})
	return context.WithValue(ctx, privateResponseKey{}, true)
}

func spotifyTestApp(t *testing.T, handler http.HandlerFunc) (*application, *spotifyRemote, *http.Server) {
	t.Helper()
	store, err := openStore(filepath.Join(t.TempDir(), "spotify.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.db.Close() })
	endpoint := httptest.NewServer(handler)
	t.Cleanup(endpoint.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	server, err := startSpotifyOAuth(ctx, SpotifyRemoteConfig{
		Store: store, ClientID: "client", RedirectURI: "http://127.0.0.1:9876/callback",
		EncryptionKey: []byte("0123456789abcdef0123456789abcdef"),
		APIBaseURL:    endpoint.URL, TokenURL: endpoint.URL + "/token", AuthorizeURL: endpoint.URL + "/authorize",
	})
	if err != nil {
		t.Fatal(err)
	}
	value, _ := spotifyRemotes.Load(store)
	return &application{store: store}, value.(*spotifyRemote), server
}

func TestSpotifyPrivateIdentityAndEncryptedToken(t *testing.T) {
	var calls atomic.Int32
	app, remote, _ := spotifyTestApp(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/me" || r.Header.Get("Authorization") != "Bearer very-private-token" {
			t.Errorf("unexpected request %s", r.URL.Path)
		}
		fmt.Fprint(w, `{"id":"spotify-owner"}`)
	})
	for _, ctx := range []context.Context{context.Background(), context.WithValue(context.Background(), privateResponseKey{}, true), spotifyTestContext("other"), context.WithValue(spotifyTestContext("1"), privateResponseKey{}, false)} {
		if reply := app.spotifyCommand(ctx, "1", "remote", "token very-private-token"); !strings.Contains(reply.content, "explicit caller") {
			t.Fatal(reply.content)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("unauthorized request reached network")
	}
	ctx := spotifyTestContext("1")
	if reply := app.spotifyCommand(ctx, "1", "remote", "token very-private-token"); !strings.Contains(reply.content, "connected") || strings.Contains(reply.content, "very-private-token") {
		t.Fatal(reply.content)
	}
	var raw string
	if err := app.store.db.QueryRow(`SELECT value FROM preferences WHERE owner=? AND name=?`, "1", spotifyCredentialName).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(raw, "very-private-token") || json.Valid([]byte(raw)) {
		t.Fatal("credentials not encrypted")
	}
	var token spotifyToken
	if err := remote.load(ctx, "1", spotifyCredentialName, &token); err != nil || token.Access != "very-private-token" {
		t.Fatalf("token did not round trip: %v", err)
	}
	if _, err := app.store.db.Exec(`INSERT INTO preferences(owner,name,value) VALUES(?,?,?)`, "other", spotifyCredentialName, raw); err != nil {
		t.Fatal(err)
	}
	if err := remote.load(ctx, "other", spotifyCredentialName, &token); err == nil {
		t.Fatal("ciphertext portable across owners")
	}
	app.spotifyCommand(ctx, "1", "remote", "disconnect")
	if err := remote.load(ctx, "1", spotifyCredentialName, &token); err == nil {
		t.Fatal("credentials retained")
	}
}

func TestSpotifyOAuthPKCECallbackReplayAndRefresh(t *testing.T) {
	var verifier string
	var refreshes atomic.Int32
	app, remote, callback := spotifyTestApp(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			if err := r.ParseForm(); err != nil {
				t.Error(err)
			}
			if r.Form.Get("client_id") != "client" {
				t.Error("missing client ID")
			}
			if r.Form.Get("grant_type") == "authorization_code" {
				if r.Form.Get("code_verifier") != verifier || r.Form.Get("code") != "auth-code" || r.Form.Get("redirect_uri") != "http://127.0.0.1:9876/callback" {
					t.Error("bad PKCE exchange")
				}
				fmt.Fprint(w, `{"access_token":"first","refresh_token":"refresh-secret","token_type":"Bearer","expires_in":3600}`)
			} else {
				refreshes.Add(1)
				if r.Form.Get("refresh_token") != "refresh-secret" {
					t.Error("refresh token missing")
				}
				fmt.Fprint(w, `{"access_token":"refreshed","token_type":"Bearer","expires_in":3600}`)
			}
		case "/me/player/pause":
			if r.Header.Get("Authorization") == "Bearer first" {
				w.WriteHeader(401)
				return
			}
			if r.Header.Get("Authorization") != "Bearer refreshed" {
				t.Error("wrong refreshed access")
			}
			w.WriteHeader(204)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(500)
		}
	})
	ctx := spotifyTestContext("1")
	reply := app.spotifyCommand(ctx, "1", "remote", "connect")
	u, err := url.Parse(strings.TrimPrefix(reply.content, "Authorize Spotify in your browser (link expires in 10 minutes): "))
	if err != nil {
		t.Fatal(err)
	}
	var pending spotifyPending
	if err = remote.load(ctx, "1", spotifyPendingName, &pending); err != nil {
		t.Fatal(err)
	}
	verifier = pending.Verifier
	digest := sha256.Sum256([]byte(verifier))
	if len(verifier) != 43 || u.Query().Get("code_challenge") != base64.RawURLEncoding.EncodeToString(digest[:]) || u.Query().Get("code_challenge_method") != "S256" || u.Query().Get("state") != pending.State {
		t.Fatal("invalid PKCE link")
	}
	call := func(query string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		callback.Handler.ServeHTTP(w, httptest.NewRequest("GET", "/callback?"+query, nil))
		return w
	}
	if w := call("state=" + strings.Repeat("x", 43) + "&code=auth-code"); w.Code != 400 {
		t.Fatal(w.Code)
	}
	query := url.Values{"state": {pending.State}, "code": {"auth-code"}}.Encode()
	if w := call(query); w.Code != 200 || !strings.Contains(w.Body.String(), "connected") {
		t.Fatalf("callback: %d %s", w.Code, w.Body.String())
	}
	if w := call(query); w.Code != 400 {
		t.Fatal("OAuth replay allowed")
	}
	if reply = app.spotifyCommand(ctx, "1", "pause", ""); !strings.Contains(reply.content, "paused") {
		t.Fatal(reply.content)
	}
	if refreshes.Load() != 1 {
		t.Fatal("401 refresh not performed exactly once")
	}
	var token spotifyToken
	if err = remote.load(ctx, "1", spotifyCredentialName, &token); err != nil || token.Refresh != "refresh-secret" || token.Access != "refreshed" {
		t.Fatalf("refreshed credentials not retained: %v", err)
	}
	token.ExpiresAt = time.Now().Add(-time.Minute).Unix()
	if err = remote.save(ctx, "1", spotifyCredentialName, token); err != nil {
		t.Fatal(err)
	}
	if reply = app.spotifyCommand(ctx, "1", "pause", ""); !strings.Contains(reply.content, "paused") {
		t.Fatal(reply.content)
	}
	if refreshes.Load() != 2 {
		t.Fatal("proactive refresh missing")
	}
}

func TestSpotifyControlsAndMetadata(t *testing.T) {
	var writes []string
	app, remote, _ := spotifyTestApp(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer access" {
			t.Error("missing authorization")
		}
		if r.Method == http.MethodGet {
			switch r.URL.Path {
			case "/search":
				if r.URL.Query().Get("q") != "Artist Song" || r.URL.Query().Get("type") != "track" {
					t.Error("bad search")
				}
				fmt.Fprint(w, `{"tracks":{"items":[`+spotifyTestTrack+`]}}`)
			case "/tracks/" + spotifyTestID:
				fmt.Fprint(w, spotifyTestTrack)
			case "/me/player/currently-playing":
				fmt.Fprint(w, `{"item":`+spotifyTestTrack+`}`)
			default:
				t.Errorf("unexpected GET %s", r.URL.Path)
			}
			return
		}
		writes = append(writes, r.Method+" "+r.URL.Path)
		switch r.URL.Path {
		case "/me/player/play":
			if r.ContentLength > 0 {
				var body struct {
					URIs []string `json:"uris"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.URIs) != 1 || body.URIs[0] != "spotify:track:"+spotifyTestID {
					t.Error("bad playback body")
				}
			}
		case "/me/player/queue":
			if r.URL.Query().Get("uri") != "spotify:track:"+spotifyTestID {
				t.Error("bad queue URI")
			}
		case "/me/tracks":
			var body struct {
				IDs []string `json:"ids"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.IDs) != 1 || body.IDs[0] != spotifyTestID {
				t.Error("bad library body")
			}
		}
		w.WriteHeader(204)
	})
	ctx := spotifyTestContext("1")
	if err := remote.save(ctx, "1", spotifyCredentialName, spotifyToken{Access: "access"}); err != nil {
		t.Fatal(err)
	}
	commands := [][2]string{{"play", ""}, {"play", "Artist Song"}, {"queue", "https://open.spotify.com/track/" + spotifyTestID + "?si=x"}, {"pause", ""}, {"skip", ""}, {"previous", ""}, {"like", ""}, {"unlike", "spotify:track:" + spotifyTestID}}
	for _, command := range commands {
		reply := app.spotifyCommand(ctx, "1", command[0], command[1])
		if !strings.Contains(reply.content, "Spotify") || strings.Contains(reply.content, "failed") {
			t.Fatalf("%s: %s", command[0], reply.content)
		}
		if (command[0] == "queue" || command[0] == "like" || command[0] == "unlike" || command[1] == "Artist Song") && !strings.Contains(reply.content, "Song — Artist") {
			t.Fatal("metadata missing: " + reply.content)
		}
	}
	want := []string{"PUT /me/player/play", "PUT /me/player/play", "POST /me/player/queue", "PUT /me/player/pause", "POST /me/player/next", "POST /me/player/previous", "PUT /me/tracks", "DELETE /me/tracks"}
	if fmt.Sprint(writes) != fmt.Sprint(want) {
		t.Fatalf("writes %v", writes)
	}
}

func TestSpotifyHTTPFailuresAndNoPlayback(t *testing.T) {
	for _, status := range []int{401, 403, 404, 429, 500} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			var calls atomic.Int32
			app, remote, _ := spotifyTestApp(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Retry-After", "17")
				w.WriteHeader(status)
				fmt.Fprint(w, `{"error":{"message":"sensitive-upstream-content"}}`)
			})
			ctx := spotifyTestContext("1")
			if err := remote.save(ctx, "1", spotifyCredentialName, spotifyToken{Access: "secret"}); err != nil {
				t.Fatal(err)
			}
			reply := app.spotifyCommand(ctx, "1", "pause", "")
			if strings.Contains(reply.content, "paused") || strings.Contains(reply.content, "sensitive") || calls.Load() != 1 {
				t.Fatal(reply.content)
			}
			if status == 429 && !strings.Contains(reply.content, "17 seconds") {
				t.Fatal(reply.content)
			}
		})
	}
	app, remote, _ := spotifyTestApp(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
	ctx := spotifyTestContext("1")
	if err := remote.save(ctx, "1", spotifyCredentialName, spotifyToken{Access: "access"}); err != nil {
		t.Fatal(err)
	}
	if reply := app.spotifyCommand(ctx, "1", "like", ""); !strings.Contains(reply.content, "No Spotify track") {
		t.Fatal(reply.content)
	}
}

func TestSpotifyExpiredAndDeniedOAuth(t *testing.T) {
	app, remote, callback := spotifyTestApp(t, func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected API request") })
	ctx := spotifyTestContext("1")
	for _, expired := range []bool{true, false} {
		app.spotifyCommand(ctx, "1", "remote", "connect")
		var pending spotifyPending
		if err := remote.load(ctx, "1", spotifyPendingName, &pending); err != nil {
			t.Fatal(err)
		}
		if expired {
			pending.ExpiresAt = time.Now().Add(-time.Second).Unix()
			if err := remote.save(ctx, "1", spotifyPendingName, pending); err != nil {
				t.Fatal(err)
			}
		}
		w := httptest.NewRecorder()
		callback.Handler.ServeHTTP(w, httptest.NewRequest("GET", "/callback?"+url.Values{"state": {pending.State}, "error": {"access_denied"}}.Encode(), nil))
		if w.Code != 400 {
			t.Fatal(w.Code)
		}
		if !expired {
			if err := remote.load(ctx, "1", spotifyPendingName, &pending); err == nil {
				t.Fatal("denied state not consumed")
			}
		}
	}
}

func TestSpotifyRefreshFailureDoesNotControlPlayback(t *testing.T) {
	var calls atomic.Int32
	app, remote, _ := spotifyTestApp(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/token" {
			t.Error("playback attempted after refresh failure")
		}
		w.WriteHeader(400)
		fmt.Fprint(w, `{"error":"invalid_grant","error_description":"private-description"}`)
	})
	ctx := spotifyTestContext("1")
	original := spotifyToken{Access: "old", Refresh: "revoked", ExpiresAt: time.Now().Add(-time.Hour).Unix()}
	if err := remote.save(ctx, "1", spotifyCredentialName, original); err != nil {
		t.Fatal(err)
	}
	reply := app.spotifyCommand(ctx, "1", "pause", "")
	if calls.Load() != 1 || strings.Contains(reply.content, "paused") || strings.Contains(reply.content, "private-description") {
		t.Fatal(reply.content)
	}
	var saved spotifyToken
	if err := remote.load(ctx, "1", spotifyCredentialName, &saved); err != nil || saved.Access != original.Access {
		t.Fatal("failed refresh replaced credentials")
	}
}

func TestSpotifySearchMissAndMalformedResponse(t *testing.T) {
	for _, response := range []string{`{"tracks":{"items":[]}}`, `not-json`} {
		t.Run(response, func(t *testing.T) {
			app, remote, _ := spotifyTestApp(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/search" || r.Method != "GET" {
					t.Error("write after failed metadata lookup")
				}
				fmt.Fprint(w, response)
			})
			ctx := spotifyTestContext("1")
			if err := remote.save(ctx, "1", spotifyCredentialName, spotifyToken{Access: "token"}); err != nil {
				t.Fatal(err)
			}
			reply := app.spotifyCommand(ctx, "1", "play", "missing")
			if strings.Contains(reply.content, "confirmed") || strings.Contains(reply.content, "resumed") {
				t.Fatal(reply.content)
			}
		})
	}
}
