package application

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type discogsTransport func(*http.Request) (*http.Response, error)

func (f discogsTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func discogsFixture(t *testing.T, handler discogsTransport) (*application, context.Context) {
	t.Helper()
	store, err := openStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.db.Close() })
	client := &discogsAPI{root: "https://api.discogs.com", http: &http.Client{Transport: handler}}
	ctx := context.WithValue(context.Background(), discogsAPIKey{}, client)
	return &application{store: store}, ctx
}

func discogsResponse(status int, body string) (*http.Response, error) {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
}

func discogsPage(page, pages, items int, releases string) string {
	return fmt.Sprintf(`{"pagination":{"page":%d,"pages":%d,"items":%d},"releases":[%s]}`, page, pages, items, releases)
}

const discogsRecord = `{"id":1,"basic_information":{"title":"Blue Train","artists":[{"name":"John Coltrane"}],"formats":[{"name":"Vinyl","descriptions":["LP","Reissue"]}]}}`

func discogsLink(t *testing.T, a *application, ctx context.Context) {
	t.Helper()
	if err := a.store.setPreference(ctx, "123", "discogs:username", "record.cat"); err != nil {
		t.Fatal(err)
	}
}

func TestDiscogsPublicLifecycle(t *testing.T) {
	calls := 0
	a, ctx := discogsFixture(t, func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Host != "api.discogs.com" || r.URL.Path != "/users/record.cat/collection/folders/0/releases" || r.URL.Query().Get("per_page") != "1" || r.URL.Query().Get("page") != "1" {
			t.Errorf("unexpected public request: %s", r.URL)
		}
		if r.Header.Get("Authorization") != "" || r.Header.Get("User-Agent") != discogsUserAgent {
			t.Error("public request must have identity and no credentials")
		}
		return discogsResponse(200, discogsPage(1, 0, 0, ""))
	})
	reply := a.discogsCommand(ctx, "123", "different-sonosphere-user", "discogs", "set record.cat")
	if calls != 1 || !strings.Contains(reply.content, "unverified") {
		t.Fatalf("link: %+v calls=%d", reply, calls)
	}
	for _, owner := range []string{"123", "456"} {
		reply = a.discogsCommand(ctx, owner, "", "discogs", "status")
		if (owner == "123") != strings.Contains(reply.content, "record.cat") {
			t.Fatalf("owner isolation: %+v", reply)
		}
	}
	if got := a.discogsCommand(ctx, "123", "", "discogs", "value on"); !strings.Contains(got.content, "on") {
		t.Fatal(got)
	}
	if got := a.discogsCommand(ctx, "123", "", "discogs", "unlink"); !strings.Contains(got.content, "removed") {
		t.Fatal(got)
	}
	for _, key := range []string{"discogs:username", "discogs:value"} {
		if a.store.preference(ctx, "123", key) != "" {
			t.Fatalf("unlink retained %s", key)
		}
	}
	if calls != 1 {
		t.Fatalf("settings made unnecessary requests: %d", calls)
	}
}

func TestDiscogsPaginationAndFilters(t *testing.T) {
	calls := 0
	a, ctx := discogsFixture(t, func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Query().Get("page") != fmt.Sprint(calls) || r.URL.Query().Get("per_page") != "100" {
			t.Errorf("pagination: %s", r.URL)
		}
		record := strings.ReplaceAll(discogsRecord, "Blue Train", "Other")
		if calls == 2 {
			record = discogsRecord
		}
		return discogsResponse(200, discogsPage(calls, 2, 2, record))
	})
	discogsLink(t, a, ctx)
	reply := a.discogsCommand(ctx, "123", "", "collection", "artist:COLTRANE | title:blue train | format:reissue")
	if calls != 2 || len(reply.embeds) != 1 {
		t.Fatalf("reply=%+v calls=%d", reply, calls)
	}
	if !strings.Contains(reply.embeds[0].Description, "Blue Train") || strings.Contains(reply.embeds[0].Description, "Other") || !strings.Contains(reply.embeds[0].Footer.Text, "1 matches") {
		t.Fatalf("filtered reply=%+v", reply.embeds[0])
	}
}

func TestDiscogsScanAndDisplayBounds(t *testing.T) {
	calls := 0
	a, ctx := discogsFixture(t, func(r *http.Request) (*http.Response, error) {
		calls++
		return discogsResponse(200, discogsPage(calls, 999, 99900, strings.TrimSuffix(strings.Repeat(discogsRecord+",", 100), ",")))
	})
	discogsLink(t, a, ctx)
	reply := a.discogsCommand(ctx, "123", "", "collection", "")
	if calls != discogsMaxPages || len(reply.embeds) != 1 {
		t.Fatalf("calls=%d reply=%+v", calls, reply)
	}
	embed := reply.embeds[0]
	if strings.Count(embed.Description, "Blue Train") != 10 || !strings.Contains(embed.Footer.Text, "partial scan") || !strings.Contains(embed.Footer.Text, "scanned 500") || !strings.Contains(embed.Footer.Text, "500 matches") {
		t.Fatalf("bounds: %+v", embed)
	}
	if len(embed.Description) > 4096 {
		t.Fatal("embed description exceeds Discord limit")
	}
}

func TestDiscogsPrivateTokenAndValueOptIn(t *testing.T) {
	const token = "synthetic-token-not-a-real-secret"
	calls, valueCalls := 0, 0
	a, ctx := discogsFixture(t, func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Header.Get("Authorization") != "Discogs token="+token || strings.Contains(r.URL.String(), token) {
			t.Error("token must be sent only in Authorization")
		}
		if strings.HasSuffix(r.URL.Path, "/value") {
			valueCalls++
			return discogsResponse(200, `{"minimum":"$10","median":"$20","maximum":"$30"}`)
		}
		return discogsResponse(200, discogsPage(1, 1, 1, discogsRecord))
	})
	discogsLink(t, a, ctx)
	private := discogsPrivateSlashContext(ctx, token)
	reply := a.discogsCommand(private, "123", "", "collection", "")
	if len(reply.embeds) != 1 || valueCalls != 0 {
		t.Fatalf("value must default off: %+v", reply)
	}
	a.discogsCommand(ctx, "123", "", "discogs", "value on")
	reply = a.discogsCommand(private, "123", "", "collection", "title:blue")
	if valueCalls != 1 || !strings.Contains(reply.embeds[0].Description, "Whole-collection estimated value (not filtered): $10 / $20 / $30") {
		t.Fatalf("opt-in value: %+v", reply)
	}
	var count int
	if err := a.store.db.QueryRow("SELECT COUNT(*) FROM preferences WHERE value LIKE ?", "%"+token+"%").Scan(&count); err != nil || count != 0 {
		t.Fatalf("token persisted: count=%d err=%v", count, err)
	}
	if strings.Contains(fmt.Sprint(reply), token) || calls != 3 {
		t.Fatalf("token echo or request count: %+v calls=%d", reply, calls)
	}
	// Even an internal token context without ephemeral confirmation is rejected.
	unsafe := context.WithValue(ctx, discogsTokenKey{}, token)
	if got := a.discogsCommand(unsafe, "123", "", "collection", ""); !strings.Contains(got.content, "private slash") || calls != 3 {
		t.Fatalf("unsafe token accepted: %+v", got)
	}
}

func TestDiscogsValueWithoutTokenAndEmptyCollection(t *testing.T) {
	calls := 0
	a, ctx := discogsFixture(t, func(r *http.Request) (*http.Response, error) {
		calls++
		if strings.HasSuffix(r.URL.Path, "/value") {
			t.Fatal("anonymous value request")
		}
		return discogsResponse(200, discogsPage(1, 0, 0, ""))
	})
	discogsLink(t, a, ctx)
	a.discogsCommand(ctx, "123", "", "discogs", "value on")
	reply := a.discogsCommand(ctx, "123", "", "collection", "")
	if calls != 1 || len(reply.embeds) != 1 || !strings.Contains(reply.embeds[0].Description, "No matching releases") || !strings.Contains(reply.embeds[0].Description, "authorized personal token") {
		t.Fatalf("empty/value: %+v", reply)
	}
}

func TestDiscogsErrorsDoNotEchoSecrets(t *testing.T) {
	for _, status := range []int{401, 403, 404, 429, 500, 302, 200, 0} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			const token = "fake-private-token"
			a, ctx := discogsFixture(t, func(r *http.Request) (*http.Response, error) {
				if status == 0 {
					return nil, errors.New("transport reflected " + token)
				}
				return discogsResponse(status, "invalid response "+token)
			})
			discogsLink(t, a, ctx)
			reply := a.discogsCommand(discogsPrivateSlashContext(ctx, token), "123", "", "collection", "")
			if reply.content == "" || len(reply.embeds) != 0 || strings.Contains(fmt.Sprint(reply), token) {
				t.Fatalf("unsafe/missing error: %+v", reply)
			}
		})
	}
}

func TestDiscogsRateLimitCooldown(t *testing.T) {
	for _, exhausted := range []bool{false, true} {
		t.Run(fmt.Sprint(exhausted), func(t *testing.T) {
			calls := 0
			a, ctx := discogsFixture(t, func(r *http.Request) (*http.Response, error) {
				calls++
				status := 429
				if exhausted {
					status = 200
				}
				resp, _ := discogsResponse(status, discogsPage(1, 2, 2, discogsRecord))
				resp.Header.Set("Retry-After", "120")
				if exhausted {
					resp.Header.Set("X-Discogs-Ratelimit-Remaining", "0")
				}
				return resp, nil
			})
			discogsLink(t, a, ctx)
			for i := 0; i < 2; i++ {
				if reply := a.discogsCommand(ctx, "123", "", "collection", ""); !strings.Contains(reply.content, "rate-limiting") {
					t.Fatal(reply)
				}
			}
			if calls != 1 || time.Until(discogsClient(ctx).after) < 119*time.Second {
				t.Fatalf("cooldown ignored: calls=%d", calls)
			}
		})
	}
	if delay := discogsRetryDelay(time.Now().Add(2 * time.Minute).UTC().Format(http.TimeFormat)); delay < 119*time.Second || delay > 121*time.Second {
		t.Fatalf("HTTP date Retry-After: %s", delay)
	}
}

func TestDiscogsInvalidArgumentsAndResponses(t *testing.T) {
	a, ctx := discogsFixture(t, func(*http.Request) (*http.Response, error) {
		t.Fatal("invalid arguments must not request Discogs")
		return nil, nil
	})
	for _, argument := range []string{"set ../etc", "set name token", "set https://example.com", "token fake-secret", "value yes"} {
		if got := a.discogsCommand(ctx, "123", "", "discogs", argument); got.content != discogsHelp {
			t.Fatalf("%q: %+v", argument, got)
		}
	}
	for _, argument := range []string{"token:fake-secret", "artist:", "artist:a |", "title:x | format:y | artist:z | title:t"} {
		if _, err := discogsFilters(argument); err == nil {
			t.Fatalf("accepted %q", argument)
		}
	}
	if got := a.discogsCommand(ctx, "123", "not-discogs", "collection", ""); !strings.Contains(got.content, "Link a public") {
		t.Fatal(got)
	}
	for _, body := range []string{`{}`, `{"pagination":{"page":1},"releases":null}`, discogsPage(2, 2, 1, discogsRecord), discogsPage(1, 1, 101, strings.TrimSuffix(strings.Repeat(discogsRecord+",", 101), ","))} {
		a, ctx := discogsFixture(t, func(*http.Request) (*http.Response, error) { return discogsResponse(200, body) })
		discogsLink(t, a, ctx)
		if got := a.discogsCommand(ctx, "123", "", "collection", ""); !strings.Contains(got.content, "invalid collection") {
			t.Fatalf("body=%s reply=%+v", body, got)
		}
	}
}

func TestDiscogsFailedLinkPreservesSettings(t *testing.T) {
	a, ctx := discogsFixture(t, func(*http.Request) (*http.Response, error) { return discogsResponse(403, `{}`) })
	discogsLink(t, a, ctx)
	reply := a.discogsCommand(ctx, "123", "", "discogs", "set private-user")
	if !strings.Contains(reply.content, "denied access") || a.store.preference(ctx, "123", "discogs:username") != "record.cat" {
		t.Fatalf("failed link replaced settings: %+v", reply)
	}
}

func TestDiscogsPrivateSetAndReflectedToken(t *testing.T) {
	const token = "fake-private-token"
	reflectToken := false
	a, ctx := discogsFixture(t, func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Authorization") != "Discogs token="+token {
			t.Error("private link validation lost token")
		}
		record := discogsRecord
		if reflectToken {
			record = strings.ReplaceAll(record, "Blue Train", token)
		}
		return discogsResponse(200, discogsPage(1, 1, 1, record))
	})
	ctx = discogsPrivateSlashContext(ctx, token)
	if reply := a.discogsCommand(ctx, "123", "", "discogs", "set record.cat"); !strings.Contains(reply.content, "link saved") {
		t.Fatal(reply)
	}
	reflectToken = true
	reply := a.discogsCommand(ctx, "123", "", "collection", "")
	if !strings.Contains(reply.content, "unsafe response") || strings.Contains(fmt.Sprint(reply), token) {
		t.Fatalf("reflected token leaked: %+v", reply)
	}
}

func TestDiscogsCancellationAndBodyLimit(t *testing.T) {
	for _, canceled := range []bool{true, false} {
		a, ctx := discogsFixture(t, func(r *http.Request) (*http.Response, error) {
			if canceled {
				return nil, r.Context().Err()
			}
			return discogsResponse(200, strings.Repeat(" ", (2<<20)+1))
		})
		discogsLink(t, a, ctx)
		if canceled {
			var cancel context.CancelFunc
			ctx, cancel = context.WithCancel(ctx)
			cancel()
		}
		reply := a.discogsCommand(ctx, "123", "", "collection", "")
		if len(reply.embeds) != 0 || reply.content == "" {
			t.Fatalf("canceled=%v reply=%+v", canceled, reply)
		}
	}
}
