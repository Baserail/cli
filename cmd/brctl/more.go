package main

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
)

// Commands for API endpoints brctl didn't reach before: regions, team
// members, logs, metrics, resize, password rotation and deleted databases.

var plans = []string{"dev", "small", "medium", "large", "xl", "2xl"}

// ---- regions ----

func (a *app) regions() error {
	slug, err := a.teamSlug()
	if err != nil {
		return err
	}
	var out struct {
		Currency string `json:"currency"`
		Regions  []struct {
			ID       string `json:"id"`
			Name     string `json:"name"`
			Country  string `json:"country"`
			Default  bool   `json:"default"`
			Preview  bool   `json:"preview"`
			Capacity []struct {
				Plan      string `json:"plan"`
				Available bool   `json:"available"`
			} `json:"capacity"`
		} `json:"regions"`
	}
	if err := a.c.do("GET", "/api/v1/regions?"+url.Values{"team": {slug}}.Encode(), nil, &out); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(out)
	}
	w := a.table("ID", "NAME", "COUNTRY", "DEFAULT", "FULL NOW")
	for _, r := range out.Regions {
		def := ""
		if r.Default {
			def = "yes"
		}
		name := r.Name
		if r.Preview {
			name += " (early access)"
		}
		var full []string
		for _, c := range r.Capacity {
			if !c.Available {
				full = append(full, c.Plan)
			}
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", r.ID, name, r.Country, def, orDash(strings.Join(full, ", ")))
	}
	return w.Flush()
}

// ---- team members ----

type member struct {
	UserID   string `json:"userId"`
	Name     string `json:"name"`
	Email    string `json:"email"`
	Role     string `json:"role"`
	JoinedAt string `json:"joinedAt"`
}

type pendingInvite struct {
	ID        string `json:"id"`
	Email     string `json:"email"`
	Role      string `json:"role"`
	CreatedAt string `json:"createdAt"`
	ExpiresAt string `json:"expiresAt"`
}

type membersOut struct {
	Members   []member        `json:"members"`
	Invites   []pendingInvite `json:"invites"`
	CanManage bool            `json:"canManage"`
}

var roles = []string{"owner", "member", "viewer", "billing"}

func (a *app) teamCmd(args []string) error {
	if len(args) == 0 {
		args = []string{"members"}
	}
	sub, rest := alias(args[0]), args[1:]
	slug, err := a.teamSlug()
	if err != nil {
		return err
	}
	base := "/api/v1/teams/" + url.PathEscape(slug)
	list := func() (membersOut, error) {
		var out membersOut
		err := a.c.do("GET", base+"/members", nil, &out)
		return out, err
	}
	findMember := func(who string) (member, error) {
		out, err := list()
		if err != nil {
			return member{}, err
		}
		for _, m := range out.Members {
			if strings.EqualFold(m.Email, who) || m.UserID == who {
				return m, nil
			}
		}
		return member{}, notFoundErr("brctl team members lists them", "%s isn't a member of %s", who, slug)
	}
	needEmail := func(usage string) (string, error) {
		if len(rest) == 0 || strings.HasPrefix(rest[0], "-") {
			return "", usageErr("usage: brctl team %s", usage)
		}
		return rest[0], nil
	}
	switch sub {
	case "members", "list":
		out, err := list()
		if err != nil {
			return err
		}
		if a.json {
			return a.printJSON(out)
		}
		w := a.table("EMAIL", "NAME", "ROLE", "SINCE")
		for _, m := range out.Members {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", m.Email, m.Name, m.Role, day(m.JoinedAt))
		}
		for _, i := range out.Invites {
			fmt.Fprintf(w, "%s\t(invited)\t%s\tuntil %s\n", i.Email, i.Role, day(i.ExpiresAt))
		}
		return w.Flush()
	case "invite":
		email, err := needEmail("invite EMAIL [--role member|viewer|billing|owner]")
		if err != nil {
			return err
		}
		fs := newFlags("invite")
		role := fs.String("role", "member", "owner, member, viewer or billing")
		if err := fs.Parse(rest[1:]); err != nil {
			return err
		}
		if !slices.Contains(roles, *role) {
			return usageErr("--role is owner, member, viewer or billing, not %q", *role)
		}
		var inv pendingInvite
		if err := a.c.do("POST", base+"/invites", map[string]string{"email": email, "role": *role}, &inv); err != nil {
			return err
		}
		return a.done(inv, "Invited %s to %s as %s; the link in their email works until %s", inv.Email, slug, inv.Role, day(inv.ExpiresAt))
	case "role":
		if len(rest) != 2 {
			return usageErr("usage: brctl team role EMAIL owner|member|viewer|billing")
		}
		if !slices.Contains(roles, rest[1]) {
			return usageErr("the role is owner, member, viewer or billing, not %q", rest[1])
		}
		m, err := findMember(rest[0])
		if err != nil {
			return err
		}
		if err := a.c.do("PUT", base+"/members/"+url.PathEscape(m.UserID)+"/role", map[string]string{"role": rest[1]}, nil); err != nil {
			return err
		}
		m.Role = rest[1]
		return a.done(m, "%s is now %s of %s", m.Email, article(rest[1]), slug)
	case "remove", "delete":
		email, err := needEmail("remove EMAIL")
		if err != nil {
			return err
		}
		m, err := findMember(email)
		if err != nil {
			return err
		}
		if err := a.confirm(rest, fmt.Sprintf("This takes %s off %s; they lose access at once", m.Email, slug), ""); err != nil {
			return err
		}
		if err := a.c.do("DELETE", base+"/members/"+url.PathEscape(m.UserID), nil, nil); err != nil {
			return err
		}
		return a.done(map[string]any{"removed": m}, "Removed %s from %s", m.Email, slug)
	case "uninvite", "cancel-invite":
		email, err := needEmail("uninvite EMAIL")
		if err != nil {
			return err
		}
		out, err := list()
		if err != nil {
			return err
		}
		for _, i := range out.Invites {
			if strings.EqualFold(i.Email, email) || i.ID == email {
				if err := a.c.do("DELETE", base+"/invites/"+url.PathEscape(i.ID), nil, nil); err != nil {
					return err
				}
				return a.done(map[string]any{"cancelled": i}, "Cancelled the invite to %s; its link no longer works", i.Email)
			}
		}
		return notFoundErr("brctl team members lists pending invites", "no pending invite to %s", email)
	}
	return &cliError{Code: exitUsage, Msg: fmt.Sprintf("unknown command: brctl team %s", sub), Hint: "brctl team --help lists the team commands"}
}

func article(role string) string {
	if role == "owner" {
		return "an owner"
	}
	return "a " + role
}

// day: the date part of an RFC 3339 time.
func day(ts string) string { return strings.SplitN(ts, "T", 2)[0] }

// ---- more database commands ----

// dbMore runs logs, metrics, resize and rotate-password; ok is false for others.
func (a *app) dbMore(sub string, d database, id string, rest []string) (bool, error) {
	switch sub {
	case "propose":
		return true, a.dbPropose(d, id, rest)
	case "proposals", "list-proposals":
		return true, a.dbProposals(d, id, rest)
	case "proposal", "show-proposal":
		return true, a.dbProposal(d, id, rest)
	case "approve-proposal":
		return true, a.dbProposalApproveReject(d, id, rest, true)
	case "reject-proposal":
		return true, a.dbProposalApproveReject(d, id, rest, false)
	case "restore-proofs", "restore-proof":
		return true, a.dbRestoreProofs(d, id, rest)
	case "test-restore", "restore-test", "restore-drill":
		return true, a.dbTestRestore(d, id, rest)
	case "insights":
		return true, a.dbInsights(d, id, rest)
	case "insights-history":
		return true, a.dbInsights(d, id, append([]string{"history"}, rest...))
	case "insights-regressions":
		return true, a.dbInsights(d, id, append([]string{"regressions"}, rest...))
	case "insights-waits":
		return true, a.dbInsights(d, id, append([]string{"waits"}, rest...))
	case "insights-plans":
		return true, a.dbInsights(d, id, append([]string{"plans"}, rest...))
	case "insights-query":
		return true, a.dbInsightQuery(d, id, rest, false)
	case "insights-query-plans":
		return true, a.dbInsightQuery(d, id, rest, true)
	case "maintenance":
		return true, a.dbMaintenance(d, id, rest)
	case "maintenance-window":
		return true, a.dbMaintenanceWindow(d, id, rest)
	case "schema-stats":
		return true, a.dbSchemaStats(d, id, rest)
	case "drains":
		return true, a.dbDrains(d, id, rest)
	case "drain-create":
		return true, a.dbDrainCreate(d, id, rest)
	case "drain-delete":
		return true, a.dbDrainDeleteTest(d, id, rest, true)
	case "drain-test":
		return true, a.dbDrainDeleteTest(d, id, rest, false)
	case "migration":
		return true, a.dbMigration(d, id, rest)
	case "logs", "log":
		return true, a.logs(d, id, rest)
	case "metrics", "stats":
		return true, a.metrics(d, id, rest)
	case "resize", "plan":
		if len(rest) == 0 || strings.HasPrefix(rest[0], "-") || !slices.Contains(plans, rest[0]) {
			return true, usageErr("usage: brctl db resize NAME dev|small|medium|large|xl|2xl")
		}
		if rest[0] == d.Plan {
			return true, a.done(d, "%s is on %s already", d.Name, d.Plan)
		}
		if err := a.confirm(rest, fmt.Sprintf("This moves %s from %s to %s; Postgres restarts once (a few seconds offline) and the new plan's price applies", d.Name, d.Plan, rest[0]), ""); err != nil {
			return true, err
		}
		var out database
		if err := a.c.do("POST", id+"/resize", map[string]string{"plan": rest[0]}, &out); err != nil {
			return true, err
		}
		return true, a.done(out, "Moving %s to %s; it restarts once to apply it (brctl db show %s)", d.Name, rest[0], d.Name)
	case "rotate-password":
		if err := a.confirm(rest, "This replaces "+d.Name+"'s password; apps using the old one stop connecting within seconds", ""); err != nil {
			return true, err
		}
		var c credentials
		if err := a.c.do("POST", id+"/rotate-password", nil, &c); err != nil {
			return true, err
		}
		if a.json {
			return true, a.printJSON(c)
		}
		fmt.Fprintln(a.out, c.URI)
		fmt.Fprintf(a.errw(), "New password for %s; update your apps with the connection string above.\n", d.Name)
		return true, nil
	}
	return false, nil
}

type logRecord struct {
	Time        time.Time `json:"time"`
	Instance    string    `json:"instance"`
	Severity    string    `json:"severity"`
	User        string    `json:"user,omitempty"`
	Application string    `json:"application,omitempty"`
	Message     string    `json:"message"`
	Detail      string    `json:"detail,omitempty"`
	Hint        string    `json:"hint,omitempty"`
	Statement   string    `json:"statement,omitempty"`
	DurationMs  float64   `json:"durationMs,omitempty"`
	Slow        bool      `json:"slow"`
}

var logWindows = []string{"15m", "1h", "6h", "24h", "3d", "7d", "14d", "30d"}

func (a *app) logs(d database, id string, rest []string) error {
	fs := newFlags("logs")
	since := fs.String("since", "1h", "how far back: 15m, 1h, 6h, 24h, 3d, 7d, 14d or 30d")
	problems := fs.Bool("problems", false, "only warnings and errors")
	slow := fs.Bool("slow", false, "only queries over a second")
	search := fs.String("search", "", "words or a phrase in the message")
	user := fs.String("user", "", "only this role's lines")
	appName := fs.String("app", "", "only this application_name's lines")
	limit := fs.Int("limit", 100, "at most this many lines (newest)")
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if !slices.Contains(logWindows, *since) {
		return usageErr("--since is one of %s, not %q", strings.Join(logWindows, ", "), *since)
	}
	if *problems && *slow {
		return usageErr("give --problems or --slow, not both")
	}
	if *limit <= 0 {
		return usageErr("--limit is a number of lines, 1 or more")
	}
	q := url.Values{"window": {*since}, "show": {"all"}}
	switch {
	case *problems:
		q.Set("show", "problems")
	case *slow:
		q.Set("show", "slow")
	}
	for k, v := range map[string]string{"query": *search, "user": *user, "application": *appName} {
		if v != "" {
			q.Set(k, v)
		}
	}
	var records []logRecord
	note, stored := "", false
	for len(records) < *limit {
		var page struct {
			Records []logRecord `json:"records"`
			Note    string      `json:"note"`
			Stored  bool        `json:"stored"`
			Next    *time.Time  `json:"next"`
		}
		if err := a.c.do("GET", id+"/logs?"+q.Encode(), nil, &page); err != nil {
			return err
		}
		records = append(records, page.Records...)
		note, stored = page.Note, page.Stored
		if page.Next == nil || len(page.Records) == 0 {
			break
		}
		q.Set("before", page.Next.Format(time.RFC3339Nano))
	}
	if len(records) > *limit {
		records = records[:*limit]
	}
	slices.Reverse(records) // oldest first, like a log file
	if a.json {
		return a.printJSON(map[string]any{"records": records, "note": note, "stored": stored})
	}
	for _, r := range records {
		line := fmt.Sprintf("%s  %-5s  %-7s  %s", r.Time.UTC().Format("2006-01-02 15:04:05"), r.Instance, r.Severity, r.Message)
		if r.DurationMs > 0 {
			line += fmt.Sprintf("  (%.0f ms)", r.DurationMs)
		}
		fmt.Fprintln(a.out, line)
		for _, extra := range []struct{ k, v string }{{"detail", r.Detail}, {"hint", r.Hint}, {"statement", r.Statement}} {
			if extra.v != "" {
				fmt.Fprintf(a.out, "    %s: %s\n", extra.k, strings.Join(strings.Fields(extra.v), " "))
			}
		}
	}
	if len(records) == 0 {
		fmt.Fprintf(a.errw(), "No log lines for %s in the last %s.\n", d.Name, *since)
	}
	if note != "" {
		fmt.Fprintln(a.errw(), note)
	}
	return nil
}

func (a *app) metrics(d database, id string, rest []string) error {
	fs := newFlags("metrics")
	rng := fs.String("range", "24h", "1h, 24h, 7d or 30d")
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if !slices.Contains([]string{"1h", "24h", "7d", "30d"}, *rng) {
		return usageErr("--range is 1h, 24h, 7d or 30d, not %q", *rng)
	}
	var out struct {
		Range  string `json:"range"`
		Series []struct {
			Key    string      `json:"key"`
			Unit   string      `json:"unit"`
			Limit  *float64    `json:"limit"`
			Points [][]float64 `json:"points"`
		} `json:"series"`
		GrowthPerDay *float64 `json:"growthPerDay"`
		FullInDays   *float64 `json:"fullInDays"`
	}
	if err := a.c.do("GET", id+"/metrics?"+url.Values{"range": {*rng}}.Encode(), nil, &out); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(out)
	}
	w := a.table("METRIC", "LATEST", "PEAK ("+out.Range+")", "LIMIT")
	for _, s := range out.Series {
		if len(s.Points) == 0 {
			continue
		}
		latest, peak := s.Points[len(s.Points)-1][1], 0.0
		for _, p := range s.Points {
			peak = max(peak, p[1])
		}
		limit := "-"
		if s.Limit != nil {
			limit = metricValue(*s.Limit, s.Unit)
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", strings.ReplaceAll(s.Key, "_", " "), metricValue(latest, s.Unit), metricValue(peak, s.Unit), limit)
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if out.GrowthPerDay != nil {
		fmt.Fprintf(a.out, "\nData grows %s a day", signedBytes(int64(*out.GrowthPerDay)))
		if out.FullInDays != nil {
			fmt.Fprintf(a.out, "; the disk is full in about %.0f days (brctl db disk %s GB)", *out.FullInDays, d.Name)
		}
		fmt.Fprintln(a.out)
	}
	return nil
}

func metricValue(v float64, unit string) string {
	switch unit {
	case "bytes":
		return humanBytes(int64(v))
	case "bytes_per_second":
		return humanBytes(int64(v)) + "/s"
	case "bytes_per_minute":
		return humanBytes(int64(v)) + "/min"
	case "ratio":
		return fmt.Sprintf("%.1f%%", v*100)
	case "cores":
		return fmt.Sprintf("%.2f cores", v)
	case "per_second":
		return fmt.Sprintf("%.1f/s", v)
	case "per_minute":
		return fmt.Sprintf("%.1f/min", v)
	case "seconds":
		return (time.Duration(v * float64(time.Second))).Round(time.Second).String()
	}
	return fmt.Sprintf("%.0f", v)
}

// ---- deleted databases ----

type deletedDatabase struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Plan            string `json:"plan"`
	Region          string `json:"region"`
	DeletedAt       string `json:"deletedAt"`
	RestorableUntil string `json:"restorableUntil"`
}

func (a *app) listDeleted() ([]deletedDatabase, error) {
	slug, err := a.teamSlug()
	if err != nil {
		return nil, err
	}
	var out struct {
		Databases []deletedDatabase `json:"databases"`
	}
	err = a.c.do("GET", "/api/v1/teams/"+url.PathEscape(slug)+"/databases/deleted", nil, &out)
	return out.Databases, err
}

func (a *app) deletedDatabases() error {
	dbs, err := a.listDeleted()
	if err != nil {
		return err
	}
	if a.json {
		return a.printJSON(dbs)
	}
	if len(dbs) == 0 {
		fmt.Fprintln(a.out, "No deleted databases that can still be restored.")
		return nil
	}
	w := a.table("NAME", "PLAN", "REGION", "DELETED", "RESTORABLE UNTIL", "ID")
	for _, d := range dbs {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", d.Name, d.Plan, d.Region, day(d.DeletedAt), day(d.RestorableUntil), d.ID)
	}
	return w.Flush()
}

func (a *app) restoreDeleted(args []string) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return usageErr("usage: brctl db restore-deleted NAME|ID [--name NEW] [--plan P] [--allow IP[,IP...]]")
	}
	fs := newFlags("restore-deleted")
	name := fs.String("name", "", "name for the restored database (default: the deleted one's)")
	plan := fs.String("plan", "", "plan (default: the deleted one's)")
	allow := fs.String("allow", "", "comma-separated IPs or CIDR ranges (default: the deleted one's allow-list)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if *plan != "" && !slices.Contains(plans, *plan) {
		return usageErr("--plan is one of %s, not %q", strings.Join(plans, ", "), *plan)
	}
	dbs, err := a.listDeleted()
	if err != nil {
		return err
	}
	var match []deletedDatabase
	for _, d := range dbs {
		if d.ID == args[0] || d.Name == args[0] {
			match = append(match, d)
		}
	}
	switch len(match) {
	case 0:
		return notFoundErr("brctl db deleted lists what can be restored", "no deleted database %q that can still be restored", args[0])
	case 1:
	default:
		return &cliError{Code: exitConflict, Msg: fmt.Sprintf("%d deleted databases are called %s", len(match), args[0]),
			Hint: "give its id instead: brctl db deleted lists them"}
	}
	body := map[string]any{}
	if *name != "" {
		body["name"] = *name
	}
	if *plan != "" {
		body["plan"] = *plan
	}
	if *allow != "" {
		body["allowList"] = splitComma(*allow)
	}
	var out database
	if err := a.c.do("POST", "/api/v1/databases/"+url.PathEscape(match[0].ID)+"/restore-deleted", body, &out); err != nil {
		return err
	}
	return a.done(out, "Restoring %s from its latest backup as %s (a few minutes): brctl db show %s", match[0].Name, out.Name, out.Name)
}
