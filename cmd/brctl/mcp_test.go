package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestMCPServe: each line goes to the hosted server with the token; its
// answer comes back as one line; notifications get none; a lapsed token is
// renewed with the refresh token and saved.
func TestMCPServe(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("BASERAIL_MCP_TOKEN", "")
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/oauth/token":
			r.ParseForm()
			if r.PostForm.Get("grant_type") != "refresh_token" || r.PostForm.Get("refresh_token") != "old-refresh" || r.PostForm.Get("client_id") != "brctl" {
				http.Error(w, `{"error":"invalid_grant"}`, 400)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"access_token": "new-access", "refresh_token": "new-refresh", "expires_in": 3600})
		case "/api/mcp":
			mu.Lock()
			seen = append(seen, r.Header.Get("Authorization"))
			mu.Unlock()
			if r.Header.Get("Authorization") != "Bearer new-access" {
				http.Error(w, "no", 401)
				return
			}
			var m map[string]any
			json.NewDecoder(r.Body).Decode(&m)
			if m["id"] == nil {
				w.WriteHeader(202)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": m["id"], "result": map[string]any{"method": m["method"]}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(saveConfig(config{API: srv.URL, MCP: &mcpLogin{URL: srv.URL + "/api/mcp", Access: "old-access", Refresh: "old-refresh", Expires: time.Now().Add(-time.Minute)}}))
	a := &app{c: &client{cfg: config{API: srv.URL}, http: srv.Client()}}
	var out bytes.Buffer
	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}` + "\n" + `{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n\n" + `{"jsonrpc":"2.0","id":"b","method":"tools/list"}` + "\n")
	must(a.mcpServe(in, &out))
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], `"id":1`) || !strings.Contains(lines[1], `"tools/list"`) {
		t.Fatalf("answers: %q", out.String())
	}
	if seen[0] != "Bearer new-access" {
		t.Fatalf("the lapsed token is renewed before sending: %v", seen)
	}
	if saved := loadSaved(); saved.MCP.Refresh != "new-refresh" || saved.MCP.Access != "new-access" {
		t.Fatalf("saved: %+v", saved.MCP)
	}

	// A refused refresh is the request's error, not silence.
	must(saveConfig(config{API: srv.URL, MCP: &mcpLogin{URL: srv.URL + "/api/mcp", Access: "x", Refresh: "revoked", Expires: time.Now().Add(-time.Minute)}}))
	out.Reset()
	must(a.mcpServe(strings.NewReader(`{"jsonrpc":"2.0","id":3,"method":"ping"}`+"\n"), &out))
	if !strings.Contains(out.String(), `"id":3`) || !strings.Contains(out.String(), "brctl mcp login") {
		t.Fatalf("refused: %s", out.String())
	}
	_ = io.Discard
}
