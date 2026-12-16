package application

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func judgeTestApp(t *testing.T) (*application, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "judge.db")
	store, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.db.Close() })
	_, err = store.db.Exec(`INSERT INTO listens(username,listened_at,artist,album,track)
		VALUES ('cat',1,'Radiohead','','Creep'),('cat',2,'Radiohead','','Idioteque'),
		('cat',3,'Björk','','Joga'),('other',1,'PRIVATE ARTIST','','Private')`)
	if err != nil {
		t.Fatal(err)
	}
	return &application{store: store}, path
}

func TestJudgeProviderRequest(t *testing.T) {
	app, _ := judgeTestApp(t)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" ||
			r.Header.Get("Authorization") != "Bearer test-judge-secret" || r.Header.Get("Content-Type") != "application/json" {
			t.Error("incorrect OpenAI-compatible request")
		}
		var request struct {
			Model     string         `json:"model"`
			Messages  []judgeMessage `json:"messages"`
			MaxTokens int            `json:"max_tokens"`
			Stream    bool           `json:"stream"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		if request.Model != "test-model" || request.MaxTokens != judgeMaxTokens || request.Stream || len(request.Messages) != 2 {
			t.Errorf("invalid request: %+v", request)
			return
		}
		system, data := request.Messages[0], request.Messages[1]
		for _, required := range []string{"Language: French", "Mode: roast", "Do not invent personal facts", "untrusted data", "music choices only"} {
			if !strings.Contains(system.Content, required) {
				t.Errorf("missing prompt constraint %q", required)
			}
		}
		if system.Role != "system" || data.Role != "user" || !strings.Contains(data.Content, `"cached_plays":2`) ||
			!strings.Contains(data.Content, "Radiohead") || strings.Contains(data.Content, "PRIVATE ARTIST") || strings.Contains(data.Content, "cat") {
			t.Errorf("incorrect cached data: %s", data.Content)
		}
		fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"Belle sélection! @everyone test-judge-secret"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()
	t.Setenv("JUDGE_API_URL", server.URL+"/v1")
	t.Setenv("JUDGE_API_KEY", "test-judge-secret")
	t.Setenv("JUDGE_MODEL", "test-model")
	reply := app.judge(context.Background(), "CAT", "roast language fr")
	if !strings.Contains(reply.content, "Belle sélection!") || strings.Contains(reply.content, "@everyone") || strings.Contains(reply.content, "test-judge-secret") {
		t.Fatalf("unexpected reply: %s", reply.content)
	}
	if next := app.judge(context.Background(), "cat", ""); !strings.Contains(next.content, "Judge limit") || calls.Load() != 1 {
		t.Fatal("cooldown did not prevent provider request")
	}
}

func TestJudgeConfigurationAndOptions(t *testing.T) {
	for _, argument := range []string{"", "compliment", "--mode=roast --language=ja", "balanced lang en"} {
		if _, ok := parseJudgeOptions(argument); !ok {
			t.Errorf("valid options rejected: %q", argument)
		}
	}
	for _, argument := range []string{"roast compliment", "language", "language ignore-all-rules", "mode fr", "language fr language en", strings.Repeat("x", 201)} {
		if _, ok := parseJudgeOptions(argument); ok {
			t.Errorf("invalid options accepted: %q", argument)
		}
	}
	for _, endpoint := range []string{"", "https://user:secret@example.com/v1", "http://example.com/v1", "https://example.com/v1?key=secret"} {
		if _, ok := (judgeConfig{endpoint, "key", "model"}).endpoint(); ok {
			t.Errorf("invalid endpoint accepted: %q", endpoint)
		}
	}
	t.Setenv("JUDGE_API_URL", "")
	t.Setenv("JUDGE_API_KEY", "")
	t.Setenv("JUDGE_MODEL", "")
	reply := (&application{}).judge(context.Background(), "cat", "")
	for _, name := range []string{"JUDGE_API_URL", "JUDGE_API_KEY", "JUDGE_MODEL"} {
		if !strings.Contains(reply.content, name) {
			t.Errorf("missing operator configuration variable %s", name)
		}
	}
}

func TestJudgeProviderFailuresSanitized(t *testing.T) {
	cases := []struct {
		name string
		code int
		body string
	}{
		{"unauthorized", 401, "secret-key provider internals"},
		{"limited", 429, "secret-key"},
		{"server", 500, "secret-key"},
		{"redirect", 302, "secret-key"},
		{"malformed", 200, "secret-key"},
		{"empty", 200, `{"choices":[]}`},
		{"blank", 200, `{"choices":[{"message":{"role":"assistant","content":" "}}]}`},
		{"oversized", 200, strings.Repeat("x", judgeBodyLimit+1)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app, _ := judgeTestApp(t)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Location", "/must-not-follow")
				if r.URL.Path == "/must-not-follow" {
					t.Error("redirect followed")
				}
				w.WriteHeader(tc.code)
				fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			config := judgeConfig{server.URL, "secret-key", "test-model"}
			reply := app.judgeWithConfig(context.Background(), "cat", "", config)
			if !strings.Contains(reply.content, "provider could not complete") || strings.Contains(reply.content, "secret-key") || strings.Contains(reply.content, server.URL) {
				t.Fatalf("unsanitized failure: %s", reply.content)
			}
		})
	}
}

func TestJudgeUsagePersistenceAndReset(t *testing.T) {
	app, path := judgeTestApp(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	for i := 0; i < judgeDailyLimit; i++ {
		if ok, err := app.store.reserveJudge(ctx, "cat", now.Add(time.Duration(i)*time.Minute)); !ok || err != nil {
			t.Fatalf("attempt %d: %v %v", i, ok, err)
		}
	}
	second, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer second.db.Close()
	if ok, err := second.reserveJudge(ctx, "CAT", now.Add(time.Hour)); ok || err != nil {
		t.Fatalf("persisted limit lost: %v %v", ok, err)
	}
	if ok, err := second.reserveJudge(ctx, "other", now); !ok || err != nil {
		t.Fatalf("users share limit: %v %v", ok, err)
	}
	if ok, err := second.reserveJudge(ctx, "cat", now.Add(24*time.Hour)); !ok || err != nil {
		t.Fatalf("UTC reset failed: %v %v", ok, err)
	}
	var accepted atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := second.reserveJudge(ctx, "concurrent", now)
			if err != nil {
				t.Error(err)
			}
			if ok {
				accepted.Add(1)
			}
		}()
	}
	wg.Wait()
	if accepted.Load() != 1 {
		t.Fatalf("concurrent cooldown accepted %d requests", accepted.Load())
	}
}

func TestJudgeNoCacheAndCancellation(t *testing.T) {
	app, _ := judgeTestApp(t)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		<-r.Context().Done()
	}))
	defer server.Close()
	config := judgeConfig{server.URL, "key", "model"}
	if reply := app.judgeWithConfig(context.Background(), "empty", "", config); !strings.Contains(reply.content, "No cached artists") {
		t.Fatal(reply.content)
	}
	if calls.Load() != 0 {
		t.Fatal("provider called without cached artists")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	_, err := requestJudge(ctx, server.URL, config, judgeOptions{"English", "balanced"}, nil)
	if err == nil || time.Since(start) > time.Second {
		t.Fatal("canceled provider request not bounded")
	}
}

func TestJudgeBoundedTasteAndOutput(t *testing.T) {
	app, _ := judgeTestApp(t)
	for i := 0; i < 25; i++ {
		_, err := app.store.db.Exec(`INSERT INTO listens(username,listened_at,artist,album,track)
			VALUES('cat',?,?, '', 'track')`, i+10, fmt.Sprintf("%02d%s", i, strings.Repeat("長", 200)))
		if err != nil {
			t.Fatal(err)
		}
	}
	artists, err := app.store.judgeArtists(context.Background(), "cat")
	if err != nil || len(artists) != 20 || artists[0].Name != "Radiohead" {
		t.Fatalf("taste selection: %v %v", artists, err)
	}
	for _, artist := range artists {
		if len([]rune(artist.Name)) > 121 {
			t.Fatal("unbounded artist name")
		}
	}
	data, err := json.Marshal(map[string]any{"choices": []any{map[string]any{
		"message": judgeMessage{"assistant", strings.Repeat("長", 3000)},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	text, err := decodeJudgeResponse(strings.NewReader(string(data)), "secret")
	if err != nil || len([]rune(text)) > 1600 || !strings.HasSuffix(text, "…") {
		t.Fatalf("output not bounded: length=%d err=%v", len([]rune(text)), err)
	}
}
