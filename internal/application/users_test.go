package application

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"testing"
)

func TestResolveUserSelectors(t *testing.T) {
	app := testApp(t, func(http.ResponseWriter, *http.Request) { t.Error("unexpected API call") })
	ctx := context.Background()
	if err := app.store.link(ctx, "123", "LinkedUser"); err != nil {
		t.Fatal(err)
	}
	for input, want := range map[string]string{
		"123": "LinkedUser", "<@123>": "LinkedUser", "<@!123>": "LinkedUser",
		"sono:123": "123", "lfm:someone": "someone", "some-user_名": "some-user_名",
	} {
		t.Run(input, func(t *testing.T) {
			got, err := app.resolveUser(ctx, input)
			if err != nil || got != want {
				t.Fatalf("resolveUser(%q) = %q, %v; want %q", input, got, err, want)
			}
		})
	}
	for _, input := range []string{
		"", " ", " user", "user ", "two names", "user\x00", "\xff", "sono:", "lfm:",
		"<@123", "@123", "123>", "<<@123>>", "<@!!123>", "<@&123>", "<@abc>",
		"0", "0123", "18446744073709551616", "<@0>", "sono:<@123>", "unknown:user",
		"https://example.com/user", "sono:user/name", strings.Repeat("x", 257),
	} {
		if got, err := app.resolveUser(ctx, input); err == nil {
			t.Errorf("accepted invalid selector %q as %q", input, got)
		}
	}
	if _, err := app.resolveUser(ctx, "456"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("unlinked ID error = %v", err)
	}
}
