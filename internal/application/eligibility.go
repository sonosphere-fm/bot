package application

import (
	"context"
	"strconv"
	"strings"
	"time"
)

func intersects(left, right string) bool {
	set := map[string]bool{}
	for _, role := range strings.Fields(left) {
		set[role] = true
	}
	for _, role := range strings.Fields(right) {
		if set[role] {
			return true
		}
	}
	return false
}

func recentEnough(timestamp, days string) bool {
	threshold, err := strconv.Atoi(days)
	if err != nil || threshold <= 0 {
		return true
	}
	last, err := strconv.ParseInt(timestamp, 10, 64)
	return err == nil && last >= time.Now().AddDate(0, 0, -threshold).Unix()
}

func (a *application) eligibleUsers(ctx context.Context, guild string, crowns bool) ([]string, error) {
	rows, err := a.store.db.QueryContext(ctx, `SELECT a.discord_id,a.username,g.active_at FROM accounts a JOIN guild_members g ON g.discord_id=a.discord_id WHERE g.guild_id=?`, guild)
	if err != nil {
		return nil, err
	}
	type member struct {
		id, name string
		active   int64
	}
	var members []member
	for rows.Next() {
		var m member
		if err = rows.Scan(&m.id, &m.name, &m.active); err != nil {
			break
		}
		members = append(members, m)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return nil, err
	}
	owner := "guild:" + guild
	allowed := a.store.preference(ctx, owner, "allowedroles")
	blocked := a.store.preference(ctx, owner, "blockedroles")
	crownRoles := a.store.preference(ctx, owner, "crownroles")
	activity := a.store.preference(ctx, owner, "serveractivitythreshold")
	botActivity := a.store.preference(ctx, owner, "fmbotactivitythreshold")
	crownActivity := a.store.preference(ctx, owner, "crownactivitythreshold")
	seen := map[string]bool{}
	var names []string
	for _, m := range members {
		if a.store.preference(ctx, owner, "blocked:"+m.id) == "true" {
			continue
		}
		roles := a.store.preference(ctx, "member:"+guild+":"+m.id, "roles")
		if (allowed != "" && !intersects(roles, allowed)) || intersects(roles, blocked) {
			continue
		}
		if !recentEnough(strconv.FormatInt(m.active, 10), activity) || !recentEnough(a.store.preference(ctx, m.id, "bot-active"), botActivity) {
			continue
		}
		if crowns && (a.store.preference(ctx, owner, "crownblocked:"+m.id) == "true" || (crownRoles != "" && !intersects(roles, crownRoles)) || !recentEnough(strconv.FormatInt(m.active, 10), crownActivity)) {
			continue
		}
		if !seen[m.name] {
			names = append(names, m.name)
			seen[m.name] = true
		}
	}
	return names, nil
}
