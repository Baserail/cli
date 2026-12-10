package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
)

// brctl mcp: Baserail's MCP server for clients that start a local process
// (stdio) rather than connect to a URL. It passes each message to the hosted
// server, so there's one implementation. brctl mcp login signs in through
// the browser (OAuth with PKCE, as brctl's built-in client): you choose
// there what it may do and which database. BASERAIL_MCP_TOKEN, an MCP token
// from Account → API tokens, works instead.

const mcpUsage = `  brctl mcp login [--scope "view monitor query"] [--no-browser]   connect brctl for AI clients, in the browser
  brctl mcp                             serve MCP over stdio, e.g. in Claude Desktop's or Cursor's settings:
                                        {"command": "brctl", "args": ["mcp"]}
  brctl mcp logout                      disconnect (revokes the token)
`

// mcpLogin is what brctl mcp login saves.
type mcpLogin struct {
	URL     string    `json:"url"` // the MCP server
	Access  string    `json:"access"`
	Refresh string    `json:"refresh"`
	Expires time.Time `json:"expires"`
}

func (a *app) mcp(args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "login":
			return a.mcpLogin(args[1:])
		case "logout":
			return a.mcpLogout()
		case "help", "-h", "--help":
			fmt.Fprint(a.out, mcpUsage)
			return nil
		}
		return &cliError{Code: exitUsage, Msg: fmt.Sprintf("unknown mcp command %q", args[0]), Hint: "brctl mcp --help lists the mcp commands"}
	}
	return a.mcpServe(os.Stdin, a.out)
}

func randomString() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// mcpURL asks the API where its MCP server is (its protected resource
// metadata), falling back to the usual address.
func (a *app) mcpURL() string {
	resp, err := a.c.http.Get(a.c.cfg.API + "/api/oauth/protected-resource")
	if err == nil {
		defer resp.Body.Close()
		var m struct {
			Resource string `json:"resource"`
		}
		if json.NewDecoder(resp.Body).Decode(&m) == nil && m.Resource != "" {
			return m.Resource
		}
	}
	return a.c.cfg.API + "/api/mcp"
}

func (a *app) mcpLogin(args []string) error {
	fs := newFlags("mcp login")
	scope := fs.String("scope", "view monitor query", "what to ask for; you can change it in the browser")
	noBrowser := fs.Bool("no-browser", false, "print the address instead of opening a browser (over SSH, say)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer ln.Close()
	redirect := fmt.Sprintf("http://127.0.0.1:%d/callback", ln.Addr().(*net.TCPAddr).Port)
	verifier, state := randomString(), randomString()
	sum := sha256.Sum256([]byte(verifier))
	resource := a.mcpURL()
	q := url.Values{
		"client_id": {"brctl"}, "redirect_uri": {redirect}, "response_type": {"code"}, "state": {state},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"},
		"scope": {*scope}, "resource": {resource},
	}
	authURL := a.c.cfg.API + "/oauth/authorize?" + q.Encode()

	type result struct {
		code string
		err  error
	}
	got := make(chan result, 1)
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/callback" {
			http.NotFound(w, r)
			return
		}
		v := r.URL.Query()
		switch {
		case v.Get("state") != state:
			got <- result{err: errors.New("the answer didn't match this sign-in; run brctl mcp login again")}
		case v.Get("error") != "":
			got <- result{err: fmt.Errorf("not connected: %s", v.Get("error_description"))}
		default:
			got <- result{code: v.Get("code")}
		}
		fmt.Fprintln(w, "Done: you can close this tab and go back to the terminal.")
	})}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	if *noBrowser {
		fmt.Fprintf(a.errw(), "Open this in a browser signed in to Baserail, on this machine:\n\n  %s\n\n", authURL)
	} else {
		fmt.Fprintf(a.errw(), "Opening your browser to connect brctl. If it doesn't open, visit:\n\n  %s\n\n", authURL)
		openBrowser(authURL)
	}
	var res result
	select {
	case res = <-got:
	case <-time.After(10 * time.Minute):
		return errors.New("no answer from the browser within 10 minutes")
	}
	if res.err != nil {
		return res.err
	}
	tok, err := a.tokenRequest(url.Values{"grant_type": {"authorization_code"}, "code": {res.code}, "client_id": {"brctl"},
		"redirect_uri": {redirect}, "code_verifier": {verifier}, "resource": {resource}})
	if err != nil {
		return err
	}
	tok.URL = resource
	cfg := loadSaved()
	cfg.MCP = tok
	if err := saveConfig(cfg); err != nil {
		return err
	}
	fmt.Fprintf(a.out, "Connected. Point your AI client at brctl:\n\n  {\"command\": \"brctl\", \"args\": [\"mcp\"]}\n\nIt's listed under Account → API tokens, where you can disconnect it.\n")
	return nil
}

// loadSaved is the config file without the environment's overrides.
func loadSaved() config {
	var c config
	if b, err := os.ReadFile(configPath()); err == nil {
		_ = json.Unmarshal(b, &c)
	}
	return c
}

func openBrowser(u string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", u)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", u)
	default:
		cmd = exec.Command("xdg-open", u)
	}
	_ = cmd.Start()
}

func (a *app) tokenRequest(form url.Values) (*mcpLogin, error) {
	resp, err := a.c.http.PostForm(a.c.cfg.API+"/api/oauth/token", form)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var t struct {
		Access    string `json:"access_token"`
		Refresh   string `json:"refresh_token"`
		ExpiresIn int    `json:"expires_in"`
		Error     string `json:"error"`
		Desc      string `json:"error_description"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&t); err != nil {
		return nil, fmt.Errorf("token: %s", resp.Status)
	}
	if t.Error != "" {
		return nil, fmt.Errorf("%s: %s", t.Error, t.Desc)
	}
	return &mcpLogin{Access: t.Access, Refresh: t.Refresh, Expires: time.Now().Add(time.Duration(t.ExpiresIn) * time.Second)}, nil
}

func (a *app) mcpLogout() error {
	cfg := loadSaved()
	if cfg.MCP == nil {
		return a.done(map[string]any{"connected": false}, "Not connected.")
	}
	_, _ = a.c.http.PostForm(a.c.cfg.API+"/api/oauth/revoke", url.Values{"token": {cfg.MCP.Refresh}})
	cfg.MCP = nil
	if err := saveConfig(cfg); err != nil {
		return err
	}
	return a.done(map[string]any{"connected": false, "revoked": true}, "Disconnected.")
}

// mcpSession holds the token while serving, renewing it when it lapses.
type mcpSession struct {
	a     *app
	mu    sync.Mutex
	login *mcpLogin
	fixed string // BASERAIL_MCP_TOKEN: used as is
}

func (s *mcpSession) token(force bool) (string, error) {
	if s.fixed != "" {
		return s.fixed, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !force && time.Until(s.login.Expires) > time.Minute {
		return s.login.Access, nil
	}
	tok, err := s.a.tokenRequest(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {s.login.Refresh}, "client_id": {"brctl"}})
	if err != nil {
		return "", fmt.Errorf("couldn't renew the connection (%w): run brctl mcp login", err)
	}
	tok.URL = s.login.URL
	s.login = tok
	cfg := loadSaved()
	cfg.MCP = tok
	_ = saveConfig(cfg)
	return tok.Access, nil
}

// mcpServe passes each line of in (a JSON-RPC message) to the hosted MCP
// server and writes its answers to out, one per line.
func (a *app) mcpServe(in io.Reader, out io.Writer) error {
	s := &mcpSession{a: a, fixed: os.Getenv("BASERAIL_MCP_TOKEN")}
	target := ""
	if s.fixed == "" {
		saved := loadSaved()
		if saved.MCP == nil {
			return &cliError{Code: exitAuth, Msg: "not connected", Hint: "run brctl mcp login, or set BASERAIL_MCP_TOKEN to an MCP token from Account → API tokens"}
		}
		s.login, target = saved.MCP, saved.MCP.URL
	}
	if target == "" {
		target = a.mcpURL()
	}
	httpc := &http.Client{Timeout: 2 * time.Minute}
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 0, 64<<10), 4<<20)
	w := bufio.NewWriter(out)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		answer := mcpForward(httpc, s, target, line)
		if answer != nil {
			w.Write(bytes.TrimSpace(answer))
			w.WriteByte('\n')
			w.Flush()
		}
	}
	return sc.Err()
}

// mcpForward sends one message, renewing the token once if it's refused.
// A failure becomes a JSON-RPC error for a request, and nothing for a
// notification.
func mcpForward(httpc *http.Client, s *mcpSession, target string, msg []byte) []byte {
	var id struct {
		ID json.RawMessage `json:"id"`
	}
	_ = json.Unmarshal(msg, &id)
	fail := func(err error) []byte {
		fmt.Fprintln(os.Stderr, "brctl mcp:", err)
		if len(id.ID) == 0 {
			return nil
		}
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id.ID, "error": map[string]any{"code": -32000, "message": err.Error()}})
		return b
	}
	for attempt := 0; attempt < 2; attempt++ {
		tok, err := s.token(attempt > 0)
		if err != nil {
			return fail(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(msg))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("User-Agent", "brctl/"+version)
		resp, err := httpc.Do(req)
		if err != nil {
			cancel()
			return fail(err)
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		resp.Body.Close()
		cancel()
		switch {
		case resp.StatusCode == http.StatusUnauthorized && attempt == 0 && s.fixed == "":
			continue // the token lapsed: renew and try once more
		case resp.StatusCode == http.StatusAccepted:
			return nil
		case resp.StatusCode != http.StatusOK:
			return fail(fmt.Errorf("the MCP server answered %s: %s", resp.Status, strings.TrimSpace(string(body))))
		}
		return body
	}
	return fail(errors.New("the MCP server refused the token: run brctl mcp login"))
}
