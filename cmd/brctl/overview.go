package main

import (
	"net/url"
	"slices"
	"strconv"
)

// Team overview: activity, the team's pulse (every database's latest CPU,
// memory, connections and storage) and prices.

func (a *app) activityCmd(args []string) error {
	fs := newFlags("activity")
	limit := fs.Int("limit", 50, "entries to show")
	category := fs.String("category", "", "all, databases, access, storage, team or billing")
	databaseName := fs.String("database", "", "only this database (name or id)")
	before := fs.Int64("before", 0, "only entries before this event id")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *category != "" && !slices.Contains([]string{"all", "databases", "access", "storage", "team", "billing"}, *category) {
		return usageErr("--category is all, databases, access, storage, team or billing, not %q", *category)
	}
	slug, err := a.teamSlug()
	if err != nil {
		return err
	}
	q := url.Values{"limit": {strconv.Itoa(*limit)}}
	if *category != "" {
		q.Set("category", *category)
	}
	if *before > 0 {
		q.Set("before", strconv.FormatInt(*before, 10))
	}
	if *databaseName != "" {
		dbID := *databaseName
		if d, err := a.find(*databaseName); err == nil {
			dbID = d.ID
		}
		q.Set("database", dbID)
	}
	return a.getPrint("/api/v1/teams/" + url.PathEscape(slug) + "/activity?" + q.Encode())
}

func (a *app) pulseCmd(args []string) error {
	fs := newFlags("pulse")
	rng := fs.String("range", "24h", "range: 1h or 24h")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *rng != "1h" && *rng != "24h" {
		return usageErr("--range is 1h or 24h, not %q", *rng)
	}
	slug, err := a.teamSlug()
	if err != nil {
		return err
	}
	return a.getPrint("/api/v1/teams/" + url.PathEscape(slug) + "/pulse?range=" + url.QueryEscape(*rng))
}

func (a *app) pricesCmd(args []string) error {
	slug, err := a.teamSlug()
	if err != nil {
		return err
	}
	return a.getPrint("/api/v1/teams/" + url.PathEscape(slug) + "/prices")
}
