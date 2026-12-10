package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestParseHours(t *testing.T) {
	for in, want := range map[string]int{"12h": 12, "3d": 72, "90m": 2, "1h": 1, "90d": 2160} {
		if got, err := parseHours(in); err != nil || got != want {
			t.Errorf("parseHours(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "d", "3", "0d", "-2h", "3w", "91d", "xh"} {
		if _, err := parseHours(bad); err == nil {
			t.Errorf("parseHours(%q) accepted", bad)
		}
	}
}

// TestVersions: `brctl db versions` lists what the API offers, newest first,
// and marks the default.
func TestVersions(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/postgres-versions" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"versions":[{"version":19,"default":false,"extensions":"contrib"},{"version":18,"default":true,"extensions":"full"}]}`))
	}))
	defer srv.Close()
	var out bytes.Buffer
	a := &app{c: &client{cfg: config{API: srv.URL, Token: "t"}, http: srv.Client()}, out: &out, team: "acme"}
	if err := a.db([]string{"versions"}); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[1], "19 ") || strings.Contains(lines[1], "yes") ||
		!strings.HasPrefix(lines[2], "18 ") || !strings.Contains(lines[2], "yes") || !strings.Contains(lines[2], "pgvector") {
		t.Fatalf("versions:\n%s", out.String())
	}
}
