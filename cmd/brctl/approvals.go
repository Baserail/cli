package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

// Pending actions: changes an AI client asked for, waiting for a person
// to approve them in the console. Listing and showing them works with any
// token that can see the team; approving or rejecting is done in the
// console signed in (API tokens cannot approve — the API refuses, and
// brctl surfaces that refusal with its usual hint).

type pendingAction struct {
	ID           string          `json:"id"`
	Tool         string          `json:"tool"`
	Summary      string          `json:"summary"`
	Target       string          `json:"target"`
	Team         string          `json:"team"`
	DatabaseID   string          `json:"databaseId"`
	Method       string          `json:"method"`
	Path         string          `json:"path"`
	Body         json.RawMessage `json:"body"`
	Status       string          `json:"status"`
	CreatedAt    string          `json:"createdAt"`
	ExpiresAt    string          `json:"expiresAt"`
	DecidedAt    *string         `json:"decidedAt"`
	ResultStatus int             `json:"resultStatus"`
	Result       string          `json:"result"`
	AgentName    string          `json:"agentName"`
	TokenName    string          `json:"tokenName"`
	TokenOwner   string          `json:"tokenOwner"`
	Link         string          `json:"link"`
}

func (a *app) approvals(args []string) error {
	sub := "list"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	switch sub {
	case "list", "ls":
		slug, err := a.teamSlug()
		if err != nil {
			return err
		}
		var out struct {
			Actions []pendingAction `json:"actions"`
		}
		if err := a.c.do("GET", "/api/v1/teams/"+url.PathEscape(slug)+"/pending-actions", nil, &out); err != nil {
			return err
		}
		if a.json {
			return a.printJSON(out.Actions)
		}
		w := a.table("ID", "TOOL", "TARGET", "STATUS", "CREATED", "EXPIRES")
		for _, p := range out.Actions {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", p.ID, p.Tool, p.Target, p.Status, strings.SplitN(p.CreatedAt, "T", 2)[0], strings.SplitN(p.ExpiresAt, "T", 2)[0])
		}
		return w.Flush()
	case "show", "get":
		if len(args) == 0 || strings.HasPrefix(args[0], "-") {
			return usageErr("usage: brctl approvals show ACTION-ID")
		}
		var p pendingAction
		if err := a.c.do("GET", "/api/v1/pending-actions/"+args[0], nil, &p); err != nil {
			return err
		}
		if a.json {
			return a.printJSON(p)
		}
		fmt.Fprintf(a.out, "%s\n  tool      %s\n  summary   %s\n  target    %s\n  status    %s\n  created   %s\n  expires   %s\n  request   %s %s\n", p.ID, p.Tool, p.Summary, p.Target, p.Status, p.CreatedAt, p.ExpiresAt, p.Method, p.Path)
		if len(p.Body) > 0 {
			fmt.Fprintf(a.out, "  body      %s\n", string(p.Body))
		}
		if p.Link != "" {
			fmt.Fprintf(a.out, "  console   %s\n", p.Link)
		}
		return nil
	case "approve", "reject":
		if len(args) == 0 || strings.HasPrefix(args[0], "-") {
			return usageErr("usage: brctl approvals %s ACTION-ID", sub)
		}
		var p pendingAction
		if err := a.c.do("POST", "/api/v1/pending-actions/"+args[0]+"/"+sub, nil, &p); err != nil {
			return err
		}
		return a.done(p, "Pending action %s is now %s", p.ID, p.Status)
	}
	return usageErr("unknown approvals command %q: list, show, approve or reject", sub)
}
