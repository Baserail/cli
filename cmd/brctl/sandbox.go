package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Instant sandboxes: no account needed. brctl keeps each sandbox's token in
// sandboxes.json next to its config (it's the only key to the sandbox).

const sandboxUsage = `  brctl sandbox                         a Postgres database now, no account: prints its connection string (lasts 72 hours, 100 MB)
  brctl sandbox list                    the sandboxes this computer made
  brctl sandbox url ID|NAME             print one's connection string again
  brctl sandbox delete ID|NAME          delete one now (asks first)
  brctl sandbox keep ID|NAME NEW-NAME --allow IP[,IP...] [--plan dev|small]   move it into a database of your own (logged in)
`

type heldSandbox struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Token     string `json:"token"`
	ExpiresAt string `json:"expiresAt"`
	API       string `json:"api"`
}

type sandboxInfo struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Status    string `json:"status"`
	URI       string `json:"uri"`
	SizeBytes int64  `json:"sizeBytes"`
	ExpiresAt string `json:"expiresAt"`
	Token     string `json:"token,omitempty"`
	ClaimURL  string `json:"claimUrl,omitempty"`
}

func sandboxesPath() string { return filepath.Join(filepath.Dir(configPath()), "sandboxes.json") }

func loadHeld() []heldSandbox {
	var out []heldSandbox
	if b, err := os.ReadFile(sandboxesPath()); err == nil {
		_ = json.Unmarshal(b, &out)
	}
	return out
}

func saveHeld(h []heldSandbox) error {
	if err := os.MkdirAll(filepath.Dir(sandboxesPath()), 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(h, "", "  ")
	return os.WriteFile(sandboxesPath(), b, 0o600)
}

// findHeld picks a sandbox this computer made, by id or name (this API's).
func (a *app) findHeld(key string) (heldSandbox, error) {
	for _, h := range loadHeld() {
		if (h.ID == key || h.Name == key) && h.API == a.c.cfg.API {
			return h, nil
		}
	}
	return heldSandbox{}, notFoundErr("brctl sandbox list shows the sandboxes made here", "no sandbox %q made from this computer", key)
}

func forgetHeld(id string) {
	var keep []heldSandbox
	for _, h := range loadHeld() {
		if h.ID != id {
			keep = append(keep, h)
		}
	}
	_ = saveHeld(keep)
}

func (a *app) sandbox(args []string) error {
	sub := "create"
	if len(args) > 0 {
		sub, args = args[0], args[1:]
	}
	switch sub {
	case "create", "new":
		var s sandboxInfo
		if err := a.c.send("POST", "/api/v1/sandboxes", map[string]any{}, &s, nil); err != nil {
			return err
		}
		held := append(loadHeld(), heldSandbox{ID: s.ID, Name: s.Name, Token: s.Token, ExpiresAt: s.ExpiresAt, API: a.c.cfg.API})
		if err := saveHeld(held); err != nil {
			fmt.Fprintln(a.errw(), "warning: couldn't save the sandbox's token:", err)
		}
		if a.json {
			return a.printJSON(s)
		}
		fmt.Fprintln(a.out, s.URI)
		fmt.Fprintf(a.errw(), "Sandbox %s: lasts until %s, holds 100 MB. Keep it: brctl sandbox keep %s NEW-NAME --allow IP, or open %s\n", s.Name, s.ExpiresAt, s.Name, s.ClaimURL)
		return nil
	case "list", "ls":
		held := loadHeld()
		var live []sandboxInfo
		w := a.table("NAME", "STATUS", "SIZE", "EXPIRES")
		for _, h := range held {
			if h.API != a.c.cfg.API {
				continue
			}
			var s sandboxInfo
			if err := a.c.send("GET", "/api/v1/sandboxes/"+h.ID, nil, &s, map[string]string{"Sandbox-Token": h.Token}); err != nil {
				var ae *apiError
				if errors.As(err, &ae) && ae.Status == 404 {
					forgetHeld(h.ID) // expired or deleted
					continue
				}
				return err
			}
			live = append(live, s)
			exp := s.ExpiresAt
			if t, err := time.Parse(time.RFC3339, s.ExpiresAt); err == nil {
				d := time.Until(t).Truncate(time.Minute)
				exp = fmt.Sprintf("%dh%02dm left", int(d.Hours()), int(d.Minutes())%60)
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", s.Name, s.Status, humanBytes(s.SizeBytes), exp)
		}
		if a.json {
			return a.printJSON(live)
		}
		return w.Flush()
	case "help":
		fmt.Fprint(a.out, sandboxUsage)
		return nil
	}
	if len(args) == 0 {
		return usageErr("brctl sandbox %s needs a sandbox's name or id", sub)
	}
	h, err := a.findHeld(args[0])
	if err != nil {
		return err
	}
	tok := map[string]string{"Sandbox-Token": h.Token}
	switch sub {
	case "url", "uri", "show":
		var s sandboxInfo
		if err := a.c.send("GET", "/api/v1/sandboxes/"+h.ID, nil, &s, tok); err != nil {
			return err
		}
		if a.json {
			return a.printJSON(s)
		}
		fmt.Fprintln(a.out, s.URI)
		return nil
	case "delete", "rm":
		if err := a.confirm(args[1:], "This deletes the sandbox "+h.Name+" and its data now", ""); err != nil {
			return err
		}
		if err := a.c.send("DELETE", "/api/v1/sandboxes/"+h.ID, nil, nil, tok); err != nil {
			return err
		}
		forgetHeld(h.ID)
		return a.done(map[string]any{"sandbox": h.Name, "id": h.ID, "deleted": true}, "Deleted %s", h.Name)
	case "keep", "claim":
		rest := args[1:]
		if len(rest) == 0 || rest[0] == "" || rest[0][0] == '-' {
			return usageErr("usage: brctl sandbox keep ID|NAME NEW-NAME --allow IP[,IP...] [--plan dev|small]")
		}
		newName, flags := rest[0], rest[1:]
		plan, allow := "dev", ""
		for i := 0; i < len(flags); i++ {
			switch flags[i] {
			case "--plan":
				if i+1 < len(flags) {
					plan, i = flags[i+1], i+1
				}
			case "--allow":
				if i+1 < len(flags) {
					allow, i = flags[i+1], i+1
				}
			}
		}
		if allow == "" {
			return usageErr("--allow is required: the IPs that may connect to the new database")
		}
		slug, err := a.teamSlug()
		if err != nil {
			return err
		}
		var d database
		body := map[string]any{"token": h.Token, "name": newName, "plan": plan, "allowList": splitComma(allow)}
		if err := a.c.do("POST", "/api/v1/teams/"+slug+"/sandboxes/"+h.ID+"/claim", body, &d); err != nil {
			return err
		}
		if a.json {
			return a.printJSON(d)
		}
		fmt.Fprintf(a.out, "Moving %s into %s: copied, kept in sync, then you switch over (brctl db show %s). The sandbox goes once that's done.\n", h.Name, d.Name, d.Name)
		return nil
	}
	return &cliError{Code: exitUsage, Msg: fmt.Sprintf("unknown command: brctl sandbox %s", sub), Hint: "brctl sandbox --help lists the sandbox commands"}
}

func splitComma(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}
