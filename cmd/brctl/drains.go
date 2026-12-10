package main

import (
	"fmt"
	"os"
	"strings"
)

// Log drains: stream database logs to an HTTPS endpoint, Datadog,
// Better Stack, syslog or one of the team's buckets.

type logDrain struct {
	ID           string  `json:"id"`
	Kind         string  `json:"kind"`
	URL          string  `json:"url"`
	OnlyProblems bool    `json:"onlyProblems"`
	SentCount    int64   `json:"sentCount"`
	LastSentAt   *string `json:"lastSentAt"`
	LastError    string  `json:"lastError"`
	FailingSince *string `json:"failingSince"`
	CreatedAt    string  `json:"createdAt"`
}

var drainKinds = []string{"https", "datadog", "betterstack", "syslog", "bucket"}

// defaultDrainKeyEnv names the env var holding the API key for kinds that
// need one, so the key never has to be typed on the command line.
var defaultDrainKeyEnv = map[string]string{
	"datadog":     "DATADOG_API_KEY",
	"betterstack": "BETTERSTACK_API_KEY",
}

func (a *app) dbDrains(d database, id string, rest []string) error {
	var out struct {
		Drains []logDrain `json:"drains"`
		Max    int        `json:"max"`
	}
	if err := a.c.do("GET", id+"/log-drains", nil, &out); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(out.Drains)
	}
	w := a.table("ID", "KIND", "DESTINATION", "PROBLEMS ONLY", "SENT", "LAST ERROR")
	for _, dr := range out.Drains {
		dest := dr.URL
		fmt.Fprintf(w, "%s\t%s\t%s\t%t\t%d\t%s\n", dr.ID, dr.Kind, dest, dr.OnlyProblems, dr.SentCount, orDash(dr.LastError))
	}
	return w.Flush()
}

func (a *app) dbDrainCreate(d database, id string, rest []string) error {
	fs := newFlags("db drain-create")
	kind := fs.String("kind", "", "https, datadog, betterstack, syslog or bucket (required)")
	urlFlag := fs.String("url", "", "destination URL (https, datadog, betterstack, syslog)")
	bucket := fs.String("bucket", "", "destination bucket name (bucket drains)")
	keyEnv := fs.String("api-key-env", "", "env var holding the API key (default: the kind's usual one)")
	problems := fs.Bool("problems", false, "only send problems (warnings and errors)")
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if *kind == "" {
		return usageErr("--kind is required: one of %s", strings.Join(drainKinds, ", "))
	}
	body := map[string]any{"kind": *kind}
	if *urlFlag != "" {
		body["url"] = *urlFlag
	}
	if *bucket != "" {
		body["bucket"] = *bucket
	}
	if *problems {
		body["onlyProblems"] = true
	}
	envName := *keyEnv
	if envName == "" {
		envName = defaultDrainKeyEnv[*kind]
	}
	if envName != "" {
		key := os.Getenv(envName)
		if key == "" {
			return usageErr("%s is not set; the %s drain needs its API key in that env var", envName, *kind)
		}
		body["apiKey"] = key
	}
	var out struct {
		logDrain
		SigningSecret string `json:"signingSecret"`
	}
	if err := a.c.do("POST", id+"/log-drains", body, &out); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(out)
	}
	fmt.Fprintf(a.out, "Log drain %s (%s) on %s\n", out.ID, out.Kind, d.Name)
	if out.SigningSecret != "" {
		fmt.Fprintf(a.errw(), "Signing secret (save it now, it is shown once): %s\n", out.SigningSecret)
	}
	return nil
}

func (a *app) dbDrainDeleteTest(d database, id string, rest []string, del bool) error {
	if len(rest) == 0 || strings.HasPrefix(rest[0], "-") {
		return usageErr("usage: brctl db drain-%s NAME DRAIN-ID", map[bool]string{true: "delete", false: "test"}[del])
	}
	drainID := rest[0]
	if del {
		if err := a.confirm(rest, "Stop log drain "+drainID+" on "+d.Name+"?", ""); err != nil {
			return err
		}
		var out any
		if err := a.c.do("DELETE", id+"/log-drains/"+drainID, nil, &out); err != nil {
			return err
		}
		return a.done(out, "Stopped log drain %s on %s", drainID, d.Name)
	}
	var out struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := a.c.do("POST", id+"/log-drains/"+drainID+"/test", nil, &out); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(out)
	}
	if out.OK {
		return a.done(out, "Test message delivered by drain %s on %s", drainID, d.Name)
	}
	return fmt.Errorf("drain %s test failed: %s", drainID, orDash(out.Error))
}
