package main

import (
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// One place for the team's logs (databases, deployments and builds) and
// the traces its apps send by OTLP; the team's custom domains; and the
// currencies Baserail bills in.

const observeUsage = `  brctl logs [--since 1h] [--source NAME] [--kind database|deployment|build] [--problems|--slow] [--search TEXT] [--limit 100]
                                        the team's logs in one list, newest first: databases, deployments and builds
  brctl traces [--since 1h] [--service S] [--operation OP] [--slower-than 500ms] [--limit 50]   traces your apps send by OTLP
  brctl trace TRACE-ID                  one trace's spans, as a tree, with how long each took
  brctl domains                         every custom domain in the team, what it points at and whether it's live
  brctl currencies                      the currencies Baserail bills in, with the smallest and largest top-up
`

// consoleOnlyHelp: what brctl can't do, because the API keeps it to a
// person signed in to the console.
const consoleOnlyHelp = `In the console only (they need a person signed in, not an API token):
  Dispatch (questions and threads), the team's own model keys for Dispatch, and connecting GitHub.
`

// otlpCollector is where deployments send traces (docs: Observe → Traces).
const otlpCollector = "http://otel-collector.baserail-logs.svc.cluster.local:4318"

var observeWindows = []string{"5m", "15m", "1h", "6h", "24h", "3d", "7d", "14d", "30d"}

func (a *app) logsCmd(args []string) error {
	vals, bools, _, err := splitFlags(args,
		map[string]bool{"since": true, "source": true, "kind": true, "search": true, "limit": true, "page": true},
		map[string]bool{"problems": true, "slow": true})
	if err != nil {
		return err
	}
	_, base, err := a.teamBase()
	if err != nil {
		return err
	}
	q := url.Values{}
	if v := vals["since"]; v != "" {
		if !slices.Contains(observeWindows, v) {
			return usageErr("--since is one of %s, not %q", strings.Join(observeWindows, ", "), v)
		}
		q.Set("window", v)
	}
	if v := vals["kind"]; v != "" {
		if !slices.Contains([]string{"database", "deployment", "build", "all"}, v) {
			return usageErr("--kind is database, deployment, build or all, not %q", v)
		}
		q.Set("kind", v)
	}
	switch {
	case bools["problems"] && bools["slow"]:
		return usageErr("--problems or --slow, not both")
	case bools["problems"]:
		q.Set("level", "problems")
	case bools["slow"]:
		q.Set("level", "slow")
	}
	for flag, key := range map[string]string{"source": "source", "search": "query", "page": "page"} {
		if vals[flag] != "" {
			q.Set(key, vals[flag])
		}
	}
	if v := vals["limit"]; v != "" {
		if _, err := strconv.Atoi(v); err != nil {
			return usageErr("--limit needs a number, not %q", v)
		}
		q.Set("limit", v)
	}
	path := base + "/observe/logs"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var out struct {
		Lines []struct {
			Time     string `json:"time"`
			Kind     string `json:"kind"`
			Source   string `json:"source"`
			Severity string `json:"severity"`
			Message  string `json:"message"`
			Page     string `json:"page"`
		} `json:"lines"`
		Next    string `json:"next"`
		Missing []any  `json:"missing"`
	}
	if err := a.c.do("GET", path, nil, &out); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(out)
	}
	if len(out.Lines) == 0 {
		fmt.Fprintln(a.out, "No log lines match.")
	}
	for _, l := range out.Lines {
		fmt.Fprintf(a.out, "%s %-10s %-20s %-7s %s\n", l.Time, l.Kind, l.Source, l.Severity, l.Message)
	}
	if len(out.Missing) > 0 {
		fmt.Fprintf(a.errw(), "(some sources didn't answer: %v)\n", out.Missing)
	}
	if out.Next != "" {
		fmt.Fprintf(a.errw(), "(older lines: add --page %s)\n", out.Next)
	}
	return nil
}

type traceSpan struct {
	SpanID         string `json:"spanId"`
	ParentSpanID   string `json:"parentSpanId"`
	Service        string `json:"service"`
	Operation      string `json:"operation"`
	Start          string `json:"start"`
	DurationMicros int64  `json:"durationMicros"`
}

func micros(n int64) string {
	return (time.Duration(n) * time.Microsecond).Round(10 * time.Microsecond).String()
}

func (a *app) tracesCmd(args []string) error {
	vals, _, _, err := splitFlags(args,
		map[string]bool{"since": true, "service": true, "operation": true, "slower-than": true, "limit": true}, nil)
	if err != nil {
		return err
	}
	_, base, err := a.teamBase()
	if err != nil {
		return err
	}
	q := url.Values{}
	if v := vals["since"]; v != "" {
		if !slices.Contains(observeWindows, v) {
			return usageErr("--since is one of %s, not %q", strings.Join(observeWindows, ", "), v)
		}
		q.Set("window", v)
	}
	if v := vals["service"]; v != "" {
		for _, s := range strings.Split(v, ",") {
			q.Add("services", strings.TrimSpace(s))
		}
	}
	if v := vals["operation"]; v != "" {
		q.Set("operation", v)
	}
	if v := vals["slower-than"]; v != "" {
		if _, err := time.ParseDuration(v); err != nil {
			return usageErr("--slower-than takes a duration like 500ms or 2s, not %q", v)
		}
		q.Set("minDuration", v)
	}
	if v := vals["limit"]; v != "" {
		if _, err := strconv.Atoi(v); err != nil {
			return usageErr("--limit needs a number, not %q", v)
		}
		q.Set("limit", v)
	}
	path := base + "/observe/traces"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var out struct {
		Traces []struct {
			TraceID        string `json:"traceId"`
			Start          string `json:"start"`
			DurationMicros int64  `json:"durationMicros"`
			SpanCount      int    `json:"spanCount"`
			Error          bool   `json:"error"`
			Service        string `json:"service"`
			RootOperation  string `json:"rootOperation"`
		} `json:"traces"`
		Missing []any `json:"missing"`
	}
	if err := a.c.do("GET", path, nil, &out); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(out)
	}
	if len(out.Traces) == 0 {
		fmt.Fprintln(a.out, "No traces. A deployment sends them by OTLP: brctl deploy vars NAME set OTEL_EXPORTER_OTLP_ENDPOINT="+otlpCollector+" OTEL_SERVICE_NAME=NAME")
		return nil
	}
	w := a.table("TRACE", "STARTED", "SERVICE", "OPERATION", "TOOK", "SPANS", "ERROR")
	for _, t := range out.Traces {
		e := ""
		if t.Error {
			e = "yes"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%d\t%s\n", t.TraceID, t.Start, t.Service, t.RootOperation, micros(t.DurationMicros), t.SpanCount, e)
	}
	return w.Flush()
}

func (a *app) traceCmd(args []string) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return usageErr("usage: brctl trace TRACE-ID (brctl traces lists them)")
	}
	_, base, err := a.teamBase()
	if err != nil {
		return err
	}
	var out struct {
		TraceID string      `json:"traceId"`
		Spans   []traceSpan `json:"spans"`
	}
	if err := a.c.do("GET", base+"/observe/traces/"+url.PathEscape(args[0]), nil, &out); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(out)
	}
	children := map[string][]traceSpan{}
	ids := map[string]bool{}
	for _, s := range out.Spans {
		ids[s.SpanID] = true
	}
	var roots []traceSpan
	for _, s := range out.Spans {
		if s.ParentSpanID == "" || !ids[s.ParentSpanID] {
			roots = append(roots, s)
		} else {
			children[s.ParentSpanID] = append(children[s.ParentSpanID], s)
		}
	}
	byStart := func(l []traceSpan) { sort.SliceStable(l, func(i, j int) bool { return l[i].Start < l[j].Start }) }
	byStart(roots)
	var walk func(s traceSpan, depth int)
	walk = func(s traceSpan, depth int) {
		fmt.Fprintf(a.out, "%s%s %s  %s\n", strings.Repeat("  ", depth), s.Service, s.Operation, micros(s.DurationMicros))
		kids := children[s.SpanID]
		byStart(kids)
		for _, k := range kids {
			walk(k, depth+1)
		}
	}
	for _, r := range roots {
		walk(r, 0)
	}
	return nil
}

func (a *app) domainsCmd(args []string) error {
	_, base, err := a.teamBase()
	if err != nil {
		return err
	}
	var out struct {
		Domains []struct {
			Domain string `json:"domain"`
			Kind   string `json:"kind"`
			Status string `json:"status"`
			Error  string `json:"error"`
			Target struct {
				Name string `json:"name"`
				Kind string `json:"kind"`
			} `json:"target"`
		} `json:"domains"`
	}
	if err := a.c.do("GET", base+"/domains", nil, &out); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(out.Domains)
	}
	if len(out.Domains) == 0 {
		fmt.Fprintln(a.out, "No custom domains. Add one to a deployment: brctl deploy domain-add NAME DOMAIN")
		return nil
	}
	w := a.table("DOMAIN", "FOR", "STATUS", "PROBLEM")
	for _, d := range out.Domains {
		fmt.Fprintf(w, "%s\t%s %s\t%s\t%s\n", d.Domain, d.Target.Kind, d.Target.Name, d.Status, d.Error)
	}
	return w.Flush()
}

// currencies reads the public /api/currencies: no token needed.
func (a *app) currenciesCmd() error {
	var out struct {
		Currencies []struct {
			Code          string  `json:"code"`
			Name          string  `json:"name"`
			Symbol        string  `json:"symbol"`
			MinorUnits    int     `json:"minorUnits"`
			MinTopUpMinor int64   `json:"minTopUpMinor"`
			MaxTopUpMinor int64   `json:"maxTopUpMinor"`
			Presets       []int64 `json:"topUpPresetsMinor"`
		} `json:"currencies"`
	}
	if err := a.c.send("GET", "/api/currencies", nil, &out, nil); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(out.Currencies)
	}
	w := a.table("CODE", "NAME", "SMALLEST TOP-UP", "LARGEST TOP-UP")
	for _, c := range out.Currencies {
		fmt.Fprintf(w, "%s\t%s\t%s%s\t%s%s\n", c.Code, c.Name, c.Symbol, majorUnits(c.MinTopUpMinor, c.MinorUnits), c.Symbol, majorUnits(c.MaxTopUpMinor, c.MinorUnits))
	}
	return w.Flush()
}

func majorUnits(minor int64, units int) string {
	if units == 2 {
		return money(minor)
	}
	div := int64(1)
	for range units {
		div *= 10
	}
	return strconv.FormatInt(minor/div, 10)
}
