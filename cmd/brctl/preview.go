package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const previewUsage = `  brctl db preview create NAME [KEY] [--pr N] [--repo OWNER/NAME] [--branch B] [--commit SHA]
                          [--plan dev] [--sleep-after 30] [--expires 7d] [--allow-runner] [--wait]
                                        create or get NAME's preview copy for a pull request (KEY, e.g. pr-142);
                                        in GitHub Actions the pull request is read from the event
  brctl db preview url NAME [KEY] [--pooled] [--wait]   print the preview's connection string
  brctl db preview delete NAME [KEY]    delete it (when the pull request closes); fine if it's gone already
  brctl db preview list NAME            NAME's previews
`

type preview struct {
	Key       string   `json:"key"`
	Database  database `json:"database"`
	PRNumber  *int     `json:"prNumber,omitempty"`
	Repo      string   `json:"repo,omitempty"`
	Branch    string   `json:"branch,omitempty"`
	Commit    string   `json:"commit,omitempty"`
	PRURL     string   `json:"prUrl,omitempty"`
	Created   bool     `json:"created"`
	Currency  string   `json:"currency"`
	CostMinor int64    `json:"costMinor"`
}

// prInfo is the pull request a preview is for: from flags, else from
// GitHub Actions' environment and event.
type prInfo struct {
	Number               int
	Repo, Branch, Commit string
}

func githubPR() prInfo {
	var p prInfo
	if os.Getenv("GITHUB_ACTIONS") != "true" {
		return p
	}
	p.Repo, p.Branch = os.Getenv("GITHUB_REPOSITORY"), os.Getenv("GITHUB_HEAD_REF")
	if b, err := os.ReadFile(os.Getenv("GITHUB_EVENT_PATH")); err == nil {
		var ev struct {
			Number      int `json:"number"`
			PullRequest struct {
				Number int `json:"number"`
				Head   struct {
					Ref string `json:"ref"`
					SHA string `json:"sha"`
				} `json:"head"`
			} `json:"pull_request"`
		}
		if json.Unmarshal(b, &ev) == nil {
			p.Number, p.Commit = ev.PullRequest.Number, ev.PullRequest.Head.SHA
			if p.Number == 0 {
				p.Number = ev.Number
			}
			if p.Branch == "" {
				p.Branch = ev.PullRequest.Head.Ref
			}
		}
	}
	// refs/pull/142/merge, when there's no event file.
	if m := regexp.MustCompile(`^refs/pull/(\d+)/`).FindStringSubmatch(os.Getenv("GITHUB_REF")); p.Number == 0 && m != nil {
		p.Number, _ = strconv.Atoi(m[1])
	}
	if p.Commit == "" {
		p.Commit = os.Getenv("GITHUB_SHA")
	}
	return p
}

func (a *app) preview(args []string) error {
	if len(args) == 0 {
		return usageErr("usage:\n%s", previewUsage)
	}
	sub, args := args[0], args[1:]
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return usageErr("brctl db preview %s needs the database to preview (the original)", sub)
	}
	src, err := a.find(args[0])
	if err != nil {
		return err
	}
	args = args[1:]
	key := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		key, args = args[0], args[1:]
	}
	base := "/api/v1/databases/" + src.ID + "/previews"

	fs := newFlags("preview " + sub)
	pr := fs.Int("pr", 0, "pull request number (the key defaults to pr-N)")
	repo := fs.String("repo", "", "repository, owner/name")
	branch := fs.String("branch", "", "the pull request's branch")
	commit := fs.String("commit", "", "the commit being previewed")
	plan := fs.String("plan", "", "plan for a new preview (default dev)")
	sleepAfter := fs.Int("sleep-after", -1, "sleep after this many idle minutes (default 30; 0: never)")
	expires := fs.String("expires", "", "delete it by itself this long after the latest push, e.g. 3d (default 7d)")
	allowRunner := fs.Bool("allow-runner", false, "let this machine (the CI runner) connect, besides the original's allow-list")
	wait := fs.Bool("wait", false, "wait until it's ready, then print the connection string")
	pooled := fs.Bool("pooled", false, "the pooled connection string")
	if err := fs.Parse(args); err != nil {
		return err
	}
	gh := githubPR()
	if *pr == 0 {
		*pr = gh.Number
	}
	if key == "" && sub != "list" && sub != "ls" {
		if *pr == 0 {
			return usageErr("give a key (e.g. pr-142) or --pr N; in GitHub Actions run it on a pull_request event")
		}
		key = "pr-" + strconv.Itoa(*pr)
	}
	path := base + "/" + url.PathEscape(key)

	switch sub {
	case "create", "up":
		body := map[string]any{}
		set := func(k, v, fallback string) {
			if v == "" {
				v = fallback
			}
			if v != "" {
				body[k] = v
			}
		}
		set("repo", *repo, gh.Repo)
		set("branch", *branch, gh.Branch)
		set("commit", *commit, gh.Commit)
		set("plan", *plan, "")
		if *pr > 0 {
			body["prNumber"] = *pr
		}
		if *sleepAfter >= 0 {
			body["sleepAfterMinutes"] = *sleepAfter
		}
		if *expires != "" {
			h, err := parseHours(*expires)
			if err != nil {
				return err
			}
			body["expiresInHours"] = h
		}
		if *allowRunner {
			body["allowCaller"] = true
		}
		var p preview
		if err := a.c.do("PUT", path, body, &p); err != nil {
			return err
		}
		if *wait {
			return a.waitPreview(path, p, *pooled)
		}
		if a.json {
			return a.printJSON(p)
		}
		if p.Created {
			fmt.Fprintf(a.out, "Copying %s to %s for %s (a fresh backup first, then a restore; a few minutes)%s\n", src.Name, p.Database.Name, key, expiryNote(p.Database))
		} else {
			fmt.Fprintf(a.out, "%s is %s's preview for %s; using it%s\n", p.Database.Name, src.Name, key, expiryNote(p.Database))
		}
		return nil
	case "url", "uri":
		var p preview
		if err := a.c.do("GET", path, nil, &p); err != nil {
			return err
		}
		if *wait {
			return a.waitPreview(path, p, *pooled)
		}
		return a.printPreviewURL(path, p, *pooled)
	case "delete", "down", "rm":
		// No confirmation: CI runs this when a pull request closes, and the
		// copy stays restorable from Recently deleted for 30 days.
		var p preview
		err := a.c.do("DELETE", path, nil, &p)
		var ae *apiError
		if errors.As(err, &ae) && ae.Status == 404 {
			return a.done(map[string]any{"key": key, "deleted": false}, "%s has no preview %s; nothing to delete", src.Name, key)
		}
		if err != nil {
			return err
		}
		if a.json {
			return a.printJSON(p)
		}
		fmt.Fprintf(a.out, "Deleting %s (restorable from Recently deleted for 30 days)\n", p.Database.Name)
		return nil
	case "list", "ls":
		var out struct {
			Previews []preview `json:"previews"`
			Limit    int       `json:"limit"`
		}
		if err := a.c.do("GET", base, nil, &out); err != nil {
			return err
		}
		if a.json {
			return a.printJSON(out.Previews)
		}
		w := a.table("KEY", "NAME", "STATUS", "PULL REQUEST", "EXPIRES")
		for _, p := range out.Previews {
			exp := "never"
			if p.Database.ExpiresAt != nil {
				exp = *p.Database.ExpiresAt
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", p.Key, p.Database.Name, status(p.Database), orDash(p.PRURL), exp)
		}
		return w.Flush()
	}
	return usageErr("unknown preview command %q: create, url, delete or list", sub)
}

// waitPreview polls the preview through its source (a token limited to the
// source can't read the preview itself), then prints its connection string.
func (a *app) waitPreview(path string, p preview, pooled bool) error {
	fmt.Fprintf(a.errw(), "Waiting for %s", p.Database.Name)
	deadline := time.Now().Add(20 * time.Minute)
	for p.Database.Status != "ready" && p.Database.Status != "sleeping" {
		switch {
		case p.Database.Status == "failed":
			return fmt.Errorf("%s didn't start: %s", p.Database.Name, p.Database.Message)
		case p.Database.Status == "deleting" || p.Database.Status == "deleted":
			return fmt.Errorf("%s is being deleted", p.Database.Name)
		case time.Now().After(deadline):
			return fmt.Errorf("%s isn't ready after 20 minutes; check brctl db preview list", p.Database.Name)
		}
		time.Sleep(5 * time.Second)
		fmt.Fprint(a.errw(), ".")
		created := p.Created
		if err := a.c.do("GET", path, nil, &p); err != nil {
			return err
		}
		p.Created = created
	}
	fmt.Fprintln(a.errw(), " ready")
	return a.printPreviewURL(path, p, pooled)
}

func (a *app) printPreviewURL(path string, p preview, pooled bool) error {
	var c credentials
	if err := a.c.do("GET", path+"/credentials", nil, &c); err != nil {
		return err
	}
	uri := c.URI
	if pooled {
		if c.PooledURI == "" {
			return fmt.Errorf("%s has no connection pooler; turn pooling on or leave out --pooled", p.Database.Name)
		}
		uri = c.PooledURI
	}
	if a.json {
		return a.printJSON(map[string]any{"preview": p, "uri": uri})
	}
	fmt.Fprintln(a.out, uri)
	return nil
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
