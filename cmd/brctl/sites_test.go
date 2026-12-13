package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestSiteCreateRebuildBuilds(t *testing.T) {
	mux := projectMux()
	var body map[string]any
	mux.HandleFunc("POST "+pb+"/sites", func(w http.ResponseWriter, r *http.Request) {
		body = nil
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"bucket": map[string]any{"id": "b7", "name": "folake", "region": "ng-abj-1", "regionName": "Abuja", "status": "ready",
				"site":    map[string]any{"repoUrl": "https://github.com/folake/portfolio", "ref": "main"},
				"website": map[string]any{"enabled": true, "url": "https://folake.ng-abj-1.baserail.app"}},
			"build": map[string]any{"id": "bd1", "bucketId": "b7", "repoUrl": "https://github.com/folake/portfolio", "ref": "main", "status": "queued"},
		})
	})
	mux.HandleFunc("GET /api/v1/teams/acme/buckets", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"buckets": []map[string]any{{"id": "b7", "name": "folake", "status": "ready"}}})
	})
	rebuilt := false
	mux.HandleFunc("POST /api/v1/buckets/b7/site/builds", func(w http.ResponseWriter, r *http.Request) {
		rebuilt = true
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "bd2", "bucketId": "b7", "ref": "main", "status": "queued"})
	})
	mux.HandleFunc("GET /api/v1/buckets/b7/site/builds", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"builds": []map[string]any{
			{"id": "bd2", "ref": "main", "status": "building", "createdAt": "2026-12-13T10:00:00Z"},
			{"id": "bd1", "ref": "main", "commitSha": "0123456789abcdef", "status": "failed", "error": "npm run build exited 1", "createdAt": "2026-12-13T09:00:00Z"},
		}})
	})
	a, out := apiAppForTest(t, mux)

	if err := a.site([]string{"create", "folake", "--repo", "https://github.com/folake/portfolio", "--branch", "main"}); err != nil {
		t.Fatal(err)
	}
	if body["name"] != "folake" || body["repoUrl"] != "https://github.com/folake/portfolio" || body["ref"] != "main" || body["environmentId"] != nil {
		t.Fatalf("create body = %v", body)
	}
	if _, ok := body["region"]; ok {
		t.Fatalf("no --region, no region: %v", body)
	}
	if s := out.String(); !strings.Contains(s, "Created folake in Abuja") || !strings.Contains(s, "https://folake.ng-abj-1.baserail.app") {
		t.Fatalf("create output:\n%s", s)
	}

	// After brctl env use staging, the site goes in Staging.
	if err := a.envCmd([]string{"use", "staging"}); err != nil {
		t.Fatal(err)
	}
	if err := a.site([]string{"create", "folake", "--repo", "https://github.com/folake/portfolio"}); err != nil {
		t.Fatal(err)
	}
	if body["environmentId"] != "e-stg" || body["ref"] != nil {
		t.Fatalf("create in staging, default branch: %v", body)
	}

	out.Reset()
	if err := a.site([]string{"rebuild", "folake"}); err != nil {
		t.Fatal(err)
	}
	if !rebuilt || !strings.Contains(out.String(), "Build bd2 queued for folake (main)") {
		t.Fatalf("rebuild: rebuilt=%v out=%q", rebuilt, out.String())
	}

	out.Reset()
	if err := a.site([]string{"builds", "folake"}); err != nil {
		t.Fatal(err)
	}
	if s := out.String(); !strings.Contains(s, "bd1") || !strings.Contains(s, "0123456") || !strings.Contains(s, "npm run build exited 1") {
		t.Fatalf("builds output:\n%s", s)
	}
}

func TestSiteUsageErrors(t *testing.T) {
	a, _ := apiAppForTest(t, projectMux())
	for _, args := range [][]string{{"create"}, {"create", "folake"}, {"rebuild"}, {"builds", "--json"}} {
		err := a.site(args)
		if ce := classify(err, ""); ce.Code != exitUsage {
			t.Errorf("brctl site %v: code %d (%v), want usage", args, ce.Code, err)
		}
	}
	if err := a.site([]string{"frobnicate"}); err == nil {
		t.Fatal("unknown site command should fail")
	}
}

func TestSiteHelpAndCompletion(t *testing.T) {
	path := helpPath(helpEntries(), []string{"site", "create"})
	if strings.Join(path, " ") != "site create" {
		t.Fatalf("help path = %v", path)
	}
	a, out := apiAppForTest(t, http.NewServeMux())
	if err := a.completion([]string{"bash"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "'site rebuild'|'site builds')") {
		t.Fatal("bash completion doesn't complete site names")
	}
}
