package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Query insights, waits, regressions and plans, plus maintenance windows.
// Responses are decoded generically and rendered as a table (or key: value
// lines) — the shapes nest (series, plans, checks), and --json always
// carries the full answer for scripts.

var insightRanges = []string{"1h", "24h", "7d", "30d", "90d"}

func formatScalar(v any) string {
	switch t := v.(type) {
	case nil:
		return "-"
	case string:
		if len(t) > 72 {
			return t[:72] + "…"
		}
		return t
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(t)
	case []any:
		return fmt.Sprintf("[%d items]", len(t))
	case map[string]any:
		return "[object]"
	default:
		return fmt.Sprintf("%v", v)
	}
}

// printAny prints a decoded JSON value human-readably: a table for a list
// of objects, key: value lines for an object (with its main list of objects
// tabulated after the scalar fields), a line for anything else.
func (a *app) printAny(v any) error {
	if a.json {
		return a.printJSON(v)
	}
	switch t := v.(type) {
	case nil:
		fmt.Fprintln(a.out, "none")
		return nil
	case []any:
		return a.printAnyList(t)
	case map[string]any:
		return a.printAnyMap(t)
	default:
		fmt.Fprintln(a.out, formatScalar(v))
		return nil
	}
}

func (a *app) printAnyList(list []any) error {
	if len(list) == 0 {
		fmt.Fprintln(a.out, "none")
		return nil
	}
	// Table of objects: columns are the scalar keys, first-seen order.
	var cols []string
	seen := map[string]bool{}
	allMaps := true
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			allMaps = false
			break
		}
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			switch m[k].(type) {
			case map[string]any, []any:
				continue // not a table column
			}
			if !seen[k] && len(cols) < 8 {
				seen[k] = true
				cols = append(cols, k)
			}
		}
	}
	if allMaps && len(cols) > 0 {
		headers := make([]string, len(cols))
		for i, c := range cols {
			headers[i] = strings.ToUpper(c)
		}
		w := a.table(headers...)
		for _, item := range list {
			m := item.(map[string]any)
			cells := make([]string, len(cols))
			for i, c := range cols {
				cells[i] = formatScalar(m[c])
			}
			fmt.Fprintln(w, strings.Join(cells, "\t"))
		}
		return w.Flush()
	}
	for _, item := range list {
		fmt.Fprintln(a.out, formatScalar(item))
	}
	return nil
}

func (a *app) printAnyMap(m map[string]any) error {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	// The main list-of-objects value gets a table after the scalar fields.
	var listKey string
	var list []any
	for _, k := range keys {
		if arr, ok := m[k].([]any); ok && len(arr) > 0 {
			if _, isMap := arr[0].(map[string]any); isMap && len(arr) > len(list) {
				listKey, list = k, arr
			}
		}
	}
	for _, k := range keys {
		if k == listKey {
			continue
		}
		switch v := m[k].(type) {
		case map[string]any:
			b, _ := json.Marshal(v)
			s := string(b)
			if len(s) > 200 {
				s = s[:200] + "…"
			}
			fmt.Fprintf(a.out, "%s: %s\n", k, s)
		case []any:
			fmt.Fprintf(a.out, "%s: [%d items]\n", k, len(v))
		default:
			fmt.Fprintf(a.out, "%s: %s\n", k, formatScalar(v))
		}
	}
	if listKey != "" {
		fmt.Fprintf(a.out, "\n%s:\n", listKey)
		return a.printAnyList(list)
	}
	return nil
}

func (a *app) getPrint(path string) error {
	var out any
	if err := a.c.do("GET", path, nil, &out); err != nil {
		return err
	}
	return a.printAny(out)
}

func checkRange(r string) error {
	if r != "" && !slices.Contains(insightRanges, r) {
		return usageErr("--range is one of %s, not %q", strings.Join(insightRanges, ", "), r)
	}
	return nil
}

func (a *app) dbInsights(d database, id string, rest []string) error {
	sub := ""
	if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		switch rest[0] {
		case "history", "regressions", "waits", "plans":
			sub, rest = rest[0], rest[1:]
		}
	}
	fs := newFlags("db insights")
	rng := fs.String("range", "", "time range: "+strings.Join(insightRanges, ", "))
	order := fs.String("order", "", "order by: total, mean or calls (history)")
	limit := fs.Int("limit", 0, "at most this many (history)")
	marker := fs.Int64("marker", 0, "only regressions since this deploy marker id")
	since := fs.String("since", "", "only regressions since this time (RFC3339)")
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if err := checkRange(*rng); err != nil {
		return err
	}
	q := url.Values{}
	set := func(k, v string) {
		if v != "" {
			q.Set(k, v)
		}
	}
	set("range", *rng)
	switch sub {
	case "history":
		set("order", *order)
		if *limit > 0 {
			q.Set("limit", strconv.Itoa(*limit))
		}
		return a.getPrint(id + "/insights/history?" + q.Encode())
	case "regressions":
		if *marker > 0 {
			q.Set("marker", strconv.FormatInt(*marker, 10))
		}
		set("since", *since)
		return a.getPrint(id + "/insights/regressions?" + q.Encode())
	case "waits":
		return a.getPrint(id + "/insights/waits?" + q.Encode())
	case "plans":
		return a.getPrint(id + "/insights/plans?" + q.Encode())
	default:
		return a.getPrint(id + "/insights")
	}
}

func (a *app) dbInsightQuery(d database, id string, rest []string, plans bool) error {
	if len(rest) == 0 || strings.HasPrefix(rest[0], "-") {
		return usageErr("usage: brctl db insights-query NAME QUERY-ID [--range 24h] [--user USER]")
	}
	qid, rest := rest[0], rest[1:]
	vals, _, _, err := splitFlags(rest,
		map[string]bool{"range": true, "user": true}, nil)
	if err != nil {
		return err
	}
	rng, user := vals["range"], vals["user"]
	if err := checkRange(rng); err != nil {
		return err
	}
	q := url.Values{}
	if rng != "" {
		q.Set("range", rng)
	}
	if user != "" {
		q.Set("user", user)
	}
	path := id + "/insights/queries/" + url.PathEscape(qid)
	if plans {
		path += "/plans"
	}
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	return a.getPrint(path)
}

// ---- maintenance ----

func (a *app) dbMaintenance(d database, id string, rest []string) error {
	return a.getPrint(id + "/maintenance")
}

// maintenanceWindow is the API's answer. Day and hour are in the
// region's time zone (timeZone), never UTC.
type maintenanceWindow struct {
	Day             string `json:"day"`
	Hour            int    `json:"hour"`
	TimeZone        string `json:"timeZone"`
	DurationMinutes int    `json:"durationMinutes,omitempty"`
	Custom          bool   `json:"custom"`
	NextStart       string `json:"nextStart,omitempty"`
}

// describe reads like "monday at 02:00 (Africa/Lagos time); next one
// opens 2026-12-14 01:00 UTC".
func (w maintenanceWindow) describe() string {
	tz := w.TimeZone
	if tz == "" {
		tz = "the region's"
	}
	s := fmt.Sprintf("%s at %02d:00 (%s time)", w.Day, w.Hour, tz)
	if w.NextStart != "" {
		if t, err := time.Parse(time.RFC3339, w.NextStart); err == nil {
			s += "; next one opens " + t.UTC().Format("2006-01-02 15:04") + " UTC"
		}
	}
	return s
}

var weekdays = []string{"sunday", "monday", "tuesday", "wednesday", "thursday", "friday", "saturday"}

func (a *app) dbMaintenanceWindow(d database, id string, rest []string) error {
	action := "show"
	if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		action, rest = rest[0], rest[1:]
	}
	switch action {
	case "show", "get":
		return a.getPrint(id + "/maintenance-window")
	case "set", "off":
		fs := newFlags("db maintenance-window set")
		day := fs.String("day", "", "weekday: "+strings.Join(weekdays, ", "))
		hour := fs.Int("hour", 0, "hour of day in the database's region time zone (Africa/Lagos for Nigeria), 0-23")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		body := map[string]any{"day": nil, "hour": nil}
		if action == "set" {
			if *day == "" {
				return usageErr("--day is needed: one of %s (or use %q to clear the window)", strings.Join(weekdays, ", "), "off")
			}
			if !slices.Contains(weekdays, strings.ToLower(*day)) {
				return usageErr("--day is one of %s, not %q", strings.Join(weekdays, ", "), *day)
			}
			if *hour < 0 || *hour > 23 {
				return usageErr("--hour is 0-23, not %d", *hour)
			}
			body["day"] = strings.ToLower(*day)
			body["hour"] = *hour
		}
		if err := a.confirm(rest, "Change "+d.Name+"'s maintenance window?", ""); err != nil {
			return err
		}
		var out maintenanceWindow
		if err := a.c.do("PUT", id+"/maintenance-window", body, &out); err != nil {
			return err
		}
		if a.json {
			return a.printJSON(out)
		}
		if action == "off" {
			return a.done(out, "Maintenance window back to the region's default for %s: %s", d.Name, out.describe())
		}
		return a.done(out, "Maintenance window set for %s: %s", d.Name, out.describe())
	}
	return usageErr("usage: brctl db maintenance-window NAME [show|set --day DAY [--hour H]|off]")
}

// ---- column stats ----

func (a *app) dbSchemaStats(d database, id string, rest []string) error {
	fs := newFlags("db schema-stats")
	table := fs.String("table", "", "the table to describe (required)")
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if *table == "" && len(fs.Args()) > 0 {
		*table = fs.Arg(0)
	}
	if *table == "" {
		return usageErr("usage: brctl db schema-stats NAME --table TABLE")
	}
	return a.getPrint(id + "/schema/stats?table=" + url.QueryEscape(*table))
}
