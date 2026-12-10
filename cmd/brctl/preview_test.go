package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestPreviewInGitHubActions: in a pull_request run, `brctl db preview
// create shop --wait` reads the pull request from the event, asks for the
// pr-N preview, waits for it through the source, and prints only the
// connection string; delete is fine when the preview is already gone.
func TestPreviewInGitHubActions(t *testing.T) {
	dir := t.TempDir()
	event := filepath.Join(dir, "event.json")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(event, []byte(`{"number":142,"pull_request":{"number":142,"head":{"ref":"feat/cart","sha":"abc1234def"}}}`), 0o600))
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv("GITHUB_EVENT_PATH", event)
	t.Setenv("GITHUB_REPOSITORY", "acme/shop")
	t.Setenv("GITHUB_HEAD_REF", "")
	t.Setenv("GITHUB_SHA", "merge-sha")

	var put map[string]any
	polls := 0
	deleted := false
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/teams/acme/databases", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"databases": []map[string]any{{"id": "src1", "name": "shop", "status": "ready"}}})
	})
	pv := func(status string) map[string]any {
		return map[string]any{"key": "pr-142", "database": map[string]any{"id": "p1", "name": "shop-pr-142", "status": status}}
	}
	mux.HandleFunc("PUT /api/v1/databases/src1/previews/pr-142", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&put)
		w.WriteHeader(http.StatusCreated)
		p := pv("provisioning")
		p["created"] = true
		_ = json.NewEncoder(w).Encode(p)
	})
	mux.HandleFunc("GET /api/v1/databases/src1/previews/pr-142", func(w http.ResponseWriter, r *http.Request) {
		polls++
		_ = json.NewEncoder(w).Encode(pv("ready"))
	})
	mux.HandleFunc("GET /api/v1/databases/src1/previews/pr-142/credentials", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"uri": "postgresql://app:pw@db.test:6433/app?sslmode=require"})
	})
	mux.HandleFunc("DELETE /api/v1/databases/src1/previews/pr-142", func(w http.ResponseWriter, r *http.Request) {
		if deleted {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"detail": "shop has no preview \"pr-142\""})
			return
		}
		deleted = true
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(pv("deleting"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	var out bytes.Buffer
	a := &app{c: &client{cfg: config{API: srv.URL, Token: "t"}, http: srv.Client()}, out: &out, team: "acme"}
	must(a.db([]string{"preview", "create", "shop", "--allow-runner", "--expires", "3d", "--wait"}))
	if got := strings.TrimSpace(out.String()); got != "postgresql://app:pw@db.test:6433/app?sslmode=require" {
		t.Fatalf("stdout must be the connection string alone, got %q", got)
	}
	want := map[string]any{"prNumber": float64(142), "repo": "acme/shop", "branch": "feat/cart", "commit": "abc1234def", "allowCaller": true, "expiresInHours": float64(72)}
	for k, v := range want {
		if put[k] != v {
			t.Errorf("body %s = %v, want %v (body %v)", k, put[k], v, put)
		}
	}
	if _, ok := put["sleepAfterMinutes"]; ok || polls == 0 {
		t.Fatalf("sleep left to the default; waited through the source: %v, %d polls", put, polls)
	}

	out.Reset()
	must(a.db([]string{"preview", "delete", "shop"}))
	must(a.db([]string{"preview", "delete", "shop", "pr-142"}))
	if !strings.Contains(out.String(), "Deleting shop-pr-142") || !strings.Contains(out.String(), "nothing to delete") {
		t.Fatalf("delete: %q", out.String())
	}

	mux.HandleFunc("GET /api/v1/databases/src1/previews", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"previews": []any{pv("ready")}, "limit": 3})
	})
	t.Setenv("GITHUB_ACTIONS", "")
	out.Reset()
	must(a.db([]string{"preview", "list", "shop"}))
	if !strings.Contains(out.String(), "shop-pr-142") {
		t.Fatalf("list needs no key: %q", out.String())
	}
	if err := a.db([]string{"preview", "create", "shop"}); err == nil || !strings.Contains(err.Error(), "give a key") {
		t.Fatalf("outside a pull request, a key is needed: %v", err)
	}
}
