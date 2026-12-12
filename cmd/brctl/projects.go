package main

import (
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// Projects and environments. A project groups a team's apps; each project
// has environments (Production first, then Staging, previews...), and
// deployments run in one of them. brctl remembers a project and an
// environment per team (brctl project use, brctl env use), the way the
// console's switcher does; --project and --environment pick others for one
// command.

const projectUsage = `  brctl project list                    the team's projects (* marks the one in use)
  brctl project create NAME [--spend-cap AMOUNT]   a new project; it starts with a Production environment
  brctl project use NAME                later commands work in this project (--project NAME picks another for one command)
  brctl project show [NAME]             one project: its environments, deployments and this month's spend
  brctl project spend-cap NAME AMOUNT|off   stop the project spending more than AMOUNT a month, in the team's currency
  brctl project vars [list|set KEY=VALUE...|unset KEY...] [--secret]   variables every environment in the project gets
  brctl project delete NAME             delete a project with nothing left in it (asks first)
`

const envUsage = `  brctl env list                        the project's environments (* marks the one in use)
  brctl env create NAME [--database fresh|branch] [--plan P] [--bucket]   a new environment, with its own database and bucket if you ask
                                        --database branch copies production's database as it is now
  brctl env use NAME                    switch: later commands work in this environment (--environment NAME picks another for one command)
  brctl env clone FROM NEW [--database fresh|branch|branch-production] [--plan P] [--bucket]   a new environment with FROM's variables
  brctl env diff FROM TO                which variables differ between two environments (secrets are compared, never shown)
  brctl env promote FROM TO [--dry-run]   copy FROM's own variables onto TO (asks first; --dry-run only shows what would change)
  brctl env rename NAME NEW-NAME        give it another name (its private names and address don't change)
  brctl env retry NAME [--database fresh|branch] [--plan P] [--bucket]   make the database or bucket that failed when it was created
  brctl env vars [list|set KEY=VALUE...|unset KEY...] [--secret]   the environment's own variables (the one in use, or --environment NAME)
  brctl env preview-up DEPLOYMENT --pr N --branch B [--repo URL] [--sha SHA] [--pr-url URL]   a preview environment for a pull request, from any CI
  brctl env preview-down DEPLOYMENT --pr N   remove a pull request's preview environment
  brctl env delete NAME                 delete an environment with no deployments left in it (asks first)
`

type project struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Slug            string `json:"slug"`
	SpendCapMinor   *int64 `json:"spendCapMinor"`
	MonthSpendMinor int64  `json:"monthSpendMinor"`
	CreatedAt       string `json:"createdAt"`
}

type environment struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	Slug            string   `json:"slug"`
	ProjectID       string   `json:"projectId"`
	Preview         bool     `json:"preview"`
	DatabaseID      *string  `json:"databaseId"`
	BucketID        *string  `json:"bucketId"`
	DeploymentCount int      `json:"deploymentCount"`
	ProvisionErrors []string `json:"provisionErrors"`
	CreatedAt       string   `json:"createdAt"`
}

// savedContext is the project and environment brctl project use and
// brctl env use remember, for one team.
type savedContext struct {
	Team        string `json:"team"`
	Project     string `json:"project,omitempty"`     // slug
	Environment string `json:"environment,omitempty"` // slug, in Project
}

func (a *app) teamBase() (string, string, error) {
	slug, err := a.teamSlug()
	if err != nil {
		return "", "", err
	}
	return slug, "/api/v1/teams/" + url.PathEscape(slug), nil
}

func (a *app) projects() ([]project, error) {
	_, base, err := a.teamBase()
	if err != nil {
		return nil, err
	}
	var out struct {
		Projects []project `json:"projects"`
	}
	err = a.c.do("GET", base+"/projects", nil, &out)
	return out.Projects, err
}

// saved returns the remembered context when it's for this team.
func (a *app) saved(team string) savedContext {
	s := loadSaved()
	if s.Context != nil && s.Context.Team == team {
		return *s.Context
	}
	return savedContext{Team: team}
}

func (a *app) saveContext(ctx savedContext) error {
	s := loadSaved()
	s.Context = &ctx
	return saveConfig(s)
}

func matches(name string, ids ...string) bool {
	for _, id := range ids {
		if id != "" && strings.EqualFold(id, name) {
			return true
		}
	}
	return false
}

// project resolves a project: by name when given, else --project, else the
// one brctl project use saved, else the team's only project.
func (a *app) project(name string) (project, error) {
	team, err := a.teamSlug()
	if err != nil {
		return project{}, err
	}
	a.team = team // projectBase builds paths from it
	if name == "" {
		name = a.projectFlag
	}
	if name == "" {
		name = a.saved(team).Project
	}
	ps, err := a.projects()
	if err != nil {
		return project{}, err
	}
	if name == "" {
		switch len(ps) {
		case 1:
			return ps[0], nil
		case 0:
			return project{}, &cliError{Code: exitUsage, Msg: "the team has no projects yet",
				Hint: "make one: brctl project create NAME"}
		}
		return project{}, &cliError{Code: exitUsage, Msg: fmt.Sprintf("the team has %d projects; say which with --project NAME", len(ps)),
			Hint: "brctl project list shows them; brctl project use NAME remembers one"}
	}
	for _, p := range ps {
		if matches(name, p.Slug, p.Name, p.ID) {
			return p, nil
		}
	}
	return project{}, notFoundErr("brctl project list shows the team's projects", "no project called %q", name)
}

func (a *app) projectBase(p project) string {
	return "/api/v1/teams/" + url.PathEscape(a.teamOr()) + "/projects/" + url.PathEscape(p.ID)
}

// teamOr is the team slug once teamSlug has succeeded (it's cached in a.team).
func (a *app) teamOr() string { return a.team }

func (a *app) environments(p project) ([]environment, error) {
	var out struct {
		Environments []environment `json:"environments"`
	}
	err := a.c.do("GET", a.projectBase(p)+"/environments", nil, &out)
	return out.Environments, err
}

func (a *app) findEnv(p project, name string) (environment, error) {
	envs, err := a.environments(p)
	if err != nil {
		return environment{}, err
	}
	for _, e := range envs {
		if matches(name, e.Slug, e.Name, e.ID) {
			return e, nil
		}
	}
	return environment{}, notFoundErr("brctl env list shows the project's environments", "no environment called %q in %s", name, p.Name)
}

// currentEnv is the environment chosen with --environment or brctl env use;
// ok is false when none was chosen (the API then uses Production).
func (a *app) currentEnv(p project) (environment, bool, error) {
	name := a.envFlag
	if name == "" {
		if s := a.saved(a.team); s.Project == p.Slug {
			name = s.Environment
		}
	}
	if name == "" {
		return environment{}, false, nil
	}
	e, err := a.findEnv(p, name)
	return e, err == nil, err
}

// envOrProduction is the chosen environment, else Production, else the first.
func (a *app) envOrProduction(p project) (environment, error) {
	e, ok, err := a.currentEnv(p)
	if err != nil || ok {
		return e, err
	}
	envs, err := a.environments(p)
	if err != nil {
		return environment{}, err
	}
	for _, e := range envs {
		if e.Slug == "production" {
			return e, nil
		}
	}
	if len(envs) > 0 {
		return envs[0], nil
	}
	return environment{}, &cliError{Code: exitUsage, Msg: p.Name + " has no environments", Hint: "brctl env create NAME makes one"}
}

// placement is the projectId (and environmentId, when one is chosen) for a
// new database or bucket.
func (a *app) placement(body map[string]any) error {
	p, err := a.project("")
	if err != nil {
		return err
	}
	body["projectId"] = p.ID
	if e, ok, err := a.currentEnv(p); err != nil {
		return err
	} else if ok {
		body["environmentId"] = e.ID
	}
	return nil
}

// money shows minor units in major ones: 5000000 → 50,000.00.
func money(minor int64) string {
	neg := minor < 0
	if neg {
		minor = -minor
	}
	whole := strconv.FormatInt(minor/100, 10)
	var b strings.Builder
	for i, r := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	s := fmt.Sprintf("%s.%02d", b.String(), minor%100)
	if neg {
		s = "-" + s
	}
	return s
}

// parseAmount reads 50000 or 50,000.50 as minor units.
func parseAmount(s string) (int64, error) {
	s = strings.ReplaceAll(strings.TrimLeft(s, "₦$£"), ",", "")
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || f < 0 {
		return 0, usageErr("%q isn't an amount like 50000", s)
	}
	return int64(f*100 + 0.5), nil
}

func (a *app) projectCmd(args []string) error {
	sub := "list"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	team, base, err := a.teamBase()
	if err != nil {
		return err
	}
	a.team = team
	vals, bools, pos, err := splitFlags(args, map[string]bool{"spend-cap": true}, map[string]bool{"secret": true, "yes": true})
	if err != nil {
		return err
	}
	switch sub {
	case "list", "ls":
		ps, err := a.projects()
		if err != nil {
			return err
		}
		if a.json {
			return a.printJSON(ps)
		}
		if len(ps) == 0 {
			fmt.Fprintln(a.out, "No projects yet. Make one: brctl project create NAME")
			return nil
		}
		using := a.saved(team).Project
		w := a.table("", "NAME", "SLUG", "SPENT THIS MONTH", "SPEND CAP", "ID")
		for _, p := range ps {
			mark, capText := "", "none"
			if p.Slug == using {
				mark = "*"
			}
			if p.SpendCapMinor != nil && *p.SpendCapMinor > 0 {
				capText = money(*p.SpendCapMinor)
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", mark, p.Name, p.Slug, money(p.MonthSpendMinor), capText, p.ID)
		}
		return w.Flush()
	case "create", "new":
		if len(pos) == 0 {
			return usageErr("usage: brctl project create NAME [--spend-cap AMOUNT]")
		}
		body := map[string]any{"name": pos[0]}
		if v := vals["spend-cap"]; v != "" {
			n, err := parseAmount(v)
			if err != nil {
				return err
			}
			body["spendCapMinor"] = n
		}
		var p project
		if err := a.c.do("POST", base+"/projects", body, &p); err != nil {
			return err
		}
		return a.done(p, "Created project %s (%s), with a Production environment. Use it: brctl project use %s", p.Name, p.Slug, p.Slug)
	case "use", "switch":
		if len(pos) == 0 {
			return usageErr("usage: brctl project use NAME")
		}
		p, err := a.project(pos[0])
		if err != nil {
			return err
		}
		ctx := a.saved(team)
		if ctx.Project != p.Slug {
			ctx.Environment = ""
		}
		ctx.Project = p.Slug
		if err := a.saveContext(ctx); err != nil {
			return err
		}
		return a.done(ctx, "Now using project %s. Environments: brctl env list", p.Name)
	case "show", "get":
		name := ""
		if len(pos) > 0 {
			name = pos[0]
		}
		p, err := a.project(name)
		if err != nil {
			return err
		}
		envs, err := a.environments(p)
		if err != nil {
			return err
		}
		deps, err := a.deployments(p)
		if err != nil {
			return err
		}
		if a.json {
			return a.printJSON(map[string]any{"project": p, "environments": envs, "deployments": deps})
		}
		capText := "none"
		if p.SpendCapMinor != nil && *p.SpendCapMinor > 0 {
			capText = money(*p.SpendCapMinor)
		}
		fmt.Fprintf(a.out, "%s (%s)\n  id: %s\n  spent this month: %s\n  spend cap: %s\n\n", p.Name, p.Slug, p.ID, money(p.MonthSpendMinor), capText)
		if err := a.printEnvs(p, envs); err != nil {
			return err
		}
		fmt.Fprintln(a.out)
		return a.printDeployments(p, envs, deps)
	case "spend-cap":
		if len(pos) < 2 {
			return usageErr("usage: brctl project spend-cap NAME AMOUNT|off")
		}
		p, err := a.project(pos[0])
		if err != nil {
			return err
		}
		var n int64
		if !slices.Contains([]string{"off", "none", "0"}, strings.ToLower(pos[1])) {
			if n, err = parseAmount(pos[1]); err != nil {
				return err
			}
		}
		var out project
		if err := a.c.do("PUT", a.projectBase(p), map[string]any{"spendCapMinor": n}, &out); err != nil {
			return err
		}
		if n == 0 {
			return a.done(out, "%s has no spend cap now", p.Name)
		}
		return a.done(out, "%s's spend cap is %s a month", p.Name, money(n))
	case "vars", "env":
		p, err := a.project("")
		if err != nil {
			return err
		}
		return a.varsCmd(a.projectBase(p)+"/env", "project "+p.Name, pos, bools["secret"])
	case "delete", "rm":
		if len(pos) == 0 {
			return usageErr("usage: brctl project delete NAME")
		}
		p, err := a.project(pos[0])
		if err != nil {
			return err
		}
		if err := a.confirm(args, "Delete project "+p.Name+" and its environments", p.Slug); err != nil {
			return err
		}
		var out any
		if err := a.c.do("DELETE", a.projectBase(p), nil, &out); err != nil {
			return err
		}
		if ctx := a.saved(team); ctx.Project == p.Slug {
			ctx.Project, ctx.Environment = "", ""
			_ = a.saveContext(ctx)
		}
		return a.done(out, "Deleted project %s", p.Name)
	}
	return usageErr("unknown project command %q: list, create, use, show, spend-cap, vars or delete", sub)
}

func (a *app) printEnvs(p project, envs []environment) error {
	if a.json {
		return a.printJSON(envs)
	}
	using := ""
	if s := a.saved(a.team); s.Project == p.Slug {
		using = s.Environment
	}
	w := a.table("", "ENVIRONMENT", "SLUG", "DEPLOYMENTS", "DATABASE", "BUCKET", "NOTE")
	for _, e := range envs {
		mark, note := "", ""
		if e.Slug == using || (using == "" && e.Slug == "production") {
			mark = "*"
		}
		if e.Preview {
			note = "preview"
		}
		if len(e.ProvisionErrors) > 0 {
			note = strings.TrimSpace(note + " failed: " + strings.Join(e.ProvisionErrors, "; ") + " (brctl env retry " + e.Slug + ")")
		}
		db, bk := "-", "-"
		if e.DatabaseID != nil && *e.DatabaseID != "" {
			db = "yes"
		}
		if e.BucketID != nil && *e.BucketID != "" {
			bk = "yes"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%s\t%s\t%s\n", mark, e.Name, e.Slug, e.DeploymentCount, db, bk, note)
	}
	return w.Flush()
}

// provisionFlags turns --database fresh|branch|branch-production, --plan
// and --bucket into the API's database and bucket fields.
func provisionFlags(vals map[string]string, bools map[string]bool, body map[string]any, branchFrom string) error {
	switch vals["database"] {
	case "":
		if vals["plan"] != "" {
			return usageErr("--plan goes with --database fresh or --database branch")
		}
	case "fresh", "new":
		if vals["plan"] == "" {
			return usageErr("a fresh database needs --plan: dev, small, medium, large, xl or 2xl")
		}
		body["database"] = map[string]any{"plan": vals["plan"]}
	case "branch":
		db := map[string]any{}
		if branchFrom != "" {
			db["branchFromEnvironmentId"] = branchFrom
		} else {
			db["branchFromProduction"] = true
		}
		if vals["plan"] != "" {
			db["plan"] = vals["plan"]
		}
		body["database"] = db
	case "branch-production":
		db := map[string]any{"branchFromProduction": true}
		if vals["plan"] != "" {
			db["plan"] = vals["plan"]
		}
		body["database"] = db
	default:
		return usageErr("--database is fresh, branch or branch-production, not %q", vals["database"])
	}
	if bools["bucket"] {
		body["bucket"] = true
	}
	return nil
}

func (a *app) envCmd(args []string) error {
	sub := "list"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	team, err := a.teamSlug()
	if err != nil {
		return err
	}
	a.team = team
	vals, bools, pos, err := splitFlags(args,
		map[string]bool{"database": true, "plan": true, "pr": true, "branch": true, "repo": true, "sha": true, "pr-url": true},
		map[string]bool{"bucket": true, "dry-run": true, "secret": true, "yes": true})
	if err != nil {
		return err
	}
	p, err := a.project("")
	if err != nil {
		return err
	}
	pb := a.projectBase(p)
	need := func(n int, use string) error {
		if len(pos) < n {
			return usageErr("usage: brctl env %s", use)
		}
		return nil
	}
	switch sub {
	case "list", "ls":
		envs, err := a.environments(p)
		if err != nil {
			return err
		}
		return a.printEnvs(p, envs)
	case "create", "new":
		if err := need(1, "create NAME [--database fresh|branch] [--plan P] [--bucket]"); err != nil {
			return err
		}
		body := map[string]any{"name": pos[0]}
		if err := provisionFlags(vals, bools, body, ""); err != nil {
			return err
		}
		var e environment
		if err := a.c.do("POST", pb+"/environments", body, &e); err != nil {
			return err
		}
		return a.envMade(e, "Created")
	case "use", "switch":
		if err := need(1, "use NAME"); err != nil {
			return err
		}
		e, err := a.findEnv(p, pos[0])
		if err != nil {
			return err
		}
		ctx := a.saved(team)
		ctx.Project, ctx.Environment = p.Slug, e.Slug
		if err := a.saveContext(ctx); err != nil {
			return err
		}
		return a.done(ctx, "Now using %s in %s. New databases, buckets and deployments go there.", e.Name, p.Name)
	case "clone", "copy":
		if err := need(2, "clone FROM NEW [--database fresh|branch|branch-production] [--plan P] [--bucket]"); err != nil {
			return err
		}
		from, err := a.findEnv(p, pos[0])
		if err != nil {
			return err
		}
		body := map[string]any{"name": pos[1]}
		if err := provisionFlags(vals, bools, body, from.ID); err != nil {
			return err
		}
		var e environment
		if err := a.c.do("POST", pb+"/environments/"+from.ID+"/clone", body, &e); err != nil {
			return err
		}
		return a.envMade(e, "Cloned "+from.Name+" into")
	case "diff":
		if err := need(2, "diff FROM TO"); err != nil {
			return err
		}
		from, err := a.findEnv(p, pos[0])
		if err != nil {
			return err
		}
		to, err := a.findEnv(p, pos[1])
		if err != nil {
			return err
		}
		var d envDiff
		if err := a.c.do("GET", pb+"/environments/"+from.ID+"/diff?toEnvironmentId="+url.QueryEscape(to.ID), nil, &d); err != nil {
			return err
		}
		if a.json {
			return a.printJSON(d)
		}
		return a.printDiff(d, from, to, false)
	case "promote":
		if err := need(2, "promote FROM TO [--dry-run]"); err != nil {
			return err
		}
		from, err := a.findEnv(p, pos[0])
		if err != nil {
			return err
		}
		to, err := a.findEnv(p, pos[1])
		if err != nil {
			return err
		}
		dry := bools["dry-run"]
		if !dry {
			if err := a.confirm(args, "Copy "+from.Name+"'s variables onto "+to.Name+" and redeploy what runs there", ""); err != nil {
				return err
			}
		}
		var d envDiff
		if err := a.c.do("POST", pb+"/environments/"+from.ID+"/promote", map[string]any{"targetEnvironmentId": to.ID, "dryRun": dry}, &d); err != nil {
			return err
		}
		if a.json {
			return a.printJSON(d)
		}
		return a.printDiff(d, from, to, !dry)
	case "rename":
		if err := need(2, "rename NAME NEW-NAME"); err != nil {
			return err
		}
		e, err := a.findEnv(p, pos[0])
		if err != nil {
			return err
		}
		var out environment
		if err := a.c.do("PUT", pb+"/environments/"+e.ID, map[string]any{"name": pos[1]}, &out); err != nil {
			return err
		}
		return a.done(out, "Renamed %s to %s (slug still %s)", e.Name, out.Name, out.Slug)
	case "retry", "provision":
		if err := need(1, "retry NAME [--database fresh|branch] [--plan P] [--bucket]"); err != nil {
			return err
		}
		e, err := a.findEnv(p, pos[0])
		if err != nil {
			return err
		}
		body := map[string]any{}
		if err := provisionFlags(vals, bools, body, ""); err != nil {
			return err
		}
		if len(body) == 0 {
			return usageErr("say what to make: --database fresh --plan P, --database branch, or --bucket")
		}
		var out environment
		if err := a.c.do("POST", pb+"/environments/"+e.ID+"/provision", body, &out); err != nil {
			return err
		}
		return a.envMade(out, "Updated")
	case "vars":
		e, err := a.envOrProduction(p)
		if err != nil {
			return err
		}
		return a.varsCmd(pb+"/environments/"+e.ID+"/env", "environment "+e.Name, pos, bools["secret"])
	case "preview-up":
		if err := need(1, "preview-up DEPLOYMENT --pr N --branch B [--repo URL] [--sha SHA]"); err != nil {
			return err
		}
		d, err := a.findDeployment(p, pos[0])
		if err != nil {
			return err
		}
		pr, err := strconv.Atoi(vals["pr"])
		if err != nil || pr <= 0 {
			return usageErr("--pr needs the pull request's number")
		}
		if vals["branch"] == "" {
			return usageErr("--branch is required: the pull request's branch")
		}
		body := map[string]any{"deploymentId": d.ID, "prNumber": pr, "branch": vals["branch"]}
		for flag, key := range map[string]string{"repo": "repoUrl", "sha": "headSha", "pr-url": "prUrl"} {
			if vals[flag] != "" {
				body[key] = vals[flag]
			}
		}
		var out map[string]any
		if err := a.c.do("POST", pb+"/preview-environments", body, &out); err != nil {
			return err
		}
		if a.json {
			return a.printJSON(out)
		}
		addr := ""
		if dep, ok := out["deployment"].(map[string]any); ok {
			addr, _ = dep["url"].(string)
		}
		fmt.Fprintf(a.out, "Preview environment for pull request #%d is building.", pr)
		if addr != "" {
			fmt.Fprintf(a.out, " It will answer at %s", addr)
		}
		fmt.Fprintln(a.out)
		return nil
	case "preview-down":
		if err := need(1, "preview-down DEPLOYMENT --pr N"); err != nil {
			return err
		}
		d, err := a.findDeployment(p, pos[0])
		if err != nil {
			return err
		}
		pr, err := strconv.Atoi(vals["pr"])
		if err != nil || pr <= 0 {
			return usageErr("--pr needs the pull request's number")
		}
		var out any
		if err := a.c.do("DELETE", pb+"/preview-environments", map[string]any{"deploymentId": d.ID, "prNumber": pr}, &out); err != nil {
			return err
		}
		return a.done(out, "Removed the preview environment for pull request #%d", pr)
	case "delete", "rm":
		if err := need(1, "delete NAME"); err != nil {
			return err
		}
		e, err := a.findEnv(p, pos[0])
		if err != nil {
			return err
		}
		if err := a.confirm(args, "Delete environment "+e.Name+" in "+p.Name, e.Slug); err != nil {
			return err
		}
		var out any
		if err := a.c.do("DELETE", pb+"/environments/"+e.ID, nil, &out); err != nil {
			return err
		}
		if ctx := a.saved(team); ctx.Project == p.Slug && ctx.Environment == e.Slug {
			ctx.Environment = ""
			_ = a.saveContext(ctx)
		}
		return a.done(out, "Deleted environment %s", e.Name)
	}
	return usageErr("unknown env command %q: list, create, use, clone, diff, promote, rename, retry, vars, preview-up, preview-down or delete", sub)
}

func (a *app) envMade(e environment, verb string) error {
	if a.json {
		return a.printJSON(e)
	}
	fmt.Fprintf(a.out, "%s environment %s (%s).", verb, e.Name, e.Slug)
	if len(e.ProvisionErrors) > 0 {
		fmt.Fprintf(a.out, "\nSome of it wasn't made: %s\nTry again: brctl env retry %s", strings.Join(e.ProvisionErrors, "; "), e.Slug)
	} else {
		fmt.Fprintf(a.out, " Switch to it: brctl env use %s", e.Slug)
	}
	fmt.Fprintln(a.out)
	return nil
}

type envDiffEntry struct {
	Key        string `json:"key"`
	Status     string `json:"status"`
	Secret     bool   `json:"secret"`
	FromSource string `json:"fromSource,omitempty"`
	ToSource   string `json:"toSource,omitempty"`
}

type envDiff struct {
	Entries []envDiffEntry `json:"entries"`
	Counts  map[string]int `json:"counts"`
	DryRun  *bool          `json:"dryRun,omitempty"`
}

func (a *app) printDiff(d envDiff, fromEnv, toEnv environment, applied bool) error {
	from, to := fromEnv.Name, toEnv.Name
	changed := 0
	w := a.table("KEY", "WHAT", "SECRET")
	for _, e := range d.Entries {
		if e.Status == "unchanged" {
			continue
		}
		changed++
		what := map[string]string{"added": "only in " + to, "removed": "only in " + from, "changed": "different", "present": "in both (secret; can't compare)"}[e.Status]
		if what == "" {
			what = e.Status
		}
		if d.DryRun != nil { // promote: what it does to TO's own variables
			what = map[string]string{"added": "added to " + to, "removed": "removed from " + to, "changed": "changed in " + to, "present": "secret in both; " + to + "'s is replaced"}[e.Status]
			if what == "" {
				what = e.Status
			}
		}
		fmt.Fprintf(w, "%s\t%s\t%t\n", e.Key, what, e.Secret)
	}
	if changed == 0 {
		fmt.Fprintf(a.out, "%s and %s have the same variables.\n", from, to)
		return nil
	}
	if err := w.Flush(); err != nil {
		return err
	}
	switch {
	case applied:
		fmt.Fprintf(a.out, "\nCopied onto %s; its deployments redeploy with them.\n", to)
	case d.DryRun != nil && *d.DryRun:
		fmt.Fprintf(a.out, "\nNothing changed yet. Do it: brctl env promote %s %s\n", fromEnv.Slug, toEnv.Slug)
	}
	return nil
}

// ---- variables (project, environment and deployment layers) ----

type envVarOut struct {
	Key    string `json:"key"`
	Value  string `json:"value"`
	Masked bool   `json:"masked"`
	Source string `json:"source,omitempty"`
}

// varsCmd lists, sets or unsets one layer's variables at path (GET/PUT
// {"env": [...]}). A PUT replaces the whole layer, so set and unset read
// it first and send it back whole; secrets go back blank, which keeps
// their stored value.
func (a *app) varsCmd(path, what string, pos []string, secret bool) error {
	sub := "list"
	if len(pos) > 0 {
		sub, pos = pos[0], pos[1:]
	}
	var cur struct {
		Env []envVarOut `json:"env"`
	}
	if err := a.c.do("GET", path, nil, &cur); err != nil {
		return err
	}
	switch sub {
	case "list", "ls", "show":
		if a.json {
			return a.printJSON(cur.Env)
		}
		if len(cur.Env) == 0 {
			fmt.Fprintf(a.out, "No variables on %s.\n", what)
			return nil
		}
		w := a.table("KEY", "VALUE")
		for _, v := range cur.Env {
			val := v.Value
			if v.Masked {
				val = "(secret)"
			}
			fmt.Fprintf(w, "%s\t%s\n", v.Key, val)
		}
		return w.Flush()
	case "set", "unset":
	default:
		return usageErr("vars takes list, set KEY=VALUE... or unset KEY...")
	}
	if len(pos) == 0 {
		return usageErr("vars %s needs at least one %s", sub, map[string]string{"set": "KEY=VALUE", "unset": "KEY"}[sub])
	}
	next := []map[string]any{}
	index := map[string]int{}
	for _, v := range cur.Env {
		item := map[string]any{"key": v.Key, "secret": v.Masked}
		if !v.Masked {
			item["value"] = v.Value
		} else {
			item["value"] = "" // blank keeps the stored secret
		}
		index[v.Key] = len(next)
		next = append(next, item)
	}
	var keys []string
	for _, arg := range pos {
		if sub == "set" {
			k, v, ok := strings.Cut(arg, "=")
			if !ok || k == "" {
				return usageErr("%q isn't KEY=VALUE", arg)
			}
			item := map[string]any{"key": k, "value": v, "secret": secret}
			if i, ok := index[k]; ok {
				next[i] = item
			} else {
				index[k] = len(next)
				next = append(next, item)
			}
			keys = append(keys, k)
			continue
		}
		i, ok := index[arg]
		if !ok {
			return notFoundErr("", "%s has no variable %s", what, arg)
		}
		next[i] = nil
		keys = append(keys, arg)
	}
	out := []map[string]any{}
	for _, item := range next {
		if item != nil {
			out = append(out, item)
		}
	}
	var res any
	if err := a.c.do("PUT", path, map[string]any{"env": out}, &res); err != nil {
		return err
	}
	verb := "Set"
	if sub == "unset" {
		verb = "Removed"
	}
	return a.done(res, "%s %s on %s; what runs there redeploys with it", verb, strings.Join(keys, ", "), what)
}
