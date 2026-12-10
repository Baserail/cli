package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// TestRegions lists the regions open to the team, default marked.
func TestRegions(t *testing.T) {
	f, srv := newFakeAPI(t)
	f.HandleFunc("GET /api/v1/regions", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("team") != "acme" {
			http.Error(w, `{"detail":"team is required"}`, 422)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"currency": "NGN", "regions": []map[string]any{
			{"id": "ng-abj-1", "name": "Abuja", "country": "NG", "default": true, "capacity": []map[string]any{{"plan": "2xl", "available": false}}},
			{"id": "ng-los-1", "name": "Lagos", "country": "NG", "preview": true},
		}})
	})
	ta := newTestApp(t, srv)
	if code := ta.exitCode("regions"); code != exitOK {
		t.Fatalf("exit %d %s", code, ta.errOut.String())
	}
	lines := strings.Split(strings.TrimSpace(ta.out.String()), "\n")
	if len(lines) != 3 || !strings.Contains(lines[1], "ng-abj-1") || !strings.Contains(lines[1], "yes") || !strings.Contains(lines[1], "2xl") ||
		!strings.Contains(lines[2], "early access") {
		t.Fatalf("regions:\n%s", ta.out.String())
	}
}

// TestTeamMembers: list, invite, change a role, remove (asking first) and
// cancel an invite, finding people by email.
func TestTeamMembers(t *testing.T) {
	f, srv := newFakeAPI(t)
	f.json("GET /api/v1/teams/acme/members", 200, map[string]any{
		"members": []map[string]any{{"userId": "u1", "name": "Ada", "email": "ada@acme.ng", "role": "owner", "joinedAt": "2026-11-01T10:00:00Z"},
			{"userId": "u2", "name": "Bo", "email": "bo@acme.ng", "role": "member", "joinedAt": "2026-11-02T10:00:00Z"}},
		"invites":   []map[string]any{{"id": "i1", "email": "cy@acme.ng", "role": "viewer", "expiresAt": "2026-12-16T10:00:00Z"}},
		"canManage": true,
	})
	f.json("POST /api/v1/teams/acme/invites", 201, map[string]any{"id": "i2", "email": "di@acme.ng", "role": "viewer", "expiresAt": "2026-12-16T10:00:00Z"})
	f.json("PUT /api/v1/teams/acme/members/u2/role", 204, nil)
	f.json("DELETE /api/v1/teams/acme/members/u2", 204, nil)
	f.json("DELETE /api/v1/teams/acme/invites/i1", 204, nil)

	ta := newTestApp(t, srv)
	if code := ta.exitCode("team", "members"); code != exitOK || !strings.Contains(ta.out.String(), "bo@acme.ng") || !strings.Contains(ta.out.String(), "(invited)") {
		t.Fatalf("members: %d\n%s", code, ta.out.String())
	}
	ta = newTestApp(t, srv)
	if code := ta.exitCode("team", "invite", "di@acme.ng", "--role", "viewer", "--json"); code != exitOK || f.bodies["POST /api/v1/teams/acme/invites"]["role"] != "viewer" {
		t.Fatalf("invite: %d %v", code, f.bodies)
	}
	ta = newTestApp(t, srv)
	if code := ta.exitCode("team", "invite", "di@acme.ng", "--role", "admin"); code != exitUsage {
		t.Fatalf("a role that doesn't exist: %d", code)
	}
	ta = newTestApp(t, srv)
	if code := ta.exitCode("team", "role", "BO@acme.ng", "viewer"); code != exitOK || f.bodies["PUT /api/v1/teams/acme/members/u2/role"]["role"] != "viewer" {
		t.Fatalf("role: %d %s", code, ta.errOut.String())
	}
	ta = newTestApp(t, srv)
	if code := ta.exitCode("team", "remove", "bo@acme.ng"); code != exitUsage || f.called("DELETE /api/v1/teams/acme/members/u2") != 0 {
		t.Fatalf("remove asks first: %d", code)
	}
	ta = newTestApp(t, srv)
	if code := ta.exitCode("team", "remove", "bo@acme.ng", "--yes"); code != exitOK || f.called("DELETE /api/v1/teams/acme/members/u2") != 1 {
		t.Fatalf("remove --yes: %d", code)
	}
	ta = newTestApp(t, srv)
	if code := ta.exitCode("team", "remove", "zed@acme.ng", "--yes"); code != exitNotFound {
		t.Fatalf("not a member: %d", code)
	}
	ta = newTestApp(t, srv)
	if code := ta.exitCode("team", "uninvite", "cy@acme.ng"); code != exitOK || f.called("DELETE /api/v1/teams/acme/invites/i1") != 1 {
		t.Fatalf("uninvite: %d", code)
	}
}

// TestLogs pages through older lines up to --limit and prints them oldest
// first, with the filters passed on.
func TestLogs(t *testing.T) {
	f, srv := newFakeAPI(t)
	var queries []string
	f.HandleFunc("GET /api/v1/databases/db1/logs", func(w http.ResponseWriter, r *http.Request) {
		queries = append(queries, r.URL.RawQuery)
		rec := func(ts, msg string) map[string]any {
			return map[string]any{"time": ts, "instance": "pg-1", "severity": "ERROR", "message": msg}
		}
		if r.URL.Query().Get("before") == "" {
			_ = json.NewEncoder(w).Encode(map[string]any{"records": []any{rec("2026-12-09T10:03:00Z", "third"), rec("2026-12-09T10:02:00Z", "second")},
				"stored": true, "next": "2026-12-09T10:02:00Z"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"records": []any{rec("2026-12-09T10:01:00Z", "first"), rec("2026-12-09T10:00:00Z", "zeroth")}, "stored": true})
	})
	ta := newTestApp(t, srv)
	if code := ta.exitCode("db", "logs", "orders", "--since", "24h", "--problems", "--search", "deadlock", "--limit", "3"); code != exitOK {
		t.Fatalf("exit %d %s", code, ta.errOut.String())
	}
	out := ta.out.String()
	if i, j, k := strings.Index(out, "first"), strings.Index(out, "second"), strings.Index(out, "third"); i < 0 || i > j || j > k || strings.Contains(out, "zeroth") {
		t.Fatalf("oldest first, at most 3:\n%s", out)
	}
	if len(queries) != 2 || !strings.Contains(queries[0], "window=24h") || !strings.Contains(queries[0], "show=problems") || !strings.Contains(queries[0], "query=deadlock") {
		t.Fatalf("queries: %v", queries)
	}
	ta = newTestApp(t, srv)
	if code := ta.exitCode("db", "logs", "orders", "--since", "2h"); code != exitUsage {
		t.Fatalf("a window the API doesn't have: %d", code)
	}
}

func TestMetrics(t *testing.T) {
	f, srv := newFakeAPI(t)
	f.json("GET /api/v1/databases/db1/metrics", 200, map[string]any{"range": "24h", "growthPerDay": 1 << 20, "fullInDays": 40,
		"series": []map[string]any{
			{"key": "storage", "unit": "bytes", "limit": 10 << 30, "points": [][]float64{{1, 2 << 30}, {2, 3 << 30}}},
			{"key": "cache_hit", "unit": "ratio", "points": [][]float64{{1, 0.99}}},
		}})
	ta := newTestApp(t, srv)
	if code := ta.exitCode("db", "metrics", "orders"); code != exitOK {
		t.Fatalf("exit %d %s", code, ta.errOut.String())
	}
	out := ta.out.String()
	for _, want := range []string{"storage", "3.0 GB", "10.0 GB", "cache hit", "99.0%", "full in about 40 days"} {
		if !strings.Contains(out, want) {
			t.Errorf("metrics lacks %q:\n%s", want, out)
		}
	}
}

// TestResizeAndRotate: both ask first, then send what the API expects;
// rotate-password prints only the new connection string.
func TestResizeAndRotate(t *testing.T) {
	f, srv := newFakeAPI(t)
	f.json("POST /api/v1/databases/db1/resize", 202, map[string]any{"id": "db1", "name": "orders", "plan": "large", "status": "ready"})
	f.json("POST /api/v1/databases/db1/rotate-password", 200, map[string]any{"uri": "postgresql://app:new@db.test:5432/app"})
	ta := newTestApp(t, srv)
	if code := ta.exitCode("db", "resize", "orders", "huge"); code != exitUsage {
		t.Fatalf("a plan that doesn't exist: %d", code)
	}
	ta = newTestApp(t, srv)
	if code := ta.exitCode("db", "resize", "orders", "large", "--yes"); code != exitOK || f.bodies["POST /api/v1/databases/db1/resize"]["plan"] != "large" {
		t.Fatalf("resize: %d %v", code, f.bodies)
	}
	ta = newTestApp(t, srv)
	if code := ta.exitCode("db", "rotate-password", "orders"); code != exitUsage || f.called("POST /api/v1/databases/db1/rotate-password") != 0 {
		t.Fatalf("rotate asks first: %d", code)
	}
	ta = newTestApp(t, srv)
	if code := ta.exitCode("db", "rotate-password", "orders", "--yes"); code != exitOK || strings.TrimSpace(ta.out.String()) != "postgresql://app:new@db.test:5432/app" {
		t.Fatalf("rotate: %d %q", code, ta.out.String())
	}
}

// TestRestoreDeleted finds a deleted database by name and restores it.
func TestRestoreDeleted(t *testing.T) {
	f, srv := newFakeAPI(t)
	f.json("GET /api/v1/teams/acme/databases/deleted", 200, map[string]any{"databases": []map[string]any{
		{"id": "old1", "name": "shop", "plan": "small", "region": "ng-abj-1", "deletedAt": "2026-12-01T00:00:00Z", "restorableUntil": "2026-12-31T00:00:00Z"},
		{"id": "old2", "name": "twin"}, {"id": "old3", "name": "twin"}}})
	f.json("POST /api/v1/databases/old1/restore-deleted", 202, map[string]any{"id": "new1", "name": "shop-back", "status": "provisioning"})
	ta := newTestApp(t, srv)
	if code := ta.exitCode("db", "deleted"); code != exitOK || !strings.Contains(ta.out.String(), "2026-12-31") {
		t.Fatalf("deleted: %d\n%s", code, ta.out.String())
	}
	ta = newTestApp(t, srv)
	if code := ta.exitCode("db", "restore-deleted", "shop", "--name", "shop-back", "--allow", "1.2.3.4,5.6.7.8"); code != exitOK {
		t.Fatalf("restore: %d %s", code, ta.errOut.String())
	}
	if b := f.bodies["POST /api/v1/databases/old1/restore-deleted"]; b["name"] != "shop-back" || len(b["allowList"].([]any)) != 2 {
		t.Fatalf("body: %v", b)
	}
	ta = newTestApp(t, srv)
	if code := ta.exitCode("db", "restore-deleted", "twin"); code != exitConflict {
		t.Fatalf("two of that name: %d", code)
	}
	ta = newTestApp(t, srv)
	if code := ta.exitCode("db", "restore-deleted", "nothing"); code != exitNotFound {
		t.Fatalf("none of that name: %d", code)
	}
}

// TestBucketConfirmations: deleting a bucket, its files or a key asks first.
func TestBucketConfirmations(t *testing.T) {
	f, srv := newFakeAPI(t)
	f.json("GET /api/v1/teams/acme/buckets", 200, map[string]any{"buckets": []map[string]any{{"id": "b1", "name": "uploads", "sizeBytes": 2048, "objects": 2}}})
	f.json("GET /api/v1/buckets/b1/keys", 200, map[string]any{"keys": []map[string]any{{"id": "k1", "name": "app", "accessKeyId": "GK1"}}})
	f.json("DELETE /api/v1/buckets/b1", 202, nil)
	f.json("DELETE /api/v1/buckets/b1/keys/k1", 204, nil)
	f.json("POST /api/v1/buckets/b1/objects/delete", 200, map[string]any{"deleted": 1})
	for _, c := range [][]string{{"bucket", "delete", "uploads"}, {"bucket", "revoke", "uploads", "app"}, {"bucket", "del", "uploads", "a.txt"}} {
		ta := newTestApp(t, srv)
		if code := ta.exitCode(c...); code != exitUsage {
			t.Errorf("brctl %s without --yes: exit %d", strings.Join(c, " "), code)
		}
	}
	if n := f.called("DELETE /api/v1/buckets/b1") + f.called("DELETE /api/v1/buckets/b1/keys/k1") + f.called("POST /api/v1/buckets/b1/objects/delete"); n != 0 {
		t.Fatalf("%d changes without confirmation", n)
	}
	ta := newTestApp(t, srv)
	ta.interactive, ta.in = true, strings.NewReader("uploads\n")
	if code := ta.exitCode("bucket", "delete", "uploads", "--json"); code != exitOK || f.called("DELETE /api/v1/buckets/b1") != 1 || !strings.Contains(ta.out.String(), `"deleting": true`) {
		t.Fatalf("typed the name: exit %d %q", code, ta.out.String())
	}
	ta = newTestApp(t, srv)
	if code := ta.exitCode("bucket", "revoke", "uploads", "app", "--yes"); code != exitOK || f.called("DELETE /api/v1/buckets/b1/keys/k1") != 1 {
		t.Fatalf("revoke --yes: exit %d", code)
	}
}
