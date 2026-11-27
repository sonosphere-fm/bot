package application

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestSignedSessionLifecycle(t *testing.T) {
	app := testApp(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Error("signed requests must use POST")
		}
		if err := r.ParseForm(); err != nil {
			t.Fatal(err)
		}
		if r.Form.Get("api_sig") != apiSignature(r.Form, "secret") {
			t.Error("incorrect signature")
		}
		switch r.Form.Get("method") {
		case "auth.getToken":
			fmt.Fprint(w, `{"token":"temporary-token"}`)
		case "auth.getSession":
			fmt.Fprint(w, `{"session":{"name":"cat","key":"private-session"}}`)
		case "track.love":
			if r.Form.Get("sk") != "private-session" {
				t.Error("wrong session")
			}
			fmt.Fprint(w, `{}`)
		case "track.scrobble":
			fmt.Fprint(w, `{"scrobbles":{"@attr":{"accepted":"1","ignored":"0"}}}`)
		default:
			t.Error("unexpected signed method")
		}
	})
	app.music.secret = "secret"
	ctx := context.WithValue(context.Background(), privateResponseKey{}, true)
	first := app.execute(ctx, "1", "connect", "")
	if len(first.components) != 1 || strings.Contains(first.content, "temporary-token") {
		t.Fatal("authorization link missing or token exposed in text")
	}
	second := app.execute(ctx, "1", "connect", "")
	if !strings.Contains(second.content, "Authorized") {
		t.Fatalf("authorization failed: %+v", second)
	}
	for _, command := range []string{"love", "scrobble"} {
		reply := app.execute(ctx, "1", command, "Artist | Track | Album")
		if !strings.Contains(reply.content, "confirmed") {
			t.Fatalf("write failed: %+v", reply)
		}
	}
	app.execute(ctx, "1", "disconnect", "")
	if app.store.preference(ctx, "1", "session") != "" {
		t.Fatal("session retained after disconnect")
	}
	if reply := app.execute(context.Background(), "1", "connect", ""); !strings.Contains(reply.content, "slash") {
		t.Fatal("public authorization response allowed")
	}
}

func TestSignatureIgnoresPresentationParameters(t *testing.T) {
	params := url.Values{"method": {"auth.getToken"}, "api_key": {"key"}}
	want := apiSignature(params, "secret")
	params.Set("format", "json")
	params.Set("callback", "callback")
	params.Set("api_sig", "ignored")
	if got := apiSignature(params, "secret"); got != want {
		t.Fatalf("signature changed: %s != %s", got, want)
	}
}

func TestTextLoveDefaultsToRecentTrack(t *testing.T) {
	writes := 0
	app := testApp(t, func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		switch r.Form.Get("method") {
		case "user.getRecentTracks":
			fmt.Fprint(w, `{"recenttracks":{"track":[{"name":"Billie Jean","artist":{"#text":"Michael Jackson"}}]}}`)
		case "track.love", "track.unlove":
			if r.Method != http.MethodPost || r.Form.Get("artist") != "Michael Jackson" || r.Form.Get("track") != "Billie Jean" || r.Form.Get("sk") != "session" {
				t.Errorf("unexpected write: %v", r.Form)
			}
			writes++
			fmt.Fprint(w, `{}`)
		default:
			t.Errorf("unexpected method: %s", r.Form.Get("method"))
		}
	})
	app.music.secret = "secret"
	ctx := context.Background()
	if err := app.store.link(ctx, "1", "cat"); err != nil {
		t.Fatal(err)
	}
	if err := app.store.setPreference(ctx, "1", "session", "session"); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"love", "unlove"} {
		if reply := app.execute(ctx, "1", command, ""); !strings.Contains(reply.content, "confirmed") {
			t.Fatalf("text %s failed: %+v", command, reply)
		}
	}
	if writes != 2 {
		t.Fatalf("writes = %d", writes)
	}
}
