package application

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"testing"
)

func TestLogoutClearsAccountAndPendingAuthorization(t *testing.T) {
	app := testApp(t, func(http.ResponseWriter, *http.Request) { t.Fatal("logout must not need network") })
	ctx := context.Background()
	if err := app.store.link(ctx, "123", "cat"); err != nil {
		t.Fatal(err)
	}
	for key, value := range map[string]string{"session": "test-session", "auth-token": "pending-token"} {
		if err := app.store.setPreference(ctx, "123", key, value); err != nil {
			t.Fatal(err)
		}
	}
	ctx = context.WithValue(ctx, privateResponseKey{}, true)
	reply := app.execute(ctx, "123", "logout", "")
	if !strings.Contains(reply.content, "Logged out") {
		t.Fatalf("logout failed %+v", reply)
	}
	if _, err := app.store.username(ctx, "123"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("account remains")
	}
	for _, key := range []string{"session", "auth-token"} {
		if app.store.preference(ctx, "123", key) != "" {
			t.Fatal("authorization remains")
		}
	}
	if !strings.Contains(app.execute(ctx, "123", "logout", "").content, "Logged out") {
		t.Fatal("logout not idempotent")
	}
}
