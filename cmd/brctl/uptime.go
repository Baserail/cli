package main

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// Uptime monitors: HTTP and TCP checks on the team's targets, with a
// public share link per monitor.

type uptimeMonitor struct {
	ID                  string  `json:"id"`
	Name                string  `json:"name"`
	Kind                string  `json:"kind"`
	Target              string  `json:"target"`
	Enabled             bool    `json:"enabled"`
	Status              string  `json:"status"`
	IntervalSeconds     int     `json:"intervalSeconds"`
	TimeoutSeconds      int     `json:"timeoutSeconds"`
	ExpectedStatus      int     `json:"expectedStatus"`
	Accept              string  `json:"accept"`
	Keyword             string  `json:"keyword"`
	LastCheckedAt       *string `json:"lastCheckedAt"`
	LastError           string  `json:"lastError"`
	ConsecutiveFailures int     `json:"consecutiveFailures"`
	UptimeDayPercent    float64 `json:"uptimeDayPercent"`
	UptimeMonthPercent  float64 `json:"uptimeMonthPercent"`
}

func (a *app) uptimeList(slug string) ([]uptimeMonitor, error) {
	var out struct {
		Monitors []uptimeMonitor `json:"monitors"`
	}
	err := a.c.do("GET", "/api/v1/teams/"+url.PathEscape(slug)+"/uptime", nil, &out)
	return out.Monitors, err
}

func (a *app) findUptime(slug, nameOrID string) (uptimeMonitor, error) {
	ms, err := a.uptimeList(slug)
	if err != nil {
		return uptimeMonitor{}, err
	}
	for _, m := range ms {
		if m.Name == nameOrID || m.ID == nameOrID {
			return m, nil
		}
	}
	return uptimeMonitor{}, notFoundErr("brctl uptime list shows the team's monitors", "no uptime monitor called %q", nameOrID)
}

func (a *app) uptimeCmd(args []string) error {
	sub := "list"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	slug, err := a.teamSlug()
	if err != nil {
		return err
	}
	base := "/api/v1/teams/" + url.PathEscape(slug) + "/uptime"
	switch sub {
	case "list", "ls":
		ms, err := a.uptimeList(slug)
		if err != nil {
			return err
		}
		if a.json {
			return a.printJSON(ms)
		}
		w := a.table("NAME", "KIND", "TARGET", "COUNTS AS UP", "STATUS", "ENABLED", "UPTIME 30D")
		for _, m := range ms {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%t\t%.1f%%\n", m.Name, m.Kind, m.Target, countsAsUp(m), m.Status, m.Enabled, m.UptimeMonthPercent)
		}
		return w.Flush()
	case "create", "show", "get", "update", "delete", "rm", "share":
		// handled below, after flag parsing shared by create/update
	default:
		return usageErr("unknown uptime command %q: list, create, show, update, delete or share", sub)
	}

	vals, bools, pos, err := splitFlags(args,
		map[string]bool{"target": true, "kind": true, "interval": true, "timeout": true, "expected-status": true, "keyword": true, "accept": true},
		map[string]bool{"enabled": true})
	if err != nil {
		return err
	}
	visited := map[string]bool{}
	for k := range vals {
		visited[k] = true
	}
	for k := range bools {
		visited[k] = true
	}
	parseInt := func(name string) (int, error) {
		if vals[name] == "" {
			return 0, nil
		}
		n, err := strconv.Atoi(vals[name])
		if err != nil {
			return 0, usageErr("--%s needs a number, not %q", name, vals[name])
		}
		return n, nil
	}
	target, kind := vals["target"], vals["kind"]
	if kind == "" {
		kind = "http"
	}
	interval, err := parseInt("interval")
	if err != nil {
		return err
	}
	timeout, err := parseInt("timeout")
	if err != nil {
		return err
	}
	expected, err := parseInt("expected-status")
	if err != nil {
		return err
	}
	keyword := vals["keyword"]
	accept := vals["accept"]
	switch accept {
	case "", "success", "responding", "exact":
	case "2xx", "2xx-3xx":
		accept = "success"
	case "below-500", "any":
		accept = "responding"
	default:
		return usageErr("--accept is success (any 2xx or 3xx), responding (any answer below 500) or exact (only --expected-status), not %q", accept)
	}
	if accept == "exact" && expected == 0 && sub == "create" {
		return usageErr("--accept exact needs --expected-status CODE, like 200")
	}
	if expected > 0 && accept != "" && accept != "exact" {
		return usageErr("--expected-status goes with --accept exact (or no --accept)")
	}
	enabled := true
	if b, ok := bools["enabled"]; ok {
		enabled = b
	}

	name := ""
	if len(pos) > 0 {
		name = pos[0]
	}
	applyFlags := func(body map[string]any, base uptimeMonitor, isUpdate bool) {
		body["enabled"] = enabled
		if isUpdate && !visited["enabled"] {
			body["enabled"] = base.Enabled
		}
		body["kind"] = kind
		if isUpdate && !visited["kind"] {
			body["kind"] = base.Kind
		}
		body["name"] = base.Name
		body["target"] = base.Target
		if target != "" {
			body["target"] = target
		}
		if interval > 0 {
			body["intervalSeconds"] = interval
		}
		if timeout > 0 {
			body["timeoutSeconds"] = timeout
		}
		if expected > 0 {
			body["expectedStatus"] = expected
		}
		if keyword != "" {
			body["keyword"] = keyword
		}
		if base.IntervalSeconds > 0 {
			if _, ok := body["intervalSeconds"]; !ok {
				body["intervalSeconds"] = base.IntervalSeconds
			}
		}
		if base.TimeoutSeconds > 0 {
			if _, ok := body["timeoutSeconds"]; !ok {
				body["timeoutSeconds"] = base.TimeoutSeconds
			}
		}
		if base.ExpectedStatus > 0 {
			if _, ok := body["expectedStatus"]; !ok {
				body["expectedStatus"] = base.ExpectedStatus
			}
		}
		if base.Keyword != "" {
			if _, ok := body["keyword"]; !ok {
				body["keyword"] = base.Keyword
			}
		}
		// What counts as up: --accept, else the monitor's own, else the
		// API's default (from expectedStatus). Only exact keeps a code.
		switch {
		case accept != "":
			body["accept"] = accept
		case expected > 0:
			body["accept"] = "exact"
		case base.Accept != "":
			body["accept"] = base.Accept
		}
		if acc, ok := body["accept"].(string); ok && acc != "exact" {
			delete(body, "expectedStatus")
		}
	}

	switch sub {
	case "create":
		if name == "" {
			return usageErr("usage: brctl uptime create NAME --target URL|host:port [--kind http|tcp] [--accept success|responding|exact]")
		}
		if target == "" {
			return usageErr("--target is required (a URL for http, host:port for tcp)")
		}
		if kind != "http" && kind != "tcp" {
			return usageErr("--kind is http or tcp, not %q", kind)
		}
		body := map[string]any{}
		applyFlags(body, uptimeMonitor{Name: name}, false)
		var m uptimeMonitor
		if err := a.c.do("POST", base, body, &m); err != nil {
			return err
		}
		if a.json {
			return a.printJSON(m)
		}
		return a.done(m, "Created uptime monitor %s (%s %s) on %s", m.Name, m.Kind, m.Target, slug)
	case "show", "get":
		if name == "" {
			return usageErr("usage: brctl uptime show NAME|ID")
		}
		m, err := a.findUptime(slug, name)
		if err != nil {
			return err
		}
		return a.getPrint(base + "/" + m.ID)
	case "update":
		if name == "" {
			return usageErr("usage: brctl uptime update NAME|ID [--target URL] [--interval S] [--accept responding] [--enabled=false]")
		}
		m, err := a.findUptime(slug, name)
		if err != nil {
			return err
		}
		body := map[string]any{"name": m.Name}
		applyFlags(body, m, true)
		var out uptimeMonitor
		if err := a.c.do("PUT", base+"/"+m.ID, body, &out); err != nil {
			return err
		}
		if a.json {
			return a.printJSON(out)
		}
		return a.done(out, "Updated uptime monitor %s", m.Name)
	case "delete", "rm":
		if name == "" {
			return usageErr("usage: brctl uptime delete NAME|ID")
		}
		m, err := a.findUptime(slug, name)
		if err != nil {
			return err
		}
		if err := a.confirm(args, "Delete uptime monitor "+m.Name+"?", ""); err != nil {
			return err
		}
		var out any
		if err := a.c.do("DELETE", base+"/"+m.ID, nil, &out); err != nil {
			return err
		}
		return a.done(out, "Deleted uptime monitor %s", m.Name)
	case "share":
		if name == "" {
			return usageErr("usage: brctl uptime share NAME|ID on|off")
		}
		m, err := a.findUptime(slug, name)
		if err != nil {
			return err
		}
		on := true
		if len(pos) > 1 {
			switch strings.ToLower(pos[1]) {
			case "on", "true", "yes":
				on = true
			case "off", "false", "no":
				on = false
			default:
				return usageErr("share takes on or off, not %q", pos[1])
			}
		}
		var out any
		if err := a.c.do("POST", base+"/"+m.ID+"/share", map[string]any{"enabled": on}, &out); err != nil {
			return err
		}
		return a.printAny(out)
	}
	return usageErr("unknown uptime command %q", sub)
}

// countsAsUp says in words which answers count as up.
func countsAsUp(m uptimeMonitor) string {
	if m.Kind != "http" {
		return "-"
	}
	switch m.Accept {
	case "responding":
		return "below 500"
	case "exact":
		return "only " + strconv.Itoa(m.ExpectedStatus)
	}
	return "2xx or 3xx"
}
