package main

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

const pb = "/api/v1/teams/acme/projects/p1"

// projectMux: a team with one project (Shop), two environments and a web
// deployment, api, running in Production.
func projectMux(extra ...map[string]any) *http.ServeMux {
	mux := http.NewServeMux()
	projects := []map[string]any{{"id": "p1", "name": "Shop", "slug": "shop", "monthSpendMinor": 1234500}}
	projects = append(projects, extra...)
	mux.HandleFunc("GET /api/v1/teams/acme/projects", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"projects": projects})
	})
	mux.HandleFunc("GET "+pb+"/environments", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"environments": []map[string]any{
			{"id": "e-prod", "name": "Production", "slug": "production", "projectId": "p1", "deploymentCount": 1},
			{"id": "e-stg", "name": "Staging", "slug": "staging", "projectId": "p1"},
		}})
	})
	mux.HandleFunc("GET "+pb+"/deployments", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"deployments": []map[string]any{
			{"id": "d1", "name": "api", "slug": "api", "environmentId": "e-prod", "type": "web", "status": "ready", "replicas": 1, "readyReplicas": 1,
				"url": "https://api.ng-abj-1.baserail.app", "serviceHost": "app.t-acme-api.svc.cluster.local", "repoUrl": "https://github.com/acme/api"},
		}})
	})
	return mux
}

func TestDatabaseGoesInTheProject(t *testing.T) {
	mux := projectMux()
	var body map[string]any
	mux.HandleFunc("POST /api/v1/teams/acme/databases", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "db9", "name": "orders", "plan": "small", "status": "creating"})
	})
	a, _ := apiAppForTest(t, mux)
	if err := a.db([]string{"create", "orders", "--plan", "small", "--allow", "203.0.113.9"}); err != nil {
		t.Fatal(err)
	}
	if body["projectId"] != "p1" || body["environmentId"] != nil {
		t.Fatalf("the team's only project, no environment: %v", body)
	}

	// After brctl env use staging, new databases go in Staging.
	if err := a.envCmd([]string{"use", "staging"}); err != nil {
		t.Fatal(err)
	}
	if err := a.db([]string{"create", "orders2", "--plan", "small", "--allow", "203.0.113.9"}); err != nil {
		t.Fatal(err)
	}
	if body["projectId"] != "p1" || body["environmentId"] != "e-stg" {
		t.Fatalf("after env use staging: %v", body)
	}
}

func TestProjectChoice(t *testing.T) {
	a, out := apiAppForTest(t, projectMux(map[string]any{"id": "p2", "name": "Blog", "slug": "blog"}))
	err := a.db([]string{"create", "orders", "--plan", "small", "--allow", "203.0.113.9"})
	if ce := classify(err, ""); ce.Code != exitUsage || !strings.Contains(ce.Msg, "2 projects") || !strings.Contains(ce.Hint, "project use") {
		t.Fatalf("two projects and none chosen: %v", err)
	}
	if err := a.projectCmd([]string{"use", "blog"}); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := a.projectCmd([]string{"list"}); err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`(?m)^\*\s+Blog`).MatchString(out.String()) {
		t.Fatalf("project list marks the one in use:\n%s", out.String())
	}
	p, err := a.project("")
	if err != nil || p.ID != "p2" {
		t.Fatalf("saved project: %v %v", p, err)
	}
	a.projectFlag = "shop"
	if p, _ := a.project(""); p.ID != "p1" {
		t.Fatalf("--project wins over the saved one: %v", p)
	}
}

func TestDeployCreateInternalAndShow(t *testing.T) {
	mux := projectMux()
	var body map[string]any
	mux.HandleFunc("POST "+pb+"/deployments", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "d2", "name": "worker-api", "slug": "worker-api", "type": "web", "status": "provisioning", "internalOnly": true,
			"environmentId": "e-prod", "serviceHost": "app.t-acme-worker-api.svc.cluster.local"})
	})
	a, out := apiAppForTest(t, mux)
	if err := a.deployCmd([]string{"create", "worker-api", "--image", "ghcr.io/acme/w:1", "--internal", "--port", "9000", "--var", "MODE=queue", "--var=LOG=debug"}); err != nil {
		t.Fatal(err)
	}
	if body["internalOnly"] != true || body["port"] != float64(9000) || body["image"] != "ghcr.io/acme/w:1" {
		t.Fatalf("create body: %v", body)
	}
	if env, _ := body["env"].([]any); len(env) != 2 {
		t.Fatalf("--var twice: %v", body["env"])
	}
	if !strings.Contains(out.String(), "No public address") || !strings.Contains(out.String(), "worker-api.production.shop.acme.baserail.internal") {
		t.Fatalf("create output:\n%s", out.String())
	}

	out.Reset()
	if err := a.deployCmd([]string{"show", "api"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"public address: https://api.ng-abj-1.baserail.app", "private name: api.production.shop.acme.baserail.internal"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("show lacks %q:\n%s", want, out.String())
		}
	}
}

func TestDeployDomains(t *testing.T) {
	mux := projectMux()
	var added map[string]any
	retried := false
	mux.HandleFunc("POST "+pb+"/deployments/d1/domains", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&added)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "dom1", "domain": "shop.example.com", "status": "pending",
			"cnameTarget": "api.ng-abj-1.baserail.app", "txtName": "_baserail.shop.example.com", "txtValue": "br-verify=abc"})
	})
	mux.HandleFunc("GET "+pb+"/deployments/d1/domains", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"domains": []map[string]any{{"id": "dom1", "domain": "shop.example.com", "status": "pending"}}})
	})
	mux.HandleFunc("POST "+pb+"/deployments/d1/domains/dom1/retry", func(w http.ResponseWriter, r *http.Request) {
		retried = true
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "dom1", "domain": "shop.example.com", "status": "active"})
	})
	a, out := apiAppForTest(t, mux)
	if err := a.deployCmd([]string{"domain-add", "api", "shop.example.com"}); err != nil {
		t.Fatal(err)
	}
	if added["domain"] != "shop.example.com" {
		t.Fatalf("domain body: %v", added)
	}
	for _, want := range []string{"CNAME  shop.example.com  →  api.ng-abj-1.baserail.app", "TXT    _baserail.shop.example.com  →  br-verify=abc"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("domain-add lacks %q:\n%s", want, out.String())
		}
	}
	out.Reset()
	if err := a.deployCmd([]string{"domain-check", "api", "shop.example.com"}); err != nil {
		t.Fatal(err)
	}
	if !retried || !strings.Contains(out.String(), "active") {
		t.Fatalf("domain-check: retried=%v\n%s", retried, out.String())
	}
}

func TestEnvVarsKeepSecrets(t *testing.T) {
	mux := projectMux()
	var put map[string]any
	mux.HandleFunc("GET "+pb+"/environments/e-stg/env", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"env": []map[string]any{{"key": "API_KEY", "masked": true}, {"key": "MODE", "value": "test"}}})
	})
	mux.HandleFunc("PUT "+pb+"/environments/e-stg/env", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&put)
		_ = json.NewEncoder(w).Encode(map[string]any{"env": []any{}})
	})
	a, _ := apiAppForTest(t, mux)
	a.envFlag = "staging"
	if err := a.envCmd([]string{"vars", "set", "MODE=live", "NEW=1"}); err != nil {
		t.Fatal(err)
	}
	env := put["env"].([]any)
	got := map[string]map[string]any{}
	for _, v := range env {
		m := v.(map[string]any)
		got[m["key"].(string)] = m
	}
	if len(got) != 3 || got["API_KEY"]["value"] != "" || got["API_KEY"]["secret"] != true || got["MODE"]["value"] != "live" || got["NEW"]["value"] != "1" {
		t.Fatalf("the whole layer goes back, secrets blank (kept): %v", env)
	}
	if err := a.envCmd([]string{"vars", "unset", "MODE"}); err != nil {
		t.Fatal(err)
	}
	if env := put["env"].([]any); len(env) != 1 {
		t.Fatalf("unset MODE leaves API_KEY: %v", env)
	}
}

func TestEnvPromoteDryRun(t *testing.T) {
	mux := projectMux()
	var body map[string]any
	mux.HandleFunc("POST "+pb+"/environments/e-stg/promote", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		_ = json.NewEncoder(w).Encode(map[string]any{"dryRun": true, "entries": []map[string]any{
			{"key": "FEATURE_X", "status": "added"}, {"key": "OLD", "status": "removed"}, {"key": "SAME", "status": "unchanged"}}})
	})
	a, out := apiAppForTest(t, mux)
	if err := a.envCmd([]string{"promote", "staging", "production", "--dry-run"}); err != nil {
		t.Fatal(err)
	}
	if body["targetEnvironmentId"] != "e-prod" || body["dryRun"] != true {
		t.Fatalf("promote body: %v", body)
	}
	for _, want := range []string{"FEATURE_X", "added to Production", "removed from Production", "brctl env promote staging production"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("promote --dry-run lacks %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "SAME") {
		t.Fatalf("unchanged keys aren't listed:\n%s", out.String())
	}
}

func TestUptimeAccept(t *testing.T) {
	mux := http.NewServeMux()
	var created, updated map[string]any
	mux.HandleFunc("POST /api/v1/teams/acme/uptime", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&created)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "u1", "name": "MCP", "kind": "http"})
	})
	mux.HandleFunc("GET /api/v1/teams/acme/uptime", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"monitors": []map[string]any{{"id": "u1", "name": "MCP", "kind": "http", "target": "https://x/api/mcp",
			"enabled": true, "accept": "exact", "expectedStatus": 200, "intervalSeconds": 60}}})
	})
	mux.HandleFunc("PUT /api/v1/teams/acme/uptime/u1", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&updated)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "u1", "name": "MCP"})
	})
	a, out := apiAppForTest(t, mux)
	if err := a.uptimeCmd([]string{"create", "MCP", "--target", "https://x/api/mcp", "--accept", "responding"}); err != nil {
		t.Fatal(err)
	}
	if created["accept"] != "responding" || created["expectedStatus"] != nil {
		t.Fatalf("create --accept responding: %v", created)
	}
	if err := a.uptimeCmd([]string{"update", "MCP", "--accept", "responding"}); err != nil {
		t.Fatal(err)
	}
	if updated["accept"] != "responding" || updated["expectedStatus"] != nil || updated["intervalSeconds"] != float64(60) {
		t.Fatalf("update drops the exact code, keeps the rest: %v", updated)
	}
	if err := a.uptimeCmd([]string{"update", "MCP", "--interval", "120"}); err != nil {
		t.Fatal(err)
	}
	if updated["accept"] != "exact" || updated["expectedStatus"] != float64(200) {
		t.Fatalf("update without --accept keeps exact 200: %v", updated)
	}
	if err := a.uptimeCmd([]string{"create", "X", "--target", "https://x", "--accept", "below"}); classify(err, "").Code != exitUsage {
		t.Fatalf("a wrong --accept is a usage error: %v", err)
	}
	out.Reset()
	if err := a.uptimeCmd([]string{"list"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "only 200") {
		t.Fatalf("list says what counts as up:\n%s", out.String())
	}
}

func TestLogsTracesAndCurrencies(t *testing.T) {
	mux := http.NewServeMux()
	var logsQuery, tracesQuery string
	mux.HandleFunc("GET /api/v1/teams/acme/observe/logs", func(w http.ResponseWriter, r *http.Request) {
		logsQuery = r.URL.RawQuery
		_ = json.NewEncoder(w).Encode(map[string]any{"lines": []map[string]any{{"time": "2026-12-12T10:00:00Z", "kind": "deployment", "source": "api", "severity": "INFO", "message": "listening on :8080"}}})
	})
	mux.HandleFunc("GET /api/v1/teams/acme/observe/traces", func(w http.ResponseWriter, r *http.Request) {
		tracesQuery = r.URL.RawQuery
		_ = json.NewEncoder(w).Encode(map[string]any{"traces": []map[string]any{{"traceId": "t1", "service": "api", "rootOperation": "GET /orders", "durationMicros": 15000, "spanCount": 2}}})
	})
	mux.HandleFunc("GET /api/v1/teams/acme/observe/traces/t1", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"traceId": "t1", "spans": []map[string]any{
			{"spanId": "b", "parentSpanId": "a", "service": "api", "operation": "SELECT orders", "start": "2", "durationMicros": 9000},
			{"spanId": "a", "service": "api", "operation": "GET /orders", "start": "1", "durationMicros": 15000}}})
	})
	mux.HandleFunc("GET /api/currencies", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"currencies": []map[string]any{{"code": "NGN", "name": "Nigerian naira", "symbol": "₦", "minorUnits": 2, "minTopUpMinor": 100000, "maxTopUpMinor": 1000000000}}})
	})
	a, out := apiAppForTest(t, mux)
	if err := a.logsCmd([]string{"--since", "6h", "--source", "api", "--problems", "--search", "timeout"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"window=6h", "source=api", "level=problems", "query=timeout"} {
		if !strings.Contains(logsQuery, want) {
			t.Fatalf("logs query %q lacks %s", logsQuery, want)
		}
	}
	if !strings.Contains(out.String(), "listening on :8080") {
		t.Fatalf("logs:\n%s", out.String())
	}
	if err := a.logsCmd([]string{"--since", "2h"}); classify(err, "").Code != exitUsage {
		t.Fatalf("--since 2h isn't a window: %v", err)
	}
	if err := a.tracesCmd([]string{"--service", "api", "--slower-than", "500ms"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(tracesQuery, "services=api") || !strings.Contains(tracesQuery, "minDuration=500ms") {
		t.Fatalf("traces query: %q", tracesQuery)
	}
	out.Reset()
	if err := a.traceCmd([]string{"t1"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "api GET /orders  15ms\n  api SELECT orders  9ms") {
		t.Fatalf("trace tree:\n%s", out.String())
	}
	out.Reset()
	a.c.cfg.Token = "" // public: no token needed
	if err := a.currenciesCmd(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "₦1,000.00") {
		t.Fatalf("currencies:\n%s", out.String())
	}
}

func TestDeployAutoscale(t *testing.T) {
	mux := projectMux()
	var body map[string]any
	mux.HandleFunc("PUT "+pb+"/deployments/d1/autoscaling", func(w http.ResponseWriter, r *http.Request) {
		body = nil
		_ = json.NewDecoder(r.Body).Decode(&body)
		as := map[string]any{"enabled": false, "targetCpuPercent": 70, "maxAllowed": 10}
		if body["enabled"] == true {
			as = map[string]any{"enabled": true, "min": body["min"], "max": body["max"], "targetCpuPercent": 60, "running": 2, "maxAllowed": 10}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "d1", "name": "api", "slug": "api", "replicas": 1, "autoscaling": as})
	})
	mux.HandleFunc("GET "+pb+"/deployments/d1/scale-events", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"events": []map[string]any{
			{"from": 2, "to": 4, "reason": "Busier: CPU at 92% of what each copy asks for (aim 60%)", "createdAt": "2026-12-13T10:00:00Z"},
		}})
	})
	a, out := apiAppForTest(t, mux)
	if err := a.deployCmd([]string{"autoscale", "api", "--min", "2", "--max", "6", "--cpu", "60%"}); err != nil {
		t.Fatal(err)
	}
	if body["enabled"] != true || body["min"] != float64(2) || body["max"] != float64(6) || body["targetCpuPercent"] != float64(60) {
		t.Fatalf("autoscale body: %v", body)
	}
	if _, set := body["targetMemoryPercent"]; set {
		t.Fatalf("memory sent without --memory: %v", body)
	}
	if !strings.Contains(out.String(), "now runs 2 to 6 copies") {
		t.Fatalf("autoscale output:\n%s", out.String())
	}

	if err := a.deployCmd([]string{"autoscale", "api"}); err == nil {
		t.Fatal("autoscale without a range or --off must be a usage error")
	}

	out.Reset()
	if err := a.deployCmd([]string{"autoscale", "api", "--off"}); err != nil {
		t.Fatal(err)
	}
	if body["enabled"] != false || len(body) != 1 {
		t.Fatalf("off body: %v", body)
	}
	if !strings.Contains(out.String(), "Autoscaling off for api: it runs 1 copy") {
		t.Fatalf("off output:\n%s", out.String())
	}

	out.Reset()
	if err := a.deployCmd([]string{"scale-events", "api"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "2 -> 4") || !strings.Contains(out.String(), "Busier: CPU at 92%") {
		t.Fatalf("scale-events output:\n%s", out.String())
	}
}

func TestDeploymentCopiesColumn(t *testing.T) {
	d := deployment{ReadyReplicas: 3, Replicas: 1}
	if got := d.copies(); got != "3/1" {
		t.Errorf("fixed: %q", got)
	}
	d.Autoscaling = autoscaling{Enabled: true, Min: 2, Max: 6, Running: 4}
	if got := d.copies(); got != "3/4 (2-6)" {
		t.Errorf("autoscaled: %q", got)
	}
}
