package main

import (
	"fmt"
	"os"
	"strings"
	"time"
)

// Schema and data changes, tried on a copy first: the API restores a copy
// from the latest backup, runs the SQL there, and only then waits for a
// person to approve applying it to the real database.

type proposalLock struct {
	Relation string `json:"relation"`
	Mode     string `json:"mode"`
}

type proposalPlan struct {
	Query      string  `json:"query"`
	Before     float64 `json:"before"`
	After      float64 `json:"after"`
	BeforeNode string  `json:"beforeNode"`
	AfterNode  string  `json:"afterNode"`
}

type proposalTrial struct {
	MS    float64        `json:"ms"`
	Error string         `json:"error"`
	Locks []proposalLock `json:"locks"`
	Plans []proposalPlan `json:"plans"`
}

type proposal struct {
	ID          string         `json:"id"`
	DatabaseID  string         `json:"databaseId"`
	Title       string         `json:"title"`
	SQL         string         `json:"sql"`
	Status      string         `json:"status"`
	ProposedVia string         `json:"proposedVia"`
	CreatedAt   string         `json:"createdAt"`
	DecidedAt   *string        `json:"decidedAt"`
	AppliedAt   *string        `json:"appliedAt"`
	ApplyError  *string        `json:"applyError"`
	ApplyMs     *float64       `json:"applyMs"`
	Concurrent  bool           `json:"concurrent"`
	CopyAsOf    *string        `json:"copyAsOf"`
	Trial       *proposalTrial `json:"trial"`
}

func (a *app) printProposal(p proposal) error {
	if a.json {
		return a.printJSON(p)
	}
	fmt.Fprintf(a.out, "%s\n  status     %s\n  title      %s\n  created    %s\n", p.ID, p.Status, p.Title, p.CreatedAt)
	if p.DecidedAt != nil && *p.DecidedAt != "" {
		fmt.Fprintf(a.out, "  decided    %s\n", *p.DecidedAt)
	}
	if p.AppliedAt != nil && *p.AppliedAt != "" {
		fmt.Fprintf(a.out, "  applied    %s\n", *p.AppliedAt)
	}
	if p.ApplyError != nil && *p.ApplyError != "" {
		fmt.Fprintf(a.out, "  apply error %s\n", *p.ApplyError)
	}
	if p.Trial != nil {
		fmt.Fprintf(a.out, "  trial      %.1fms on a copy as of %s\n", p.Trial.MS, strOr(p.CopyAsOf, "-"))
		if p.Trial.Error != "" {
			fmt.Fprintf(a.out, "  trial error %s\n", p.Trial.Error)
		}
		if len(p.Trial.Locks) > 0 {
			fmt.Fprintf(a.out, "  locks      %d (see --json for detail)\n", len(p.Trial.Locks))
		}
	}
	fmt.Fprintf(a.out, "\n%s\n", p.SQL)
	return nil
}

func strOr(s *string, fallback string) string {
	if s == nil || *s == "" {
		return fallback
	}
	return *s
}

func (a *app) dbPropose(d database, id string, rest []string) error {
	vals, bools, pos, err := splitFlags(rest,
		map[string]bool{"file": true, "title": true},
		map[string]bool{"wait": true})
	if err != nil {
		return err
	}
	sqlText := ""
	if vals["file"] != "" {
		b, err := os.ReadFile(vals["file"])
		if err != nil {
			return err
		}
		sqlText = strings.TrimSpace(string(b))
	} else {
		sqlText = strings.TrimSpace(strings.Join(pos, " "))
	}
	if sqlText == "" {
		return usageErr("usage: brctl db propose NAME \"SQL\" [--title TITLE] [--file FILE] [--wait]")
	}
	title := vals["title"]
	if title == "" {
		first, _, _ := strings.Cut(sqlText, "\n")
		first = strings.TrimSpace(first)
		if len(first) > 80 {
			first = first[:80]
		}
		title = first
	}
	var p proposal
	if err := a.c.do("POST", id+"/proposals", map[string]string{"title": title, "sql": sqlText}, &p); err != nil {
		return err
	}
	if bools["wait"] && (p.Status == "queued" || p.Status == "trying") {
		var err error
		p, err = a.waitProposal(id, p)
		if err != nil {
			return err
		}
	}
	if a.json {
		return a.printJSON(p)
	}
	switch p.Status {
	case "tried":
		return a.done(p, "Tried on a copy OK (%s, %.1fms). Approve it with: brctl db approve-proposal %s %s", p.ID, trialMS(p), d.Name, p.ID)
	case "failed":
		return fmt.Errorf("the change failed on a copy: %s", trialError(p))
	case "applied":
		return a.done(p, "Applied to %s (%s)", d.Name, p.ID)
	default:
		return a.done(p, "Proposed %s on %s (status %s; making the copy takes a few minutes)", p.ID, d.Name, p.Status)
	}
}

func trialMS(p proposal) float64 {
	if p.Trial == nil {
		return 0
	}
	return p.Trial.MS
}

func trialError(p proposal) string {
	if p.Trial == nil || p.Trial.Error == "" {
		return "see brctl db proposal " + p.DatabaseID + " " + p.ID
	}
	return p.Trial.Error
}

func (a *app) waitProposal(id string, p proposal) (proposal, error) {
	fmt.Fprintf(a.errw(), "Waiting for the trial on a copy")
	deadline := time.Now().Add(20 * time.Minute)
	for p.Status == "queued" || p.Status == "trying" {
		if time.Now().After(deadline) {
			return p, fmt.Errorf("still %s after 20 minutes; check brctl db proposal (by name) %s later", p.Status, p.ID)
		}
		time.Sleep(5 * time.Second)
		fmt.Fprint(a.errw(), ".")
		if err := a.c.do("GET", id+"/proposals/"+p.ID, nil, &p); err != nil {
			return p, err
		}
	}
	fmt.Fprintln(a.errw(), " done")
	return p, nil
}

func (a *app) dbProposals(d database, id string, rest []string) error {
	var out struct {
		Proposals []proposal `json:"proposals"`
	}
	if err := a.c.do("GET", id+"/proposals", nil, &out); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(out.Proposals)
	}
	w := a.table("ID", "STATUS", "TITLE", "CREATED")
	for _, p := range out.Proposals {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", p.ID, p.Status, p.Title, strings.SplitN(p.CreatedAt, "T", 2)[0])
	}
	return w.Flush()
}

func (a *app) dbProposal(d database, id string, rest []string) error {
	if len(rest) == 0 || strings.HasPrefix(rest[0], "-") {
		return usageErr("usage: brctl db proposal NAME PROPOSAL-ID")
	}
	var p proposal
	if err := a.c.do("GET", id+"/proposals/"+rest[0], nil, &p); err != nil {
		return err
	}
	return a.printProposal(p)
}

func (a *app) dbProposalApproveReject(d database, id string, rest []string, approve bool) error {
	verb, action := "reject", "reject"
	if approve {
		verb, action = "approve", "approve"
	}
	if len(rest) == 0 || strings.HasPrefix(rest[0], "-") {
		return usageErr("usage: brctl db %s-proposal NAME PROPOSAL-ID %s", verb, verb)
	}
	pid := rest[0]
	what := "Reject this proposed change on " + d.Name + "?"
	if approve {
		what = "Apply this tried change to " + d.Name + " for real?"
	}
	if err := a.confirm(rest, what, ""); err != nil {
		return err
	}
	var p proposal
	if err := a.c.do("POST", id+"/proposals/"+pid+"/"+action, nil, &p); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(p)
	}
	switch {
	case approve && p.Status == "applied":
		return a.done(p, "Applied to %s (%s)", d.Name, p.ID)
	case !approve && p.Status == "rejected":
		return a.done(p, "Rejected proposal %s on %s", p.ID, d.Name)
	default:
		return a.done(p, "Proposal %s on %s is now %s", p.ID, d.Name, p.Status)
	}
}

// ---- restore proofs (restore drills) ----

type restoreProofChecks struct {
	Databases       int  `json:"databases"`
	DatabasesWanted int  `json:"databasesExpected"`
	Tables          int  `json:"tables"`
	TablesWanted    int  `json:"tablesExpected"`
	TablesCounted   int  `json:"tablesCounted"`
	RowsCompared    int  `json:"rowsCompared"`
	Canary          bool `json:"canary"`
	Problems        int  `json:"problems"`
}

type restoreProof struct {
	ID             string              `json:"id"`
	Status         string              `json:"status"`
	Manual         bool                `json:"manual"`
	Region         string              `json:"region"`
	BackupID       string              `json:"backupId"`
	BackupAt       string              `json:"backupAt"`
	RecoveredTo    string              `json:"recoveredTo"`
	CreatedAt      string              `json:"createdAt"`
	StartedAt      *string             `json:"startedAt"`
	FinishedAt     *string             `json:"finishedAt"`
	RestoreSeconds *float64            `json:"restoreSeconds"`
	Tables         *int                `json:"tables"`
	SizeBytes      int64               `json:"sizeBytes"`
	Message        string              `json:"message"`
	Checks         *restoreProofChecks `json:"checks"`
	Skipped        bool                `json:"skipped"`
}

func (a *app) dbRestoreProofs(d database, id string, rest []string) error {
	var out struct {
		Proofs []restoreProof `json:"proofs"`
	}
	if err := a.c.do("GET", id+"/restore-proofs", nil, &out); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(out.Proofs)
	}
	w := a.table("STATUS", "BACKUP", "RESTORE", "TABLES", "ROWS", "PROBLEMS", "WHEN")
	for _, p := range out.Proofs {
		secs, tables, rows, problems := "-", "-", "-", "-"
		if p.RestoreSeconds != nil {
			secs = fmt.Sprintf("%.0fs", *p.RestoreSeconds)
		}
		if p.Tables != nil {
			tables = fmt.Sprintf("%d", *p.Tables)
		}
		if p.Checks != nil {
			rows = fmt.Sprintf("%d", p.Checks.RowsCompared)
			problems = fmt.Sprintf("%d", p.Checks.Problems)
		}
		when := p.CreatedAt
		if p.FinishedAt != nil {
			when = *p.FinishedAt
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", p.Status, p.BackupID, secs, tables, rows, problems, strings.SplitN(when, "T", 2)[0])
	}
	return w.Flush()
}

func (a *app) dbTestRestore(d database, id string, rest []string) error {
	var p restoreProof
	if err := a.c.do("POST", id+"/restore-proofs", nil, &p); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(p)
	}
	return a.done(p, "Restore drill started for %s (backup %s); watch it with: brctl db restore-proofs %s", d.Name, p.BackupID, d.Name)
}
