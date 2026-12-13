package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func apiAppForTest(t *testing.T, mux *http.ServeMux) (*app, *bytes.Buffer) {
	t.Helper()
	home := t.TempDir() // brctl project use / env use save here, not in the real config
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home+"/.config")
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	var out bytes.Buffer
	return &app{c: &client{cfg: config{API: srv.URL, Token: "t"}, http: srv.Client()}, out: &out, team: "acme", yes: true}, &out
}

func shopMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/teams/acme/databases", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"databases": []map[string]any{{"id": "src1", "name": "shop", "status": "ready", "plan": "dev"}}})
	})
	return mux
}

func TestProposeWaitApproveReject(t *testing.T) {
	mux := shopMux()
	var posted map[string]any
	polls := 0
	approved := false
	mux.HandleFunc("POST /api/v1/databases/src1/proposals", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&posted)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "p1", "databaseId": "src1", "title": posted["title"], "sql": posted["sql"], "status": "queued", "createdAt": "2026-12-10T04:00:00Z"})
	})
	mux.HandleFunc("GET /api/v1/databases/src1/proposals/p1", func(w http.ResponseWriter, r *http.Request) {
		polls++
		status := "tried"
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "p1", "databaseId": "src1", "title": "add t", "sql": "CREATE TABLE t (id int);", "status": status, "createdAt": "2026-12-10T04:00:00Z", "trial": map[string]any{"ms": 12.5, "locks": []any{map[string]any{"relation": "public.t", "mode": "AccessExclusiveLock"}}}})
	})
	mux.HandleFunc("POST /api/v1/databases/src1/proposals/p1/approve", func(w http.ResponseWriter, r *http.Request) {
		approved = true
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "p1", "databaseId": "src1", "title": "add t", "status": "applied", "createdAt": "2026-12-10T04:00:00Z"})
	})
	mux.HandleFunc("GET /api/v1/databases/src1/proposals", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"proposals": []map[string]any{{"id": "p1", "title": "add t", "status": "tried", "createdAt": "2026-12-10T04:00:00Z"}}})
	})
	mux.HandleFunc("POST /api/v1/databases/src1/proposals/p2/reject", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "p2", "databaseId": "src1", "title": "drop x", "status": "rejected", "createdAt": "2026-12-10T04:00:00Z"})
	})
	a, out := apiAppForTest(t, mux)

	if err := a.db([]string{"propose", "shop", "CREATE TABLE t (id int);", "--wait"}); err != nil {
		t.Fatal(err)
	}
	if posted["sql"] != "CREATE TABLE t (id int);" || posted["title"] != "CREATE TABLE t (id int);" {
		t.Fatalf("proposal body = %v", posted)
	}
	if !strings.Contains(out.String(), "Tried on a copy OK") || !strings.Contains(out.String(), "brctl db approve-proposal shop p1") {
		t.Fatalf("propose --wait output:\n%s", out.String())
	}

	out.Reset()
	if err := a.db([]string{"approve-proposal", "shop", "p1"}); err != nil {
		t.Fatal(err)
	}
	if !approved || !strings.Contains(out.String(), "Applied to shop (p1)") {
		t.Fatalf("approve: approved=%v out=%q", approved, out.String())
	}

	out.Reset()
	if err := a.db([]string{"reject-proposal", "shop", "p2"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Rejected proposal p2") {
		t.Fatalf("reject:\n%s", out.String())
	}

	out.Reset()
	if err := a.db([]string{"proposals", "shop"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "add t") {
		t.Fatalf("list:\n%s", out.String())
	}
}

func TestRestoreProofs(t *testing.T) {
	mux := shopMux()
	mux.HandleFunc("GET /api/v1/databases/src1/restore-proofs", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"proofs": []map[string]any{{"id": "r1", "status": "passed", "manual": true, "backupId": "b1", "restoreSeconds": 93, "tables": 4, "createdAt": "2026-12-10T04:44:05Z", "checks": map[string]any{"rowsCompared": 41, "problems": 0, "canary": true}}}})
	})
	mux.HandleFunc("POST /api/v1/databases/src1/restore-proofs", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "r2", "status": "restoring", "manual": true, "backupId": "b2", "createdAt": "2026-12-10T05:00:00Z"})
	})
	a, out := apiAppForTest(t, mux)
	if err := a.db([]string{"restore-proofs", "shop"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "passed") || !strings.Contains(out.String(), "93s") || !strings.Contains(out.String(), "41") {
		t.Fatalf("proofs:\n%s", out.String())
	}
	out.Reset()
	if err := a.db([]string{"test-restore", "shop"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Restore drill started for shop (backup b2)") {
		t.Fatalf("test-restore:\n%s", out.String())
	}
}

func TestInsightsMaintenanceAndStats(t *testing.T) {
	mux := shopMux()
	var historyQuery string
	mux.HandleFunc("GET /api/v1/databases/src1/insights/history", func(w http.ResponseWriter, r *http.Request) {
		historyQuery = r.URL.RawQuery
		_ = json.NewEncoder(w).Encode(map[string]any{"statements": []map[string]any{{"query": "select * from orders", "queryId": "q1", "calls": 10, "totalMs": 123.4, "meanMs": 12.3}}})
	})
	mux.HandleFunc("GET /api/v1/databases/src1/maintenance", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{{"id": "m1", "kind": "upgrade", "reason": "security", "windowStart": "2026-12-12T02:00:00Z"}}})
	})
	var windowBody map[string]any
	mux.HandleFunc("PUT /api/v1/databases/src1/maintenance-window", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&windowBody)
		_ = json.NewEncoder(w).Encode(map[string]any{"day": "monday", "hour": 2, "timeZone": "Africa/Lagos", "durationMinutes": 60, "custom": true, "nextStart": "2026-12-14T02:00:00+01:00"})
	})
	mux.HandleFunc("GET /api/v1/databases/src1/schema/stats", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("table") != "orders" {
			t.Errorf("table param = %q", r.URL.Query().Get("table"))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"table": "orders", "estRows": 5000, "columns": []any{map[string]any{"name": "id", "type": "bigint"}}})
	})
	a, out := apiAppForTest(t, mux)

	if err := a.db([]string{"insights-history", "shop", "--range", "7d", "--order", "mean", "--limit", "5"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(historyQuery, "range=7d") || !strings.Contains(historyQuery, "order=mean") || !strings.Contains(historyQuery, "limit=5") {
		t.Fatalf("history query: %s", historyQuery)
	}
	if !strings.Contains(out.String(), "select * from orders") {
		t.Fatalf("insights:\n%s", out.String())
	}

	out.Reset()
	if err := a.db([]string{"maintenance-window", "shop", "set", "--day", "monday", "--hour", "2"}); err != nil {
		t.Fatal(err)
	}
	if windowBody["day"] != "monday" || windowBody["hour"] != float64(2) {
		t.Fatalf("window body: %v", windowBody)
	}
	if !strings.Contains(out.String(), "Maintenance window set for shop: monday at 02:00 (Africa/Lagos time); next one opens 2026-12-14 01:00 UTC") {
		t.Fatalf("window:\n%s", out.String())
	}

	out.Reset()
	if err := a.db([]string{"schema-stats", "shop", "--table", "orders"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "orders") {
		t.Fatalf("stats:\n%s", out.String())
	}
}

func TestDrains(t *testing.T) {
	t.Setenv("DATADOG_API_KEY", "fake-drain-key")
	mux := shopMux()
	var posted map[string]any
	mux.HandleFunc("POST /api/v1/databases/src1/log-drains", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&posted)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "d1", "kind": "datadog", "createdAt": "2026-12-10T04:00:00Z"})
	})
	mux.HandleFunc("GET /api/v1/databases/src1/log-drains", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"drains": []map[string]any{{"id": "d1", "kind": "datadog", "onlyProblems": true, "sentCount": 3}}, "max": 3})
	})
	a, out := apiAppForTest(t, mux)
	if err := a.db([]string{"drain-create", "shop", "--kind", "datadog", "--problems"}); err != nil {
		t.Fatal(err)
	}
	if posted["kind"] != "datadog" || posted["apiKey"] != "fake-drain-key" || posted["onlyProblems"] != true {
		t.Fatalf("drain body: %v", posted)
	}
	out.Reset()
	if err := a.db([]string{"drains", "shop"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "datadog") {
		t.Fatalf("drains:\n%s", out.String())
	}
}

func TestApprovalsActivityPulse(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/teams/acme/pending-actions", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"actions": []map[string]any{{"id": "a1", "tool": "createDatabase", "target": "database shop", "status": "waiting", "createdAt": "2026-12-10T04:00:00Z", "expiresAt": "2026-12-10T05:00:00Z"}}})
	})
	var activityQuery string
	mux.HandleFunc("GET /api/v1/teams/acme/activity", func(w http.ResponseWriter, r *http.Request) {
		activityQuery = r.URL.RawQuery
		_ = json.NewEncoder(w).Encode(map[string]any{"events": []map[string]any{{"id": 7, "at": "2026-12-10T04:00:00Z", "action": "topup.paid", "summary": "Top-up paid", "category": "billing"}}, "next": nil})
	})
	mux.HandleFunc("GET /api/v1/teams/acme/pulse", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("range") != "1h" {
			t.Errorf("pulse range = %q", r.URL.Query().Get("range"))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"range": "1h", "from": "2026-12-10T04:00:00Z", "to": "2026-12-10T05:00:00Z", "databases": []map[string]any{{"name": "shop", "status": "ready", "cpu": map[string]any{"latest": 12.5}}}, "alerts": []any{}})
	})
	a, out := apiAppForTest(t, mux)
	if err := a.approvals([]string{"list"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "createDatabase") {
		t.Fatalf("approvals:\n%s", out.String())
	}
	out.Reset()
	if err := a.activityCmd([]string{"--category", "billing", "--limit", "5"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(activityQuery, "category=billing") || !strings.Contains(out.String(), "Top-up paid") {
		t.Fatalf("activity query %q out:\n%s", activityQuery, out.String())
	}
	out.Reset()
	if err := a.pulseCmd([]string{"--range", "1h"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "shop") {
		t.Fatalf("pulse:\n%s", out.String())
	}
}

func TestMigrationsBillingUptime(t *testing.T) {
	t.Setenv("SOURCE_DATABASE_URL", "postgres://u:p@source.invalid:5432/db?sslmode=require")
	mux := http.NewServeMux()
	var checkBody, createBody, topupBody, uptimeBody map[string]any
	mux.HandleFunc("POST /api/v1/teams/acme/migrations/check", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&checkBody)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "connected": true, "checks": []any{map[string]any{"name": "wal_level", "ok": true}}})
	})
	mux.HandleFunc("GET /api/v1/teams/acme/projects", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"projects": []map[string]any{{"id": "p1", "name": "Shop", "slug": "shop"}}})
	})
	mux.HandleFunc("POST /api/v1/teams/acme/migrations", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&createBody)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"databaseId": "new1", "phase": "syncing", "tablesTotal": 3})
	})
	mux.HandleFunc("POST /api/v1/teams/acme/top-ups", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&topupBody)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "t1", "reference": "BR-TEST", "status": "requested", "currency": "NGN", "totalMinor": 1000050})
	})
	mux.HandleFunc("POST /api/v1/teams/acme/uptime", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&uptimeBody)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "u1", "name": "API", "kind": "http", "target": "https://example.com/health", "enabled": true, "status": "unknown"})
	})
	a, out := apiAppForTest(t, mux)

	if err := a.migrateCmd([]string{"check"}); err != nil {
		t.Fatal(err)
	}
	if checkBody["sourceUri"] == nil || !strings.Contains(checkBody["sourceUri"].(string), "source.invalid") {
		t.Fatalf("check body: %v", checkBody)
	}
	out.Reset()
	if err := a.migrateCmd([]string{"create", "imported", "--plan", "small", "--allow", "203.0.113.9"}); err != nil {
		t.Fatal(err)
	}
	if createBody["name"] != "imported" || createBody["plan"] != "small" || createBody["sourceUri"] == nil || createBody["projectId"] != "p1" {
		t.Fatalf("create body: %v", createBody)
	}
	out.Reset()
	if err := a.topupCmd([]string{"create", "10000.50", "--currency", "NGN"}); err != nil {
		t.Fatal(err)
	}
	if topupBody["amountMinor"] != float64(1000050) || topupBody["currency"] != "NGN" {
		t.Fatalf("topup body: %v", topupBody)
	}
	if !strings.Contains(out.String(), "BR-TEST") {
		t.Fatalf("topup:\n%s", out.String())
	}
	out.Reset()
	if err := a.uptimeCmd([]string{"create", "API", "--target", "https://example.com/health"}); err != nil {
		t.Fatal(err)
	}
	if uptimeBody["name"] != "API" || uptimeBody["kind"] != "http" || uptimeBody["enabled"] != true {
		t.Fatalf("uptime body: %v", uptimeBody)
	}
}

func TestBucketWebhooksAndDomains(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/teams/acme/buckets", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"buckets": []map[string]any{{"id": "b1", "name": "assets", "status": "ready"}}})
	})
	var hookBody map[string]any
	mux.HandleFunc("POST /api/v1/buckets/b1/webhooks", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&hookBody)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "w1", "urlHint": "https://…/hook", "events": []string{"object.created"}, "signingSecret": "whsec_test"})
	})
	mux.HandleFunc("POST /api/v1/buckets/b1/domains", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "dom1", "domain": "cdn.example.com", "status": "pending", "cnameTarget": "assets.baserail.dev", "txtName": "_baserail-cdn.example.com", "txtValue": "verify123"})
	})
	a, out := apiAppForTest(t, mux)
	if err := a.bucket([]string{"webhook", "assets", "https://example.com/hook", "--events", "object.created"}); err != nil {
		t.Fatal(err)
	}
	if hookBody["url"] != "https://example.com/hook" {
		t.Fatalf("webhook body: %v", hookBody)
	}
	if ev, _ := hookBody["events"].([]any); len(ev) != 1 || ev[0] != "object.created" {
		t.Fatalf("webhook events: %v", hookBody["events"])
	}
	out.Reset()
	if err := a.bucket([]string{"domain-add", "assets", "cdn.example.com"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "TXT _baserail-cdn.example.com = verify123") {
		t.Fatalf("domain-add:\n%s", out.String())
	}
}
