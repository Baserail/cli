package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

// isolate points brctl's config at a temporary home, so tests never read
// or write the real one, and clears the environment's overrides.
func isolate(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home+"/.config")
	t.Setenv("BASERAIL_TOKEN", "")
	t.Setenv("BASERAIL_API", "")
}

// testApp is an app on srv with a token, no waiting between retries, and
// captured output.
type testApp struct {
	*app
	out, errOut bytes.Buffer
	slept       []time.Duration
}

func newTestApp(t *testing.T, srv *httptest.Server) *testApp {
	t.Helper()
	isolate(t)
	ta := &testApp{}
	api := "http://127.0.0.1:1"
	if srv != nil {
		api = srv.URL
	}
	ta.app = &app{
		c:   &client{cfg: config{API: api, Token: "brt_test"}, http: &http.Client{Timeout: 5 * time.Second}},
		out: &ta.out, errOut: &ta.errOut, team: "acme", in: strings.NewReader(""),
	}
	ta.c.sleep = func(d time.Duration) { ta.slept = append(ta.slept, d) }
	return ta
}

// exitCode runs a command line the way main does and returns its exit code.
func (ta *testApp) exitCode(args ...string) int {
	err := ta.run(args)
	return report(&ta.errOut, err, ta.json, ta.cmd)
}

// fakeAPI serves one team, acme, with the database orders (id db1).
type fakeAPI struct {
	*http.ServeMux
	mu     sync.Mutex
	calls  []string // "METHOD path"
	bodies map[string]map[string]any
}

func newFakeAPI(t *testing.T) (*fakeAPI, *httptest.Server) {
	f := &fakeAPI{ServeMux: http.NewServeMux(), bodies: map[string]map[string]any{}}
	f.json("GET /api/v1/teams/acme/databases", 200, map[string]any{"databases": []map[string]any{
		{"id": "db1", "name": "orders", "plan": "small", "status": "ready", "region": "ng-abj-1"}}})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.calls = append(f.calls, r.Method+" "+r.URL.Path)
		if r.Body != nil {
			var b map[string]any
			if json.NewDecoder(r.Body).Decode(&b) == nil {
				f.bodies[r.Method+" "+r.URL.Path] = b
			}
		}
		f.mu.Unlock()
		f.ServeMux.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeAPI) json(pattern string, status int, body any) {
	f.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if body != nil {
			_ = json.NewEncoder(w).Encode(body)
		}
	})
}

func (f *fakeAPI) called(call string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c == call {
			n++
		}
	}
	return n
}

// TestDefaultAPIIsBaserailDev: tokens go to the domain Baserail owns.
func TestDefaultAPIIsBaserailDev(t *testing.T) {
	isolate(t)
	if defaultAPI != "https://app.baserail.dev" {
		t.Fatalf("defaultAPI = %q", defaultAPI)
	}
	if c := loadConfig(); c.API != "https://app.baserail.dev" {
		t.Fatalf("with no config or BASERAIL_API, the API is %q", c.API)
	}
	if strings.Contains(usage, "baserail.io") {
		t.Fatal("the usage mentions baserail.io")
	}
}

// TestHelpForEveryCommand: --help, -h and help work for every documented
// command, print that command's usage, and never call the API.
func TestHelpForEveryCommand(t *testing.T) {
	f, srv := newFakeAPI(t)
	entries := helpEntries()
	if len(entries) < 60 {
		t.Fatalf("only %d commands in the usage", len(entries))
	}
	for _, e := range entries {
		if len(e.words) == 0 {
			t.Errorf("an entry with no command: %q", e.text)
			continue
		}
		for _, form := range [][]string{append(append([]string{}, e.words...), "--help"), append(append([]string{}, e.words...), "NAME", "-h"), append([]string{"help"}, e.words...)} {
			ta := newTestApp(t, srv)
			if code := ta.exitCode(form...); code != exitOK {
				t.Errorf("brctl %s: exit %d: %s", strings.Join(form, " "), code, ta.errOut.String())
			}
			if want := "brctl " + strings.Join(e.words, " "); !strings.Contains(ta.out.String(), want) {
				t.Errorf("brctl %s doesn't show %q:\n%s", strings.Join(form, " "), want, ta.out.String())
			}
		}
	}
	for _, form := range [][]string{{"db", "help"}, {"bucket", "help"}, {"sandbox", "--help"}, {"mcp", "-h"}, {"dbs", "ls", "--help"}, {"--json", "db", "--help"}} {
		ta := newTestApp(t, srv)
		if code := ta.exitCode(form...); code != exitOK || !strings.Contains(ta.out.String(), "brctl ") {
			t.Errorf("brctl %s: exit %d, %q", strings.Join(form, " "), code, ta.out.String())
		}
	}
	ta := newTestApp(t, srv)
	if code := ta.exitCode("frobnicate", "--help"); code != exitUsage {
		t.Errorf("help for an unknown command: exit %d", code)
	}
	ta = newTestApp(t, srv)
	if ta.exitCode("--help") != exitOK || !strings.Contains(ta.out.String(), "Exit codes:") {
		t.Errorf("brctl --help shows everything, with the exit codes:\n%s", ta.out.String())
	}
	if len(f.calls) != 0 {
		t.Fatalf("help called the API: %v", f.calls)
	}
}

// TestExitCodes: each kind of failure has its own exit code and a next step.
func TestExitCodes(t *testing.T) {
	for status, want := range map[int]int{400: exitUsage, 401: exitAuth, 403: exitAuth, 404: exitNotFound, 409: exitConflict,
		412: exitConflict, 422: exitUsage, 429: exitServer, 500: exitServer, 503: exitServer, 402: exitError} {
		ce := classify(&apiError{Status: status, Detail: "x"}, "db show")
		if ce.Code != want {
			t.Errorf("HTTP %d: exit %d, want %d", status, ce.Code, want)
		}
		if status != 400 && status != 422 && ce.Hint == "" {
			t.Errorf("HTTP %d: no next step", status)
		}
	}
	if ce := classify(&networkError{api: "https://x", err: errors.New("refused")}, ""); ce.Code != exitServer || !strings.Contains(ce.Hint, "BASERAIL_API") {
		t.Errorf("network: %+v", ce)
	}
	if ce := classify(errors.New("flag provided but not defined: -nope"), "db create"); ce.Code != exitUsage || !strings.Contains(ce.Hint, "brctl db create --help") {
		t.Errorf("bad flag: %+v", ce)
	}

	f, srv := newFakeAPI(t)
	f.json("GET /api/v1/databases/db1/credentials", 401, map[string]any{"detail": "that API token isn't valid"})
	f.json("GET /api/v1/teams/two/databases", 409, map[string]any{"detail": "busy"})
	for _, c := range []struct {
		args []string
		want int
	}{
		{[]string{"nope"}, exitUsage},
		{[]string{"db", "show"}, exitUsage},
		{[]string{"db", "create", "x", "--plan"}, exitUsage},
		{[]string{"db", "create", "x", "--nope", "1"}, exitUsage},
		{[]string{"db", "show", "missing"}, exitNotFound},
		{[]string{"db", "url", "orders"}, exitAuth},
		{[]string{"db", "list", "--team", "two"}, exitConflict},
		{[]string{"db", "frob", "orders"}, exitUsage},
		{[]string{"db", "expire", "orders", "3w"}, exitUsage},
	} {
		ta := newTestApp(t, srv)
		if code := ta.exitCode(c.args...); code != c.want {
			t.Errorf("brctl %s: exit %d, want %d (%s)", strings.Join(c.args, " "), code, c.want, ta.errOut.String())
		}
		if !strings.Contains(ta.errOut.String(), "next: ") {
			t.Errorf("brctl %s: no next step: %s", strings.Join(c.args, " "), ta.errOut.String())
		}
	}
	ta := newTestApp(t, nil)
	ta.c.cfg.Token = ""
	if code := ta.exitCode("db", "list"); code != exitAuth || !strings.Contains(ta.errOut.String(), "brctl login") {
		t.Errorf("not logged in: exit %d, %s", code, ta.errOut.String())
	}
	ta = newTestApp(t, nil)
	if code := ta.exitCode("db", "list"); code != exitServer {
		t.Errorf("no API to reach: exit %d", code)
	}
	ta = newTestApp(t, srv)
	if code := ta.exitCode("db", "show", "missing", "--json"); code != exitNotFound {
		t.Fatalf("exit %d", code)
	}
	var e struct {
		Error struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
			Hint    string `json:"hint"`
		} `json:"error"`
	}
	if err := json.Unmarshal(ta.errOut.Bytes(), &e); err != nil || e.Error.Code != exitNotFound || e.Error.Hint == "" {
		t.Fatalf("--json errors are JSON on stderr: %v %q", err, ta.errOut.String())
	}
}

// TestRetries: safe requests are retried with backoff on busy answers and
// network failures; creates carry one Idempotency-Key across attempts;
// other POSTs are sent once.
func TestRetries(t *testing.T) {
	var mu sync.Mutex
	hits := map[string]int{}
	keys := map[string][]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		k := r.Method + " " + r.URL.Path
		hits[k]++
		n := hits[k]
		keys[k] = append(keys[k], r.Header.Get("Idempotency-Key"))
		mu.Unlock()
		switch {
		case k == "GET /busy" && n <= 2:
			w.Header().Set("Retry-After", "2")
			w.WriteHeader(503)
		case k == "POST /api/v1/teams/acme/databases" && n == 1:
			w.WriteHeader(502)
		case k == "POST /api/v1/databases/db1/failover":
			w.WriteHeader(503)
		case k == "DELETE /gone" && n == 1:
			w.WriteHeader(504)
		case k == "DELETE /gone":
			w.WriteHeader(404)
		case k == "GET /always":
			w.WriteHeader(503)
		default:
			_, _ = w.Write([]byte(`{"ok":true}`))
		}
	}))
	defer srv.Close()
	ta := newTestApp(t, srv)
	var out map[string]any
	if err := ta.c.do("GET", "/busy", nil, &out); err != nil || out["ok"] != true || hits["GET /busy"] != 3 {
		t.Fatalf("GET retried: %v %v %d", err, out, hits["GET /busy"])
	}
	if len(ta.slept) != 2 || ta.slept[0] != 2*time.Second {
		t.Fatalf("Retry-After honoured: %v", ta.slept)
	}
	if err := ta.c.do("POST", "/api/v1/teams/acme/databases", map[string]any{"name": "x"}, nil); err != nil {
		t.Fatalf("create retried: %v", err)
	}
	if ks := keys["POST /api/v1/teams/acme/databases"]; len(ks) != 2 || ks[0] == "" || ks[0] != ks[1] {
		t.Fatalf("one Idempotency-Key across attempts: %q", ks)
	}
	err := ta.c.do("POST", "/api/v1/databases/db1/failover", nil, nil)
	if hits["POST /api/v1/databases/db1/failover"] != 1 || classify(err, "").Code != exitServer {
		t.Fatalf("a POST that isn't safe to repeat is sent once: %d, %v", hits["POST /api/v1/databases/db1/failover"], err)
	}
	if err := ta.c.do("DELETE", "/gone", nil, nil); err != nil {
		t.Fatalf("a retried delete that finds nothing is done: %v", err)
	}
	ta.slept = nil
	if err := ta.c.do("GET", "/always", nil, nil); hits["GET /always"] != defaultRetries+1 || classify(err, "").Code != exitServer {
		t.Fatalf("gives up after %d attempts: %d, %v", defaultRetries+1, hits["GET /always"], err)
	}
	for i, d := range ta.slept {
		if d <= 0 || d > 8*time.Second {
			t.Fatalf("backoff %d: %v", i, d)
		}
	}
	srv.Close()
	hits = map[string]int{}
	err = ta.c.do("GET", "/busy", nil, nil)
	var ne *networkError
	if !errors.As(err, &ne) || classify(err, "").Code != exitServer {
		t.Fatalf("network failure: %v", err)
	}
}

func TestSafeToRetry(t *testing.T) {
	for _, c := range []struct {
		method, path string
		want         bool
	}{
		{"GET", "/api/v1/teams/acme/databases", true},
		{"PUT", "/api/v1/databases/db1/allow-list", true},
		{"DELETE", "/api/v1/databases/db1", true},
		{"POST", "/api/v1/teams/acme/databases", true},
		{"POST", "/api/v1/teams/acme/buckets", true},
		{"POST", "/api/v1/buckets/b1/keys", true},
		{"POST", "/api/v1/teams/acme/invites", true},
		{"POST", "/api/v1/databases/db1/sql", true},
		{"POST", "/api/v1/databases/db1/restore", false},
		{"POST", "/api/v1/databases/db1/rotate-password", false},
		{"POST", "/api/v1/databases/db1/backups", false},
		{"POST", "/api/v1/sandboxes", false},
	} {
		if got := safeToRetry(c.method, c.path); got != c.want {
			t.Errorf("%s %s: %v", c.method, c.path, got)
		}
	}
}

// TestConfirmations: destructive commands ask; --yes skips it; with no
// terminal they refuse rather than guess.
func TestConfirmations(t *testing.T) {
	f, srv := newFakeAPI(t)
	f.json("DELETE /api/v1/databases/db1", 202, nil)
	f.json("POST /api/v1/databases/db1/failover", 202, nil)

	ta := newTestApp(t, srv)
	if code := ta.exitCode("db", "delete", "orders"); code != exitUsage || !strings.Contains(ta.errOut.String(), "--yes") {
		t.Fatalf("no terminal, no --yes: exit %d %s", code, ta.errOut.String())
	}
	if f.called("DELETE /api/v1/databases/db1") != 0 {
		t.Fatal("deleted without confirmation")
	}

	ta = newTestApp(t, srv)
	ta.interactive, ta.in = true, strings.NewReader("order\n")
	if code := ta.exitCode("db", "delete", "orders"); code != exitError || f.called("DELETE /api/v1/databases/db1") != 0 {
		t.Fatalf("the wrong name typed: exit %d", code)
	}
	if !strings.Contains(ta.errOut.String(), "Type orders to confirm") {
		t.Fatalf("prompt: %q", ta.errOut.String())
	}

	ta = newTestApp(t, srv)
	ta.interactive, ta.in = true, strings.NewReader("orders\n")
	if code := ta.exitCode("db", "delete", "orders"); code != exitOK || f.called("DELETE /api/v1/databases/db1") != 1 {
		t.Fatalf("the name typed: exit %d %s", code, ta.errOut.String())
	}

	ta = newTestApp(t, srv)
	if code := ta.exitCode("--yes", "db", "delete", "orders"); code != exitOK || f.called("DELETE /api/v1/databases/db1") != 2 {
		t.Fatalf("--yes before the command: exit %d", code)
	}
	ta = newTestApp(t, srv)
	if code := ta.exitCode("db", "delete", "orders", "-y"); code != exitOK || f.called("DELETE /api/v1/databases/db1") != 3 {
		t.Fatalf("-y after: exit %d", code)
	}

	ta = newTestApp(t, srv)
	ta.interactive, ta.in = true, strings.NewReader("n\n")
	if code := ta.exitCode("db", "failover", "orders"); code != exitError || f.called("POST /api/v1/databases/db1/failover") != 0 {
		t.Fatalf("failover answered no: exit %d", code)
	}
	ta = newTestApp(t, srv)
	ta.interactive, ta.in = true, strings.NewReader("y\n")
	if code := ta.exitCode("db", "failover", "orders"); code != exitOK || f.called("POST /api/v1/databases/db1/failover") != 1 {
		t.Fatalf("failover answered yes: exit %d", code)
	}
}

// TestJSONOnMutatingCommands: --json prints a JSON result on stdout for
// commands that change something, not a sentence.
func TestJSONOnMutatingCommands(t *testing.T) {
	f, srv := newFakeAPI(t)
	db := map[string]any{"id": "db1", "name": "orders", "plan": "small", "status": "ready", "allowList": []string{"1.2.3.4/32"}}
	for _, p := range []string{"POST /api/v1/databases/db1/sleep", "POST /api/v1/databases/db1/wake", "PUT /api/v1/databases/db1/standby",
		"PUT /api/v1/databases/db1/auto-sleep", "PUT /api/v1/databases/db1/disk", "PUT /api/v1/databases/db1/extensions/vector", "DELETE /api/v1/databases/db1"} {
		f.json(p, 202, nil)
	}
	f.json("PUT /api/v1/databases/db1/allow-list", 200, db)
	f.json("PUT /api/v1/databases/db1/read-replicas", 200, db)
	f.json("POST /api/v1/databases/db1/markers", 201, map[string]any{"id": 7})
	f.json("POST /api/v1/databases/db1/resize", 202, db)
	for _, args := range [][]string{
		{"db", "sleep", "orders"}, {"db", "wake", "orders"}, {"db", "standby", "orders", "on"}, {"db", "auto-sleep", "orders", "30"},
		{"db", "disk", "orders", "80"}, {"db", "extension", "orders", "vector", "on"}, {"db", "allow", "orders", "--add", "5.6.7.8"},
		{"db", "replicas", "orders", "1"}, {"db", "mark-deploy", "orders", "v1"}, {"db", "delete", "orders", "--yes"},
		{"db", "resize", "orders", "medium", "--yes"},
	} {
		ta := newTestApp(t, srv)
		if code := ta.exitCode(append(args, "--json")...); code != exitOK {
			t.Errorf("brctl %s: exit %d %s", strings.Join(args, " "), code, ta.errOut.String())
			continue
		}
		var v any
		if err := json.Unmarshal(ta.out.Bytes(), &v); err != nil || v == nil {
			t.Errorf("brctl %s --json: not JSON: %q", strings.Join(args, " "), ta.out.String())
		}
	}
}

// TestLogout: the saved token is revoked on the server, then forgotten;
// --local only forgets it; a failed revoke still forgets it and says so.
func TestLogout(t *testing.T) {
	var revoked []string
	status := http.StatusNoContent
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "DELETE" && r.URL.Path == "/api/v1/me/token" {
			revoked = append(revoked, r.Header.Get("Authorization"))
			w.WriteHeader(status)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	login := func() {
		if err := saveConfig(config{API: srv.URL, Token: "brt_saved", Team: "acme", MCP: &mcpLogin{URL: "u"}}); err != nil {
			t.Fatal(err)
		}
	}
	ta := newTestApp(t, srv)
	login()
	if code := ta.exitCode("logout"); code != exitOK || len(revoked) != 1 || revoked[0] != "Bearer brt_saved" {
		t.Fatalf("logout: exit %d, revoked %v, %s", code, revoked, ta.errOut.String())
	}
	if c := loadSaved(); c.Token != "" || c.Team != "" || c.MCP == nil {
		t.Fatalf("logout forgets the token (and keeps the MCP login): %+v", c)
	}
	login()
	ta = newTestApp(t, srv)
	if err := saveConfig(config{API: srv.URL, Token: "brt_saved"}); err != nil {
		t.Fatal(err)
	}
	if code := ta.exitCode("logout", "--local", "--json"); code != exitOK || len(revoked) != 1 || loadSaved().Token != "" {
		t.Fatalf("--local: exit %d, revoked %v", code, revoked)
	}
	if !strings.Contains(ta.out.String(), `"revoked": false`) {
		t.Fatalf("--json: %q", ta.out.String())
	}
	status = http.StatusBadGateway
	ta = newTestApp(t, srv)
	if err := saveConfig(config{API: srv.URL, Token: "brt_saved"}); err != nil {
		t.Fatal(err)
	}
	if code := ta.exitCode("logout"); code != exitServer || loadSaved().Token != "" || !strings.Contains(ta.errOut.String(), "Account → API tokens") {
		t.Fatalf("failed revoke: exit %d, %s", code, ta.errOut.String())
	}
	status = http.StatusUnauthorized
	ta = newTestApp(t, srv)
	if err := saveConfig(config{API: srv.URL, Token: "brt_saved"}); err != nil {
		t.Fatal(err)
	}
	if code := ta.exitCode("logout"); code != exitOK {
		t.Fatalf("an already revoked token logs out fine: exit %d", code)
	}
}

func TestLoginRefusesPlainHTTP(t *testing.T) {
	ta := newTestApp(t, nil)
	if code := ta.exitCode("login", "--api", "http://app.example.com", "--token", "brt_x"); code != exitUsage || !strings.Contains(ta.errOut.String(), "unencrypted") {
		t.Fatalf("exit %d %s", code, ta.errOut.String())
	}
	ta = newTestApp(t, nil)
	if code := ta.exitCode("login", "--token", "nope"); code != exitUsage {
		t.Fatalf("not a token: exit %d", code)
	}
}

// TestCompletion: the scripts cover every command, and bash and zsh parse them.
func TestCompletion(t *testing.T) {
	for _, sh := range []string{"bash", "zsh", "fish"} {
		ta := newTestApp(t, nil)
		if code := ta.exitCode("completion", sh); code != exitOK {
			t.Fatalf("%s: exit %d", sh, code)
		}
		script := ta.out.String()
		for _, w := range []string{"rotate-password", "restore-deleted", "uninvite", "__names db", "import-cancel"} {
			if !strings.Contains(script, w) {
				t.Errorf("%s completion lacks %q", sh, w)
			}
		}
		if path, err := exec.LookPath(sh); err == nil && sh != "fish" {
			f := t.TempDir() + "/c." + sh
			if err := os.WriteFile(f, []byte(script), 0o600); err != nil {
				t.Fatal(err)
			}
			if out, err := exec.Command(path, "-n", f).CombinedOutput(); err != nil {
				t.Errorf("%s -n: %v %s", sh, err, out)
			}
		}
	}
	ta := newTestApp(t, nil)
	if code := ta.exitCode("completion", "powershell"); code != exitUsage {
		t.Fatalf("unknown shell: exit %d", code)
	}
}
