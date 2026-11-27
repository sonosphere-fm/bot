package application

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

type selectedUserKey struct{}

func (a *application) resolveUser(ctx context.Context, input string) (string, error) {
	if !utf8.ValidString(input) || input != strings.TrimSpace(input) {
		return "", fmt.Errorf("invalid user selector")
	}
	for _, prefix := range []string{"sono:", "lfm:", "sp:"} {
		if strings.HasPrefix(input, prefix) {
			username := strings.TrimPrefix(input, prefix)
			if !validSelectedUsername(username) {
				return "", fmt.Errorf("invalid Sonosphere username")
			}
			return username, nil
		}
	}
	id := input
	if strings.HasPrefix(input, "<@") && strings.HasSuffix(input, ">") {
		id = strings.TrimPrefix(strings.TrimSuffix(input[2:], ">"), "!")
		if !validDiscordSelectorID(id) {
			return "", fmt.Errorf("invalid Discord user mention")
		}
	} else if strings.ContainsAny(input, "<>@!") {
		return "", fmt.Errorf("invalid user selector")
	}
	if id != "" && strings.Trim(id, "0123456789") == "" {
		if !validDiscordSelectorID(id) {
			return "", fmt.Errorf("invalid Discord user ID")
		}
		return a.store.username(ctx, id)
	}
	if !validSelectedUsername(input) {
		return "", fmt.Errorf("invalid user selector")
	}
	return input, nil
}

func validDiscordSelectorID(id string) bool {
	if id == "" || id[0] == '0' || strings.Trim(id, "0123456789") != "" {
		return false
	}
	value, err := strconv.ParseUint(id, 10, 64)
	return err == nil && value != 0
}

func validSelectedUsername(username string) bool {
	return utf8.ValidString(username) && validUsername(username) && !strings.ContainsAny(username, "<>@!:/\\?#")
}
