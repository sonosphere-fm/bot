package application

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testApp(t *testing.T, handler http.HandlerFunc) *application {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	store, err := openStore(filepath.Join(t.TempDir(), "accounts.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.db.Close() })
	client := newSonosphere("test-api-key")
	client.endpoint = server.URL
	client.http = server.Client()
	client.http.Transport = localTestTransport{base: client.http.Transport, origin: server.URL}
	return &application{store: store, music: client}
}

type localTestTransport struct {
	base   http.RoundTripper
	origin string
}

func (t localTestTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.URL.Scheme+"://"+request.URL.Host != t.origin {
		return nil, errors.New("external requests disabled in tests")
	}
	return t.base.RoundTrip(request)
}

func TestAccountLifecycle(t *testing.T) {
	app := testApp(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("method") != "user.getInfo" || r.URL.Query().Get("api_key") != "test-api-key" {
			t.Error("missing Sonosphere method or API key")
		}
		if r.URL.Query().Get("user") == "missing" {
			w.Write([]byte(`{"error":6,"message":"User not found"}`))
			return
		}
		w.Write([]byte(`{"user":{"name":"CanonicalUser"}}`))
	})
	ctx := context.Background()
	if got := app.execute(ctx, "123", "fm", ""); !strings.Contains(got.content, "Link your Sonosphere") {
		t.Fatalf("unlinked response: %+v", got)
	}
	app.execute(ctx, "123", "login", "validuser")
	if _, err := app.store.username(ctx, "123"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("username login must not create an account")
	}
	if err := app.store.link(ctx, "123", "CanonicalUser"); err != nil {
		t.Fatal(err)
	}
	if got := app.execute(ctx, "123", "lastfm", ""); !strings.Contains(got.content, "/CanonicalUser") {
		t.Fatalf("profile response: %+v", got)
	}
	app.execute(ctx, "123", "login", "missing")
	if username, _ := app.store.username(ctx, "123"); username != "CanonicalUser" {
		t.Fatal("failed login overwrote existing account")
	}
	if err := app.store.link(ctx, "456", "OtherUser"); err != nil {
		t.Fatal(err)
	}
	app.execute(ctx, "123", "remove", "")
	if _, err := app.store.username(ctx, "123"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("account not deleted: %v", err)
	}
	if username, _ := app.store.username(ctx, "456"); username != "OtherUser" {
		t.Fatal("removal affected another user")
	}
}

func TestStorePersistsAndSwitchesAccounts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "accounts.db")
	store, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, username := range []string{"first", "second"} {
		if err := store.link(ctx, "123", username); err != nil {
			t.Fatal(err)
		}
	}
	store.db.Close()
	store, err = openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.db.Close()
	if username, err := store.username(ctx, "123"); err != nil || username != "second" {
		t.Fatalf("persisted username = %q, err = %v", username, err)
	}
}

func TestNowPlayingAndHistory(t *testing.T) {
	for _, state := range []string{"playing", "previous", "empty", "private"} {
		t.Run(state, func(t *testing.T) {
			app := testApp(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("method") != "user.getRecentTracks" {
					t.Error("wrong API method")
				}
				responses := map[string]string{
					"playing":  `{"recenttracks":{"track":[{"name":"Song","artist":{"#text":"Artist"},"album":{"#text":"Album"},"@attr":{"nowplaying":"true"},"image":[{"#text":"https://example.com/cover.jpg"}]}]}}`,
					"previous": `{"recenttracks":{"track":[{"name":"Song","artist":{"#text":"Artist"},"date":{"uts":"1700000000"}}]}}`,
					"empty":    `{"recenttracks":{"track":[]}}`,
					"private":  `{"error":17,"message":"Private"}`,
				}
				w.Write([]byte(responses[state]))
			})
			reply := app.nowPlaying(context.Background(), "testuser")
			switch state {
			case "playing":
				if len(reply.embeds) != 1 || !strings.HasPrefix(reply.embeds[0].Title, "Now playing") {
					t.Fatalf("playing response: %+v", reply)
				}
				if reply.embeds[0].Image == nil || len(reply.embeds[0].Fields) != 3 {
					t.Fatal("missing album art or track details")
				}
			case "previous":
				if len(reply.embeds) != 1 || reply.embeds[0].Timestamp == nil {
					t.Fatalf("latest scrobble response: %+v", reply)
				}
			case "empty":
				if !strings.Contains(reply.content, "No listening history") {
					t.Fatal(reply.content)
				}
			case "private":
				if !strings.Contains(reply.content, "private") {
					t.Fatal(reply.content)
				}
			}
		})
	}
}

func TestSonosphereFailures(t *testing.T) {
	for _, status := range []int{http.StatusTooManyRequests, http.StatusServiceUnavailable, http.StatusOK} {
		app := testApp(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(status)
			w.Write([]byte("not json"))
		})
		_, err := app.music.user(context.Background(), "testuser")
		if err == nil || strings.Contains(err.Error(), "test-api-key") {
			t.Fatalf("expected sanitized error, got %v", err)
		}
		if status == http.StatusTooManyRequests && time.Until(app.music.nextCall) < 50*time.Second {
			t.Fatal("Retry-After cooldown not applied")
		}
	}
}

func TestSonosphereDeadline(t *testing.T) {
	app := testApp(t, func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := app.music.user(ctx, "testuser"); err == nil {
		t.Fatal("expected request deadline error")
	}
	app.music.nextCall = time.Now().Add(time.Minute)
	if err := app.music.wait(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("rate-limiter did not honor deadline: %v", err)
	}
}

func TestSonosphereConfiguration(t *testing.T) {
	if got := newSonosphere("key").endpoint; got != "https://sonosphere.fm/2.0/" {
		t.Fatalf("unexpected API endpoint %q", got)
	}
	if got := profileURL("cat"); got != "https://sonosphere.fm/user/cat" {
		t.Fatalf("unexpected profile URL %q", got)
	}
	if !validUsername("a-longer-sonosphere-username") || !validUsername("cat") {
		t.Fatal("Last.fm-specific username restrictions still applied")
	}
	for _, invalid := range []string{"", "two names", "cat\n", "cat\x00"} {
		if validUsername(invalid) {
			t.Fatalf("invalid username accepted: %q", invalid)
		}
	}
}

func TestMentionParsing(t *testing.T) {
	for _, input := range []string{"<@123> fm", "<@!123> FM", "  <@123>  fm\n"} {
		command, argument, ok := parseMention(input, "123")
		if !ok || command != "fm" || argument != "" {
			t.Fatalf("couldn't parse %q", input)
		}
	}
	for _, input := range []string{"hello <@123> fm", "<@456> fm", "<@123>", "<@123> unknown"} {
		if _, _, ok := parseMention(input, "123"); ok {
			t.Fatalf("unexpected command: %q", input)
		}
	}
	if command, argument, ok := parseMention("<@123> login testuser", "123"); !ok || command != "login" || argument != "testuser" {
		t.Fatal("login argument not parsed")
	}
}
