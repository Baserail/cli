// brctl is Baserail's command-line tool: databases and storage from your terminal, scripts and CI.
//
//	brctl login                       # paste a token from Account → API tokens
//	brctl db list
//	brctl db create orders --plan small --allow 41.58.10.20 --wait
//	brctl db url orders               # the connection string
//	brctl db psql orders              # open psql
//	brctl bucket create acme-uploads
//	brctl bucket key acme-uploads app >> .env
//	brctl mcp login                   # then {"command": "brctl", "args": ["mcp"]} in an AI client
//
// Settings: BASERAIL_TOKEN and BASERAIL_API override the saved login
// (~/.config/baserail/config.json). Every command takes --json.
package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
)

// defaultAPI is where brctl goes when neither its config file nor
// BASERAIL_API names an API. Builds for another domain set it with
// -ldflags "-X main.defaultAPI=https://app.example.com".
var defaultAPI = "https://app.baserail.dev"

// version is set at release: -ldflags "-X main.version=1.2.3" (.goreleaser.yml, from the v1.2.3 tag).
var version = "dev"

type config struct {
	API   string    `json:"api"`
	Token string    `json:"token"`
	Team  string    `json:"team,omitempty"` // default team slug
	MCP   *mcpLogin `json:"mcp,omitempty"`  // brctl mcp login
	// Context: the project and environment brctl project use / env use chose.
	Context *savedContext `json:"context,omitempty"`
}

func configPath() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = filepath.Join(os.Getenv("HOME"), ".config")
	}
	return filepath.Join(dir, "baserail", "config.json")
}

func loadConfig() config {
	var c config
	if b, err := os.ReadFile(configPath()); err == nil {
		_ = json.Unmarshal(b, &c)
	}
	if v := os.Getenv("BASERAIL_TOKEN"); v != "" {
		c.Token = v
	}
	if v := os.Getenv("BASERAIL_API"); v != "" {
		c.API = v
	}
	if c.API == "" {
		c.API = defaultAPI
	}
	c.API = strings.TrimRight(c.API, "/")
	return c
}

func saveConfig(c config) error {
	p := configPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	return os.WriteFile(p, b, 0o600)
}

// ---- API shapes (the fields brctl shows) ----

type team struct {
	Slug string `json:"slug"`
	Name string `json:"name"`
	Role string `json:"role"`
}

type database struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Plan       string   `json:"plan"`
	HA         bool     `json:"ha"`
	Region     string   `json:"region"`
	Host       string   `json:"host"`
	Port       int      `json:"port"`
	PoolerPort *int     `json:"poolerPort"`
	AllowList  []string `json:"allowList"`
	Status     string   `json:"status"`
	Message    string   `json:"statusMessage"`
	Changing   bool     `json:"changing"`
	CreatedAt  string   `json:"createdAt"`
	ExpiresAt  *string  `json:"expiresAt,omitempty"`
}

type credentials struct {
	URI       string `json:"uri"`
	PooledURI string `json:"pooledUri"`
	ReadURI   string `json:"readUri"`
}

// ---- commands ----

type app struct {
	c    *client
	json bool
	team string
	yes  bool // --yes: skip confirmations

	projectFlag string // --project: the project for this command
	envFlag     string // --environment: the environment for this command
	out         io.Writer
	cmd         string // the command being run, e.g. "db create", for hints

	errOut      io.Writer // prompts and progress (default stderr)
	in          io.Reader // answers to prompts (default stdin)
	inReader    *bufio.Reader
	interactive bool // a person can answer prompts
}

func newApp(out io.Writer) *app {
	cfg := loadConfig()
	return &app{
		c:    &client{cfg: cfg, http: &http.Client{Timeout: 60 * time.Second}},
		team: cfg.Team, out: out, errOut: os.Stderr, in: os.Stdin,
		interactive: isTerminal(os.Stdin) && isTerminal(os.Stderr),
	}
}

func main() {
	a := newApp(os.Stdout)
	err := a.run(os.Args[1:])
	os.Exit(report(os.Stderr, err, a.json, a.cmd))
}

// run runs one command line (tests use it).
func run(args []string, out io.Writer) error {
	return newApp(out).run(args)
}

func (a *app) run(args []string) error {
	// Global flags may come anywhere (until --).
	var rest []string
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--":
			rest = append(rest, args[i:]...)
			i = len(args)
		case args[i] == "--json":
			a.json = true
		case args[i] == "--yes" || args[i] == "-y":
			a.yes = true
		case args[i] == "--team" && i+1 < len(args):
			a.team = args[i+1]
			i++
		case args[i] == "--team":
			return usageErr("--team needs a team's slug (brctl teams lists them)")
		case strings.HasPrefix(args[i], "--team="):
			a.team = strings.TrimPrefix(args[i], "--team=")
		case (args[i] == "--project" || args[i] == "--environment") && i+1 < len(args):
			if args[i] == "--project" {
				a.projectFlag = args[i+1]
			} else {
				a.envFlag = args[i+1]
			}
			i++
		case args[i] == "--project" || args[i] == "--environment":
			return usageErr("%s needs a name", args[i])
		case strings.HasPrefix(args[i], "--project="):
			a.projectFlag = strings.TrimPrefix(args[i], "--project=")
		case strings.HasPrefix(args[i], "--environment="):
			a.envFlag = strings.TrimPrefix(args[i], "--environment=")
		default:
			rest = append(rest, args[i])
		}
	}
	a.cmd = strings.Join(helpPath(helpEntries(), rest), " ")
	if len(rest) == 0 {
		fmt.Fprint(a.out, usage)
		return nil
	}
	if rest[0] == "--version" || rest[0] == "-v" {
		rest[0] = "version"
	}
	if wantsHelp(rest) {
		return a.help(rest)
	}
	switch rest[0] {
	case "login":
		return a.login(rest[1:])
	case "logout":
		return a.logout(rest[1:])
	case "teams":
		return a.teams()
	case "team":
		return a.teamCmd(rest[1:])
	case "regions":
		return a.regions()
	case "approvals":
		return a.approvals(rest[1:])
	case "activity":
		return a.activityCmd(rest[1:])
	case "pulse":
		return a.pulseCmd(rest[1:])
	case "prices":
		return a.pricesCmd(rest[1:])
	case "uptime":
		return a.uptimeCmd(rest[1:])
	case "project", "projects":
		return a.projectCmd(rest[1:])
	case "env", "envs", "environment", "environments":
		return a.envCmd(rest[1:])
	case "deploy", "deploys", "deployment", "deployments":
		return a.deployCmd(rest[1:])
	case "logs":
		return a.logsCmd(rest[1:])
	case "traces":
		return a.tracesCmd(rest[1:])
	case "trace":
		return a.traceCmd(rest[1:])
	case "domains":
		return a.domainsCmd(rest[1:])
	case "currencies":
		return a.currenciesCmd()
	case "billing":
		return a.billingCmd(rest[1:])
	case "topup":
		return a.topupCmd(rest[1:])
	case "migrate":
		return a.migrateCmd(rest[1:])
	case "token", "whoami":
		return a.token()
	case "db", "dbs", "databases":
		return a.db(rest[1:])
	case "bucket", "buckets", "storage":
		return a.bucket(rest[1:])
	case "site", "sites":
		return a.site(rest[1:])
	case "sandbox", "sandboxes":
		return a.sandbox(rest[1:])
	case "mcp":
		return a.mcp(rest[1:])
	case "completion":
		return a.completion(rest[1:])
	case "__names":
		return a.names(rest[1:])
	case "version":
		if a.json {
			return a.printJSON(map[string]string{"version": version, "api": a.c.cfg.API})
		}
		fmt.Fprintln(a.out, "brctl", version)
		return nil
	}
	return &cliError{Code: exitUsage, Msg: fmt.Sprintf("unknown command %q", rest[0]), Hint: "brctl help lists the commands"}
}

const usage = `brctl: Baserail from your terminal

  brctl login [--token T] [--api URL]   save a token (Account → API tokens in the console); --token - reads it from stdin
  brctl logout [--local]                revoke the saved token on the server and forget it (--local: only forget it here)
  brctl teams
  brctl token                           what this token may do and which databases it reaches
  brctl regions                         where new databases can run, with the default marked
  brctl approvals [list|show ID|approve ID|reject ID]   changes an AI client asked for, waiting for a person (approve in the console)
  brctl activity [--limit N] [--category all|databases|access|storage|team|billing] [--database NAME]
  brctl pulse [--range 1h|24h]            every database's latest CPU, memory, connections and storage
  brctl prices                            the team's plan prices
  brctl uptime [list|create NAME --target URL|host:port [--accept success|responding|exact]|show|update|delete|share]   uptime monitors
                                        --accept responding counts any answer below 500 as up (for an address that needs a sign-in)
  brctl billing [daily [--month YYYY-MM]|country CODE|auto-topup|spending-alerts]   balance and billing settings
  brctl topup [create AMOUNT|show REF|pay REF|check REF|cancel REF]   top-ups, paid online (pay opens the checkout)
  brctl migrate [check|create NAME --plan PLAN --allow IP[,IP...]]   move a database in (--env SOURCE_DATABASE_URL)

` + projectUsage + `
` + envUsage + `
` + deployUsage + `
` + observeUsage + `
  brctl team members                    the team's members and pending invites
  brctl team invite EMAIL [--role member|viewer|billing|owner]   invite someone by email (owners only)
  brctl team role EMAIL ROLE            change a member's role: owner, member, viewer or billing
  brctl team remove EMAIL               take someone off the team (asks first; --yes skips that)
  brctl team uninvite EMAIL             cancel a pending invite

  brctl db list
  brctl db create NAME --plan dev|small|medium|large|xl|2xl --allow IP[,IP...] [--ha] [--region R] [--version 15-19] [--wait]
                                        it goes in the project in use (--project NAME), and the environment in use if you picked one
  brctl db versions                     the PostgreSQL versions a new database can be created on
  brctl db show NAME
  brctl db copy NAME NEW-NAME [--plan dev] [--sleep-after MIN] [--expires 3d] [--reuse] [--wait]
                                        a copy as of now, e.g. for a pull request; --expires deletes it by itself
  brctl db expire NAME 3d|12h|off       delete it by itself after that long (or never)
` + previewUsage + `  brctl db copy NAME NEW-NAME --from-copy [--region ID]   restore from the backup copy kept elsewhere (disaster recovery)
  brctl db url NAME [--pooled|--read]   print the connection string (pooled, or read-only)
  brctl db psql NAME [--pooled]         open psql
  brctl db rotate-password NAME         a new password for the app user; the old one stops working within seconds (asks first)
  brctl db allow NAME (--add IP | --remove IP)
  brctl db resize NAME PLAN             move to another plan: dev, small, medium, large, xl or 2xl (Postgres restarts once; asks first)
  brctl db backups NAME
  brctl db backup-now NAME              a full backup now, besides the daily one (up to 4 a day)
  brctl db logs NAME [--since 1h] [--problems|--slow] [--search TEXT] [--user U] [--app A] [--limit 100]
                                        PostgreSQL's log, oldest first; --since 15m, 1h, 6h, 24h, 3d, 7d, 14d or 30d
  brctl db metrics NAME [--range 24h]   CPU, memory, disk, connections and more: the latest value of each (--range 1h, 24h, 7d, 30d)
  brctl db users NAME
  brctl db extensions NAME
  brctl db extension NAME EXTENSION on|off
  brctl db replicas NAME N              read replicas (0 removes them); each costs the plan's price
  brctl db disk NAME GB                 grow the disk beyond the plan's (steps of 5 GB); extra GB are charged monthly
  brctl db standby NAME on|off          a standby on another server that takes over if the primary fails
  brctl db failover NAME                test a failover: move the database onto its standby (asks first)
  brctl db export NAME [-o FILE]        download a full copy (pg_dump, custom format); restore with pg_restore
  brctl db upgrade NAME [--to N]        move to a newer PostgreSQL (backs up first; a few minutes offline; asks first)
  brctl db sleep NAME                   stop it; keeps its data and isn't charged; wakes when an app connects
  brctl db wake NAME [--wait]           start it now, without waiting for a connection
  brctl db auto-sleep NAME MINUTES|off  sleep after that long with no connections
  brctl db mark-deploy NAME LABEL       mark a deploy (from CI) so query insights compare before and after
  brctl db sql NAME "SQL" [--limit N]   run one read-only statement (a page of rows, 5 seconds at most)
  brctl db explain NAME "SQL" [--analyze]  the planner's plan for a query that reads
  brctl db queries NAME                  the database's saved queries (the team's, from the console or Ask)
  brctl db query NAME QUERY [--limit N]  run a saved query, by name
  brctl db save-query NAME QUERY "SQL"   save a read-only query by name (replaces one of that name)
  brctl db forget-query NAME QUERY       delete a saved query
  brctl db schema NAME                  tables, their size and estimated rows (--json for columns and indexes)
  brctl db health NAME                  unused and duplicate indexes, dead rows, wraparound, sequences running out
  brctl db propose NAME "SQL" [--title T] [--file FILE] [--wait]   try a schema/data change on a copy first
  brctl db proposals NAME               proposed changes and how their trials went
  brctl db proposal NAME ID             one proposed change, its trial locks/plans and outcome
  brctl db approve-proposal NAME ID     apply a tried change for real (asks first)
  brctl db reject-proposal NAME ID      drop a proposed change (asks first)
  brctl db restore-proofs NAME          recent restore drills and whether they passed
  brctl db test-restore NAME            run a restore drill of the latest backup now
  brctl db insights NAME [--range 24h]   slowest and heaviest queries
  brctl db insights-history NAME [--range 24h] [--order total|mean|calls] [--limit N]
  brctl db insights-regressions NAME [--marker ID|--since TIME]
  brctl db insights-waits NAME [--range 24h]
  brctl db insights-plans NAME [--range 24h]
  brctl db insights-query NAME QUERY-ID [--range 24h] [--user USER]
  brctl db insights-query-plans NAME QUERY-ID [--range 24h]
  brctl db maintenance NAME             upcoming maintenance on the database
  brctl db maintenance-window NAME [show|set --day DAY [--hour H]|off]
                                       the hour is in the region's time zone (Africa/Lagos), not UTC
  brctl db schema-stats NAME --table TABLE   column statistics for one table
  brctl db drains NAME                  log drains (https, datadog, betterstack, syslog, bucket)
  brctl db drain-create NAME --kind KIND [--url URL|--bucket NAME] [--api-key-env VAR] [--problems]
  brctl db drain-delete NAME ID         stop a log drain (asks first)
  brctl db drain-test NAME ID           send a test message through a log drain
  brctl db migration NAME [show|cutover|retry|cancel]   a database being moved in: sync status, cut over, retry or cancel
  brctl db delete NAME                  delete it (asks you to type its name; --yes skips that)
  brctl db deleted                      deleted databases whose backups can still be restored
  brctl db restore-deleted NAME|ID [--name NEW] [--plan P] [--allow IP[,IP...]]
                                        bring a deleted database back from its latest backup, as a new database (owners only)
` + dbDumpsUsage + `
` + bucketUsage + bucketFilesUsage + `
` + siteUsage + `
` + sandboxUsage + `
` + mcpUsage + `
  brctl completion bash|zsh|fish        print a shell completion script (see brctl completion --help)
  brctl version

` + consoleOnlyHelp + `
` + globalHelp + `
` + exitCodesHelp

const globalHelp = `Every command takes:
  --team SLUG   the team (default: your only team, or the one saved at login)
  --project NAME       the project (default: the one brctl project use saved, or the team's only project)
  --environment NAME   the environment (default: the one brctl env use saved, or Production)
  --json        machine-readable output on stdout; errors as {"error": {...}} on stderr
  --yes, -y     don't ask before something that can't be undone (needed when there's no terminal)
  --help, -h    help for the command, e.g. brctl db create --help
BASERAIL_TOKEN and BASERAIL_API override the saved login.
`

func (a *app) login(args []string) error {
	fs := newFlags("login")
	token := fs.String("token", "", "API token (brt_...); - reads it from stdin")
	apiURL := fs.String("api", "", "Baserail's address (default "+defaultAPI+")")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg := a.c.cfg
	if *apiURL != "" {
		u, err := url.Parse(*apiURL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return usageErr("--api %q isn't an address like %s", *apiURL, defaultAPI)
		}
		if u.Scheme == "http" && !isLocalHost(u.Hostname()) {
			return usageErr("--api %s would send your token unencrypted; use https://", *apiURL)
		}
		cfg.API = strings.TrimRight(*apiURL, "/")
	}
	if *token == "" || *token == "-" {
		if *token == "" {
			fmt.Fprint(a.errw(), "Paste an API token (Account → API tokens in the console): ")
		}
		line, _ := a.reader().ReadString('\n')
		*token = strings.TrimSpace(line)
	}
	if !strings.HasPrefix(*token, "brt_") {
		return &cliError{Code: exitUsage, Msg: "that doesn't look like a Baserail API token (they start with brt_)",
			Hint: "make one in the console under Account → API tokens, then brctl login --token brt_..."}
	}
	cfg.Token = *token
	a.c.cfg = cfg
	teams, err := a.listTeams()
	if err != nil {
		return fmt.Errorf("checking the token with %s: %w", cfg.API, err)
	}
	if len(teams) == 1 {
		cfg.Team = teams[0].Slug
	}
	saved := loadSaved()
	saved.API, saved.Token, saved.Team = cfg.API, cfg.Token, cfg.Team
	if err := saveConfig(saved); err != nil {
		return err
	}
	return a.done(map[string]any{"api": cfg.API, "teams": len(teams), "team": cfg.Team, "config": configPath()},
		"Logged in to %s. Teams: %d. Saved to %s", cfg.API, len(teams), configPath())
}

func isLocalHost(h string) bool {
	return h == "localhost" || h == "127.0.0.1" || h == "::1" || strings.HasSuffix(h, ".localhost")
}

// logout revokes the saved token on the server, then forgets it. --local
// only forgets it (a token shared with CI keeps working there).
func (a *app) logout(args []string) error {
	fs := newFlags("logout")
	local := fs.Bool("local", false, "forget the token here without revoking it")
	if err := fs.Parse(args); err != nil {
		return err
	}
	saved := loadSaved()
	envNote := ""
	if os.Getenv("BASERAIL_TOKEN") != "" {
		envNote = " BASERAIL_TOKEN is still set in your environment: unset it too."
	}
	if saved.Token == "" {
		return a.done(map[string]any{"loggedOut": true, "revoked": false}, "Not logged in.%s", envNote)
	}
	revoked, revokeErr := false, error(nil)
	if !*local {
		c := *a.c
		c.cfg.Token, c.cfg.API = saved.Token, or(saved.API, a.c.cfg.API)
		if os.Getenv("BASERAIL_API") != "" {
			c.cfg.API = a.c.cfg.API
		}
		revokeErr = c.do("DELETE", "/api/v1/me/token", nil, nil)
		var ae *apiError
		if errors.As(revokeErr, &ae) && ae.Status == http.StatusUnauthorized {
			revokeErr = nil // already revoked or expired
		}
		revoked = revokeErr == nil
	}
	saved.Token, saved.Team = "", ""
	if err := saveConfig(saved); err != nil {
		return err
	}
	if revokeErr != nil {
		ce := classify(revokeErr, "logout")
		return &cliError{Code: ce.Code, err: revokeErr,
			Msg:  "forgot the token here, but couldn't revoke it on the server: " + ce.Msg,
			Hint: "revoke it in the console (Account → API tokens) so it stops working everywhere"}
	}
	if *local {
		return a.done(map[string]any{"loggedOut": true, "revoked": false}, "Logged out here; the token still works elsewhere (revoke it in Account → API tokens).%s", envNote)
	}
	return a.done(map[string]any{"loggedOut": true, "revoked": revoked}, "Logged out; the token is revoked.%s", envNote)
}

func (a *app) listTeams() ([]team, error) {
	var out struct {
		Teams []team `json:"teams"`
	}
	err := a.c.do("GET", "/api/v1/teams", nil, &out)
	return out.Teams, err
}

func (a *app) teams() error {
	teams, err := a.listTeams()
	if err != nil {
		return err
	}
	if a.json {
		return a.printJSON(teams)
	}
	w := a.table("SLUG", "NAME", "ROLE")
	for _, t := range teams {
		fmt.Fprintf(w, "%s\t%s\t%s\n", t.Slug, t.Name, t.Role)
	}
	return w.Flush()
}

// teamSlug: --team, the saved team, or the only team.
func (a *app) teamSlug() (string, error) {
	if a.team != "" {
		return a.team, nil
	}
	teams, err := a.listTeams()
	if err != nil {
		return "", err
	}
	if len(teams) == 1 {
		return teams[0].Slug, nil
	}
	return "", &cliError{Code: exitUsage, Msg: fmt.Sprintf("you're in %d teams; say which with --team SLUG", len(teams)), Hint: "brctl teams lists them; brctl login saves one when you're in only one"}
}

func (a *app) databases() ([]database, error) {
	slug, err := a.teamSlug()
	if err != nil {
		return nil, err
	}
	var out struct {
		Databases []database `json:"databases"`
	}
	err = a.c.do("GET", "/api/v1/teams/"+url.PathEscape(slug)+"/databases", nil, &out)
	return out.Databases, err
}

// find resolves a database by name (or id) in the team.
func (a *app) find(name string) (database, error) {
	dbs, err := a.databases()
	if err != nil {
		return database{}, err
	}
	for _, d := range dbs {
		if d.Name == name || d.ID == name {
			return d, nil
		}
	}
	return database{}, notFoundErr("brctl db list shows the team's databases; add --team SLUG for another team's", "no database called %q", name)
}

func (a *app) db(args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	sub, args := args[0], args[1:]
	needName := func() (string, []string, error) {
		if len(args) == 0 || strings.HasPrefix(args[0], "-") {
			return "", nil, usageErr("brctl db %s needs a database name", sub)
		}
		return args[0], args[1:], nil
	}
	switch sub {
	case "list", "ls":
		dbs, err := a.databases()
		if err != nil {
			return err
		}
		if a.json {
			return a.printJSON(dbs)
		}
		w := a.table("NAME", "STATUS", "PLAN", "REGION", "ENDPOINT")
		for _, d := range dbs {
			plan := d.Plan
			if d.HA {
				plan += "+standby"
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s:%d\n", d.Name, status(d), plan, d.Region, d.Host, d.Port)
		}
		return w.Flush()
	case "create":
		return a.create(args)
	case "versions":
		return a.versions()
	case "preview", "previews":
		return a.preview(args)
	case "deleted":
		return a.deletedDatabases()
	case "restore-deleted", "undelete":
		return a.restoreDeleted(args)
	}
	name, rest, err := needName()
	if err != nil {
		return err
	}
	d, err := a.find(name)
	if err != nil {
		return err
	}
	id := "/api/v1/databases/" + d.ID
	if ok, err := a.dbDumps(sub, d, id, rest); ok {
		return err
	}
	if ok, err := a.dbMore(sub, d, id, rest); ok {
		return err
	}
	switch sub {
	case "copy":
		if len(rest) == 0 || strings.HasPrefix(rest[0], "-") {
			return usageErr("usage: brctl db copy NAME NEW-NAME [--plan dev] [--sleep-after MINUTES] [--expires 3d] [--reuse] [--from-copy [--region ID]] [--wait]")
		}
		newName := rest[0]
		fs := newFlags("copy")
		plan := fs.String("plan", "", "plan for the copy (default: the original's); any plan works")
		sleepAfter := fs.Int("sleep-after", 0, "let the copy sleep after this many idle minutes (15 or more)")
		wait := fs.Bool("wait", false, "wait until it's ready, then print the connection string")
		fromCopy := fs.Bool("from-copy", false, "restore from the backup copy kept elsewhere, to its latest copied point (when the original's region is down)")
		region := fs.String("region", "", "region for the new database (another region only with --from-copy)")
		expires := fs.String("expires", "", "delete the copy by itself after this long, e.g. 12h, 3d (up to 90d)")
		reuse := fs.Bool("reuse", false, "if NEW-NAME already exists, use it (extending --expires) instead of failing: for CI re-runs")
		if err := fs.Parse(rest[1:]); err != nil {
			return err
		}
		hours := 0
		if *expires != "" {
			h, err := parseHours(*expires)
			if err != nil {
				return err
			}
			hours = h
		}
		if *reuse {
			if existing, err := a.find(newName); err == nil {
				if hours > 0 {
					if err := a.c.do("PUT", "/api/v1/databases/"+existing.ID+"/expiry", map[string]any{"expiresInHours": hours}, &existing); err != nil {
						return err
					}
				}
				if *wait {
					return a.waitReady(existing, "Using")
				}
				if a.json {
					return a.printJSON(existing)
				}
				fmt.Fprintf(a.out, "%s already exists; using it%s\n", existing.Name, expiryNote(existing))
				return nil
			}
		}
		body := map[string]any{"name": newName}
		if hours > 0 {
			body["expiresInHours"] = hours
		}
		if *fromCopy {
			body["fromCopy"] = true
		}
		if *region != "" {
			body["region"] = *region
		}
		if *plan != "" {
			body["plan"] = *plan
		}
		if *sleepAfter != 0 {
			body["sleepAfterMinutes"] = *sleepAfter
		}
		var cp database
		if err := a.c.do("POST", id+"/restore", body, &cp); err != nil {
			return err
		}
		if !*wait {
			if a.json {
				return a.printJSON(cp)
			}
			if *fromCopy {
				fmt.Fprintf(a.out, "Restoring %s from its backup copy to %s in %s (a few minutes)\n", d.Name, cp.Name, cp.Region)
				return nil
			}
			fmt.Fprintf(a.out, "Copying %s to %s (a fresh backup first, then a restore; a few minutes)%s\n", d.Name, cp.Name, expiryNote(cp))
			return nil
		}
		return a.waitReady(cp, "Copying "+d.Name+" to")
	case "show", "get":
		if a.json {
			return a.printJSON(d)
		}
		w := a.table("FIELD", "VALUE")
		fmt.Fprintf(w, "Name\t%s\nStatus\t%s\nPlan\t%s\nStandby\t%v\nRegion\t%s\nEndpoint\t%s:%d\n", d.Name, status(d), d.Plan, d.HA, d.Region, d.Host, d.Port)
		if d.PoolerPort != nil {
			fmt.Fprintf(w, "Pooler\t%s:%d\n", d.Host, *d.PoolerPort)
		}
		fmt.Fprintf(w, "Allowed\t%s\nID\t%s\n", strings.Join(d.AllowList, ", "), d.ID)
		if d.ExpiresAt != nil {
			fmt.Fprintf(w, "Expires\t%s (deletes itself)\n", *d.ExpiresAt)
		}
		return w.Flush()
	case "expire":
		if len(rest) == 0 {
			return usageErr("usage: brctl db expire NAME DURATION|off, e.g. 3d or 12h")
		}
		body := map[string]any{"expiresInHours": nil}
		if rest[0] != "off" {
			h, err := parseHours(rest[0])
			if err != nil {
				return err
			}
			body["expiresInHours"] = h
		}
		if err := a.c.do("PUT", id+"/expiry", body, &d); err != nil {
			return err
		}
		if a.json {
			return a.printJSON(d)
		}
		if d.ExpiresAt == nil {
			fmt.Fprintf(a.out, "%s will no longer delete itself\n", d.Name)
		} else {
			fmt.Fprintf(a.out, "%s deletes itself at %s (restorable from Recently deleted for 30 days after)\n", d.Name, *d.ExpiresAt)
		}
		return nil
	case "url", "uri":
		var c credentials
		if err := a.c.do("GET", id+"/credentials", nil, &c); err != nil {
			return err
		}
		if hasFlag(rest, "--pooled") {
			if c.PooledURI == "" {
				return &cliError{Code: exitError, Msg: "connection pooling is off for " + d.Name, Hint: "turn pooling on in the console (the database's Connect tab), or leave out --pooled"}
			}
			fmt.Fprintln(a.out, c.PooledURI)
			return nil
		}
		if hasFlag(rest, "--read") {
			if c.ReadURI == "" {
				return &cliError{Code: exitError, Msg: d.Name + " has no read replicas", Hint: "add one with brctl db replicas " + d.Name + " 1"}
			}
			fmt.Fprintln(a.out, c.ReadURI)
			return nil
		}
		fmt.Fprintln(a.out, c.URI)
		return nil
	case "psql":
		var c credentials
		if err := a.c.do("GET", id+"/credentials", nil, &c); err != nil {
			return err
		}
		uri := c.URI
		if hasFlag(rest, "--pooled") && c.PooledURI != "" {
			uri = c.PooledURI
		}
		if _, err := exec.LookPath("psql"); err != nil {
			return &cliError{Code: exitError, Msg: "psql isn't installed here",
				Hint: "install the PostgreSQL client (macOS: brew install libpq; Debian/Ubuntu: apt install postgresql-client), or print the address with brctl db url " + d.Name}
		}
		cmd := exec.Command("psql", uri)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		return cmd.Run()
	case "allow":
		fs := newFlags("allow")
		add := fs.String("add", "", "IP or CIDR to allow")
		remove := fs.String("remove", "", "IP or CIDR to stop allowing")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		list := d.AllowList
		switch {
		case *add != "":
			list = append(list, *add)
		case *remove != "":
			var kept []string
			for _, ip := range list {
				if ip != *remove && ip != *remove+"/32" {
					kept = append(kept, ip)
				}
			}
			if len(kept) == len(list) {
				return fmt.Errorf("%s isn't on the allow-list", *remove)
			}
			list = kept
		default:
			if a.json {
				return a.printJSON(list)
			}
			fmt.Fprintln(a.out, strings.Join(list, "\n"))
			return nil
		}
		var out database
		if err := a.c.do("PUT", id+"/allow-list", map[string]any{"allowList": list}, &out); err != nil {
			return err
		}
		return a.done(out, "Allow-list for %s: %s (applies within a minute)", d.Name, strings.Join(out.AllowList, ", "))
	case "backup-now":
		var out struct {
			Name string `json:"name"`
		}
		if err := a.c.do("POST", id+"/backups", nil, &out); err != nil {
			return err
		}
		if a.json {
			return a.printJSON(out)
		}
		fmt.Fprintf(a.out, "Backing up %s: %s starts within a minute (brctl db backups %s)\n", d.Name, out.Name, d.Name)
		return nil
	case "backups":
		var out struct {
			Backups []struct {
				Name      string `json:"name"`
				StartedAt string `json:"startedAt"`
				StoppedAt string `json:"stoppedAt"`
				Phase     string `json:"phase"`
				Scheduled bool   `json:"scheduled"`
			} `json:"backups"`
			First string `json:"firstRecoverabilityPoint"`
		}
		if err := a.c.do("GET", id+"/backups", nil, &out); err != nil {
			return err
		}
		if a.json {
			return a.printJSON(out)
		}
		if out.First != "" {
			fmt.Fprintf(a.out, "Restorable to any moment from %s to now.\n\n", out.First)
		} else {
			fmt.Fprint(a.out, "No completed backup yet; the first starts when the database is ready.\n\n")
		}
		w := a.table("STARTED", "FINISHED", "STATUS", "KIND")
		for _, b := range out.Backups {
			kind := backupKind(b.Name, b.Scheduled)
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", b.StartedAt, or(b.StoppedAt, "—"), b.Phase, kind)
		}
		return w.Flush()
	case "users":
		var out struct {
			Users []struct {
				Name   string `json:"name"`
				Access string `json:"access"`
			} `json:"users"`
		}
		if err := a.c.do("GET", id+"/users", nil, &out); err != nil {
			return err
		}
		if a.json {
			return a.printJSON(out.Users)
		}
		w := a.table("USER", "ACCESS")
		fmt.Fprintln(w, "app\towner")
		for _, u := range out.Users {
			fmt.Fprintf(w, "%s\t%s\n", u.Name, u.Access)
		}
		return w.Flush()
	case "extensions":
		var out struct {
			Extensions []struct {
				Name    string `json:"name"`
				Title   string `json:"title"`
				Enabled bool   `json:"enabled"`
			} `json:"extensions"`
		}
		if err := a.c.do("GET", id+"/extensions", nil, &out); err != nil {
			return err
		}
		if a.json {
			return a.printJSON(out.Extensions)
		}
		w := a.table("EXTENSION", "ON")
		for _, e := range out.Extensions {
			on := ""
			if e.Enabled {
				on = "yes"
			}
			fmt.Fprintf(w, "%s\t%s\n", e.Name, on)
		}
		return w.Flush()
	case "extension":
		if len(rest) != 2 || (rest[1] != "on" && rest[1] != "off") {
			return usageErr("usage: brctl db extension NAME EXTENSION on|off")
		}
		if err := a.c.do("PUT", id+"/extensions/"+url.PathEscape(rest[0]), map[string]bool{"enabled": rest[1] == "on"}, nil); err != nil {
			return err
		}
		return a.done(map[string]any{"database": d.Name, "extension": rest[0], "enabled": rest[1] == "on"},
			"Switching %s %s for %s (a few seconds)", rest[0], rest[1], d.Name)
	case "replicas":
		if len(rest) != 1 {
			return usageErr("usage: brctl db replicas NAME N")
		}
		var n int
		if _, err := fmt.Sscan(rest[0], &n); err != nil || n < 0 {
			return usageErr("give a number of read replicas, 0 or more")
		}
		var out database
		if err := a.c.do("PUT", id+"/read-replicas", map[string]int{"count": n}, &out); err != nil {
			return err
		}
		if n == 0 {
			return a.done(out, "Removing %s's read replicas", d.Name)
		}
		return a.done(out, "%s will have %d read replica(s); its read-only address: brctl db url %s --read", d.Name, n, d.Name)
	case "disk":
		var gib int
		if len(rest) != 1 {
			return usageErr("usage: brctl db disk NAME GB")
		}
		if _, err := fmt.Sscan(strings.TrimSuffix(strings.ToUpper(rest[0]), "GB"), &gib); err != nil || gib <= 0 {
			return usageErr("give the new disk size in GB, e.g. 80")
		}
		if err := a.c.do("PUT", id+"/disk", map[string]int{"gib": gib}, nil); err != nil {
			return err
		}
		return a.done(map[string]any{"database": d.Name, "diskGB": gib}, "Growing %s's disk to %d GB; it stays online", d.Name, gib)
	case "standby":
		if len(rest) != 1 || (rest[0] != "on" && rest[0] != "off") {
			return usageErr("usage: brctl db standby NAME on|off")
		}
		if err := a.c.do("PUT", id+"/standby", map[string]bool{"enabled": rest[0] == "on"}, nil); err != nil {
			return err
		}
		res := map[string]any{"database": d.Name, "standby": rest[0] == "on"}
		if rest[0] == "on" {
			return a.done(res, "Adding a standby to %s; it's ready in a few minutes", d.Name)
		}
		return a.done(res, "Removing %s's standby", d.Name)
	case "export":
		fs := newFlags("export")
		file := fs.String("o", "", "where to save it (default: the export's file name, here)")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		return a.export(d.Name, id, *file)
	case "failover":
		if err := a.confirm(rest, "This moves "+d.Name+" onto its standby; connections drop for a few seconds", ""); err != nil {
			return err
		}
		if err := a.c.do("POST", id+"/failover", nil, nil); err != nil {
			return err
		}
		return a.done(map[string]any{"database": d.Name, "failover": true}, "Failing %s over to its standby; connections drop for a few seconds", d.Name)
	case "upgrade":
		var info struct {
			Current     int   `json:"current"`
			Available   []int `json:"available"`
			UpgradingTo int   `json:"upgradingTo"`
		}
		if err := a.c.do("GET", id+"/upgrade", nil, &info); err != nil {
			return err
		}
		if info.UpgradingTo != 0 {
			return a.done(info, "%s is upgrading from PostgreSQL %d to %d", d.Name, info.Current, info.UpgradingTo)
		}
		fs := newFlags("upgrade")
		to := fs.Int("to", 0, "the major version to move to")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		if *to == 0 && a.json {
			return a.printJSON(info)
		}
		if *to == 0 {
			if len(info.Available) == 0 {
				fmt.Fprintf(a.out, "%s is on PostgreSQL %d; there's no newer version it can move to\n", d.Name, info.Current)
				return nil
			}
			fmt.Fprintf(a.out, "%s is on PostgreSQL %d. Available: %v. Run brctl db upgrade %s --to N (test it on a copy first: brctl db copy)\n", d.Name, info.Current, info.Available, d.Name)
			return nil
		}
		if err := a.confirm(rest, fmt.Sprintf("This upgrades %s to PostgreSQL %d: a backup first, then a few minutes offline, and there's no going back", d.Name, *to), ""); err != nil {
			return err
		}
		if err := a.c.do("POST", id+"/upgrade", map[string]int{"to": *to}, nil); err != nil {
			return err
		}
		return a.done(map[string]any{"database": d.Name, "upgradingTo": *to}, "Upgrading %s to PostgreSQL %d: a backup first, then a few minutes offline. We'll email the team when it's done.", d.Name, *to)
	case "sql":
		if len(rest) == 0 {
			return usageErr(`usage: brctl db sql NAME "select …" [--limit N]`)
		}
		limit := 0
		var stmt []string
		for i := 0; i < len(rest); i++ {
			if rest[i] == "--limit" && i+1 < len(rest) {
				if _, err := fmt.Sscan(rest[i+1], &limit); err != nil {
					return usageErr("--limit takes a number")
				}
				i++
				continue
			}
			stmt = append(stmt, rest[i])
		}
		var out struct {
			Columns   []string    `json:"columns"`
			Rows      [][]*string `json:"rows"`
			Truncated bool        `json:"truncated"`
		}
		body := map[string]any{"sql": strings.Join(stmt, " ")}
		if limit > 0 {
			body["limit"] = limit
		}
		if err := a.c.do("POST", id+"/sql", body, &out); err != nil {
			return err
		}
		return a.printRows(out.Columns, out.Rows, out.Truncated)
	case "queries", "query", "save-query", "forget-query":
		return a.savedQueries(sub, id, rest)
	case "explain":
		if len(rest) == 0 {
			return usageErr(`usage: brctl db explain NAME "select …" [--analyze]`)
		}
		var stmt []string
		for _, r := range rest {
			if r != "--analyze" {
				stmt = append(stmt, r)
			}
		}
		var out struct {
			Plan []struct {
				Plan map[string]any `json:"Plan"`
			} `json:"plan"`
		}
		if err := a.c.do("POST", id+"/explain", map[string]any{"sql": strings.Join(stmt, " "), "analyze": hasFlag(rest, "--analyze")}, &out); err != nil {
			return err
		}
		if a.json {
			return a.printJSON(out.Plan)
		}
		for _, p := range out.Plan {
			printPlan(a.out, p.Plan, 0)
		}
		return nil
	case "schema":
		var out struct {
			Tables []struct {
				Schema  string `json:"schema"`
				Name    string `json:"name"`
				Kind    string `json:"kind"`
				EstRows int64  `json:"estRows"`
				Bytes   int64  `json:"bytes"`
			} `json:"tables"`
			Truncated bool `json:"truncated"`
		}
		if a.json {
			var raw any
			if err := a.c.do("GET", id+"/schema", nil, &raw); err != nil {
				return err
			}
			return a.printJSON(raw)
		}
		if err := a.c.do("GET", id+"/schema", nil, &out); err != nil {
			return err
		}
		w := a.table("TABLE", "KIND", "ROWS (EST.)", "SIZE")
		for _, t := range out.Tables {
			rows := "?"
			if t.EstRows >= 0 {
				rows = fmt.Sprint(t.EstRows)
			}
			fmt.Fprintf(w, "%s.%s\t%s\t%s\t%s\n", t.Schema, t.Name, t.Kind, rows, bytesWord(t.Bytes))
		}
		return w.Flush()
	case "health":
		var out struct {
			Findings []struct {
				Severity string `json:"severity"`
				Summary  string `json:"summary"`
				Detail   string `json:"detail"`
				Fix      string `json:"fix"`
			} `json:"findings"`
		}
		if err := a.c.do("GET", id+"/health", nil, &out); err != nil {
			return err
		}
		if a.json {
			return a.printJSON(out.Findings)
		}
		if len(out.Findings) == 0 {
			fmt.Fprintf(a.out, "Nothing to fix in %s.\n", d.Name)
			return nil
		}
		for _, f := range out.Findings {
			fmt.Fprintf(a.out, "%s  %s\n  %s\n", strings.ToUpper(f.Severity), f.Summary, f.Detail)
			if f.Fix != "" {
				fmt.Fprintf(a.out, "  Fix: %s\n", f.Fix)
			}
			fmt.Fprintln(a.out)
		}
		return nil
	case "mark-deploy", "mark":
		if len(rest) == 0 || strings.TrimSpace(strings.Join(rest, " ")) == "" {
			return usageErr("usage: brctl db mark-deploy NAME LABEL   e.g. brctl db mark-deploy orders \"v1.4.2 ($GITHUB_SHA)\"")
		}
		var m struct {
			ID int64 `json:"id"`
		}
		if err := a.c.do("POST", id+"/markers", map[string]string{"label": strings.Join(rest, " ")}, &m); err != nil {
			return err
		}
		return a.done(m, "Marked %q on %s; query insights compare queries before and after it", strings.Join(rest, " "), d.Name)
	case "sleep":
		if err := a.c.do("POST", id+"/sleep", nil, nil); err != nil {
			return err
		}
		return a.done(map[string]any{"database": d.Name, "sleeping": true}, "%s is going to sleep; it wakes when an app connects (or: brctl db wake %s)", d.Name, d.Name)
	case "wake":
		if err := a.c.do("POST", id+"/wake", nil, nil); err != nil {
			return err
		}
		if !hasFlag(rest, "--wait") {
			return a.done(map[string]any{"database": d.Name, "waking": true}, "Waking %s: it answers in about 20 seconds", d.Name)
		}
		fmt.Fprintf(a.errw(), "Waking %s", d.Name)
		for i := 0; i < 60; i++ {
			time.Sleep(5 * time.Second)
			fmt.Fprint(a.errw(), ".")
			if err := a.c.do("GET", id, nil, &d); err != nil {
				return err
			}
			if d.Status == "ready" {
				fmt.Fprintln(a.errw(), " awake")
				if a.json {
					return a.printJSON(d)
				}
				return nil
			}
		}
		return fmt.Errorf("%s isn't awake after 5 minutes; check brctl db show %s", d.Name, d.Name)
	case "auto-sleep":
		if len(rest) != 1 {
			return usageErr("usage: brctl db auto-sleep NAME MINUTES|off")
		}
		minutes := 0
		if rest[0] != "off" {
			if _, err := fmt.Sscan(rest[0], &minutes); err != nil || minutes < 15 {
				return usageErr("give a number of minutes, 15 or more, or off")
			}
		}
		if err := a.c.do("PUT", id+"/auto-sleep", map[string]int{"afterMinutes": minutes}, nil); err != nil {
			return err
		}
		res := map[string]any{"database": d.Name, "afterMinutes": minutes}
		if minutes == 0 {
			return a.done(res, "%s won't sleep by itself", d.Name)
		}
		return a.done(res, "%s sleeps after %d minutes with no connections", d.Name, minutes)
	case "delete", "rm":
		if err := a.confirm(rest, "This deletes "+d.Name+" and everything in it (its off-site backups are kept for 30 days: brctl db restore-deleted)", d.Name); err != nil {
			return err
		}
		if err := a.c.do("DELETE", id, nil, nil); err != nil {
			return err
		}
		return a.done(map[string]any{"database": d.Name, "id": d.ID, "deleting": true}, "Deleting %s", d.Name)
	}
	return &cliError{Code: exitUsage, Msg: fmt.Sprintf("unknown command: brctl db %s", sub), Hint: "brctl db --help lists the database commands"}
}

func (a *app) create(args []string) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return usageErr("brctl db create needs a name, e.g. brctl db create orders --plan small --allow 41.58.10.20")
	}
	name := args[0]
	fs := newFlags("create")
	plan := fs.String("plan", "small", "dev, small, medium, large, xl or 2xl")
	allow := fs.String("allow", "", "comma-separated IPs or CIDR ranges allowed to connect")
	ha := fs.Bool("ha", false, "add a standby with automatic failover (doubles the price)")
	region := fs.String("region", "", "region id; the default region if empty")
	version := fs.Int("version", 0, "PostgreSQL major version, 15 to 19 (default: 18; see brctl db versions)")
	wait := fs.Bool("wait", false, "wait until it's ready, then print the connection string")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if *allow == "" {
		return usageErr("--allow is required: the IPs that may connect (your app's servers, your office)")
	}
	slug, err := a.teamSlug()
	if err != nil {
		return err
	}
	var allowList []string
	for _, ip := range strings.Split(*allow, ",") {
		if ip = strings.TrimSpace(ip); ip != "" {
			allowList = append(allowList, ip)
		}
	}
	var d database
	body := map[string]any{"name": name, "plan": *plan, "ha": *ha, "allowList": allowList}
	if err := a.placement(body); err != nil {
		return err
	}
	if *region != "" {
		body["region"] = *region
	}
	if *version != 0 {
		body["version"] = *version
	}
	if err := a.c.do("POST", "/api/v1/teams/"+url.PathEscape(slug)+"/databases", body, &d); err != nil {
		return err
	}
	if !*wait {
		if a.json {
			return a.printJSON(d)
		}
		fmt.Fprintf(a.out, "Creating %s (%s). It's usually ready within a few minutes: brctl db show %s\n", d.Name, d.Plan, d.Name)
		return nil
	}
	return a.waitReady(d, "Creating")
}

// waitReady polls until the database is ready, then prints its connection string.
func (a *app) waitReady(d database, doing string) error {
	fmt.Fprintf(a.errw(), "%s %s", doing, d.Name)
	deadline := time.Now().Add(15 * time.Minute)
	for d.Status != "ready" {
		if d.Status == "failed" {
			return &cliError{Code: exitError, Msg: fmt.Sprintf("%s didn't start: %s", d.Name, d.Message), Hint: "brctl db logs " + d.Name + " --problems may say why; brctl db show " + d.Name + " shows its state"}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s isn't ready after 15 minutes; check brctl db show %s", d.Name, d.Name)
		}
		time.Sleep(5 * time.Second)
		fmt.Fprint(a.errw(), ".")
		if err := a.c.do("GET", "/api/v1/databases/"+d.ID, nil, &d); err != nil {
			return err
		}
	}
	fmt.Fprintln(a.errw(), " ready")
	var c credentials
	if err := a.c.do("GET", "/api/v1/databases/"+d.ID+"/credentials", nil, &c); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(map[string]any{"database": d, "uri": c.URI})
	}
	fmt.Fprintln(a.out, c.URI)
	return nil
}

func status(d database) string {
	if d.Changing && d.Status == "ready" {
		return "ready (changing)"
	}
	return d.Status
}

func hasFlag(args []string, f string) bool {
	for _, a := range args {
		if a == f {
			return true
		}
	}
	return false
}

func or(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// versions lists the PostgreSQL versions on offer, newest first, marking
// the one a new database gets when --version isn't given.
func (a *app) versions() error {
	var out struct {
		Versions []struct {
			Version    int    `json:"version"`
			Default    bool   `json:"default"`
			Extensions string `json:"extensions"`
		} `json:"versions"`
	}
	if err := a.c.do("GET", "/api/v1/postgres-versions", nil, &out); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(out.Versions)
	}
	w := a.table("VERSION", "DEFAULT", "EXTENSIONS")
	for _, v := range out.Versions {
		def := ""
		if v.Default {
			def = "yes"
		}
		ext := "PostgreSQL's own"
		if v.Extensions == "full" {
			ext = "all (pgvector, PostGIS, pg_cron, ...)"
		}
		fmt.Fprintf(w, "%d\t%s\t%s\n", v.Version, def, ext)
	}
	return w.Flush()
}

func (a *app) table(cols ...string) *tabwriter.Writer {
	w := tabwriter.NewWriter(a.out, 0, 0, 3, ' ', 0)
	fmt.Fprintln(w, strings.Join(cols, "\t"))
	return w
}

// errw is where prompts and progress go: stderr, so stdout stays the result.
func (a *app) errw() io.Writer {
	if a.errOut == nil {
		return os.Stderr
	}
	return a.errOut
}

func (a *app) printJSON(v any) error {
	enc := json.NewEncoder(a.out)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// ---- exports ----

type export struct {
	ID        string `json:"id"`
	Status    string `json:"status"`
	SizeBytes int64  `json:"sizeBytes"`
	SHA256    string `json:"sha256"`
	FileName  string `json:"fileName"`
	Error     string `json:"error"`
	PGMajor   int    `json:"pgMajor"`
}

// export asks for an export (or follows the one being made), waits for it,
// downloads it and checks its checksum.
func (a *app) export(name, id, file string) error {
	var e export
	err := a.c.do("POST", id+"/exports", nil, &e)
	var ae *apiError
	if errors.As(err, &ae) && ae.Status == http.StatusConflict {
		var list struct {
			Exports []export `json:"exports"`
		}
		if err := a.c.do("GET", id+"/exports", nil, &list); err != nil {
			return err
		}
		found := false
		for _, x := range list.Exports {
			if x.Status == "pending" || x.Status == "running" {
				e, found = x, true
				break
			}
		}
		if !found {
			return err
		}
		fmt.Fprintf(a.errw(), "An export of %s is already being made; waiting for it\n", name)
	} else if err != nil {
		return err
	} else {
		fmt.Fprintf(a.errw(), "Exporting %s (the database keeps running)", name)
	}
	for e.Status == "pending" || e.Status == "running" {
		time.Sleep(5 * time.Second)
		fmt.Fprint(a.errw(), ".")
		var list struct {
			Exports []export `json:"exports"`
		}
		if err := a.c.do("GET", id+"/exports", nil, &list); err != nil {
			return err
		}
		for _, x := range list.Exports {
			if x.ID == e.ID {
				e = x
			}
		}
	}
	fmt.Fprintln(a.errw())
	if e.Status != "ready" {
		return &cliError{Code: exitError, Msg: "the export didn't finish: " + e.Error, Hint: "run brctl db export " + name + " again; if it fails again, email support"}
	}
	if file == "" {
		file = e.FileName
	}
	n, sum, err := a.c.download(id+"/exports/"+e.ID+"/download", file)
	if err != nil {
		return err
	}
	if e.SHA256 != "" && sum != e.SHA256 {
		_ = os.Remove(file)
		return fmt.Errorf("the download didn't arrive whole (checksum mismatch); run it again")
	}
	return a.done(map[string]any{"file": file, "bytes": n, "sha256": sum, "pgMajor": e.PGMajor},
		"Saved %s (%d bytes, SHA-256 checked)\nRestore it: pg_restore --no-owner --no-acl --dbname \"$DATABASE_URL\" %s", file, n, file)
}

// download streams a GET to file (through file.part, renamed when whole)
// and returns its size and SHA-256.
func (c *client) download(path, file string) (int64, string, error) {
	req, err := http.NewRequest("GET", c.cfg.API+path, nil)
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Authorization", "Bearer "+c.cfg.Token)
	req.Header.Set("User-Agent", "brctl/"+version)
	resp, err := (&http.Client{}).Do(req) // no timeout: a big database takes a while
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		e := &apiError{Status: resp.StatusCode}
		_ = json.NewDecoder(resp.Body).Decode(e)
		return 0, "", e
	}
	part := file + ".part"
	f, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return 0, "", err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), resp.Body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(part)
		return n, "", err
	}
	return n, hex.EncodeToString(h.Sum(nil)), os.Rename(part, file)
}

// parseHours reads a duration like 12h, 3d or 90m (rounded up to hours).
func parseHours(v string) (int, error) {
	bad := usageErr("%q isn't a duration like 12h or 3d", v)
	if len(v) < 2 {
		return 0, bad
	}
	n, err := strconv.Atoi(v[:len(v)-1])
	if err != nil || n <= 0 {
		return 0, bad
	}
	var h int
	switch v[len(v)-1] {
	case 'd':
		h = n * 24
	case 'h':
		h = n
	case 'm':
		h = (n + 59) / 60
	default:
		return 0, bad
	}
	if h > 90*24 {
		return 0, usageErr("%s is more than 90 days, the longest expiry", v)
	}
	return h, nil
}

func expiryNote(d database) string {
	if d.ExpiresAt == nil {
		return ""
	}
	return "; it deletes itself at " + *d.ExpiresAt
}

// printPlan writes an EXPLAIN (FORMAT JSON) plan as an indented tree.
func printPlan(w io.Writer, node map[string]any, depth int) {
	line := fmt.Sprint(node["Node Type"])
	if rel, ok := node["Relation Name"]; ok {
		line += " on " + fmt.Sprint(rel)
	}
	if idx, ok := node["Index Name"]; ok {
		line += " using " + fmt.Sprint(idx)
	}
	line += fmt.Sprintf("  (cost %v..%v rows %v", node["Startup Cost"], node["Total Cost"], node["Plan Rows"])
	if t, ok := node["Actual Total Time"]; ok {
		line += fmt.Sprintf("; actual %v ms, rows %v, loops %v", t, node["Actual Rows"], node["Actual Loops"])
	}
	line += ")"
	fmt.Fprintf(w, "%s%s\n", strings.Repeat("  ", depth), line)
	for _, k := range []string{"Index Cond", "Filter", "Join Filter", "Hash Cond"} {
		if v, ok := node[k]; ok {
			fmt.Fprintf(w, "%s  %s: %v\n", strings.Repeat("  ", depth), k, v)
		}
	}
	if plans, ok := node["Plans"].([]any); ok {
		for _, p := range plans {
			if child, ok := p.(map[string]any); ok {
				printPlan(w, child, depth+1)
			}
		}
	}
}

// bytesWord writes a size the way people say it: 12 MB.
func bytesWord(b int64) string {
	units := []string{"B", "KB", "MB", "GB", "TB"}
	f, i := float64(b), 0
	for f >= 1024 && i < len(units)-1 {
		f, i = f/1024, i+1
	}
	if i == 0 {
		return fmt.Sprintf("%d B", b)
	}
	return fmt.Sprintf("%.1f %s", f, units[i])
}

// token describes the API token brctl is using: what it may do and reach.
func (a *app) token() error {
	var t struct {
		Name      string   `json:"name"`
		Hint      string   `json:"hint"`
		Kind      string   `json:"kind"`
		Scopes    []string `json:"scopes"`
		Databases []struct {
			Name string `json:"name"`
			Team string `json:"team"`
		} `json:"databases"`
		ExpiresAt *time.Time `json:"expiresAt"`
	}
	if err := a.c.do("GET", "/api/v1/me/token", nil, &t); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(t)
	}
	access := "everything your role allows"
	if t.Scopes != nil {
		access = strings.Join(t.Scopes, ", ")
	}
	reach := "every database you can reach"
	if t.Databases != nil {
		var names []string
		for _, d := range t.Databases {
			names = append(names, d.Team+"/"+d.Name)
		}
		reach = strings.Join(names, ", ")
	}
	expires := "never"
	if t.ExpiresAt != nil {
		expires = t.ExpiresAt.Format("2 Jan 2006")
	}
	fmt.Fprintf(a.out, "Token     %s (%s…)\nKind      %s\nAccess    %s\nDatabases %s\nExpires   %s\n", t.Name, t.Hint, t.Kind, access, reach, expires)
	fmt.Fprintln(a.out, "Change what a token may do by making a new one in the console: Account → API tokens.")
	return nil
}

// printRows prints a page of rows as a table (or JSON), and how many.
func (a *app) printRows(cols []string, rows [][]*string, truncated bool) error {
	if a.json {
		return a.printJSON(map[string]any{"columns": cols, "rows": rows, "truncated": truncated})
	}
	w := a.table(cols...)
	for _, r := range rows {
		vals := make([]string, len(r))
		for i, v := range r {
			vals[i] = "NULL"
			if v != nil {
				vals[i] = strings.ReplaceAll(*v, "\n", " ")
			}
		}
		fmt.Fprintln(w, strings.Join(vals, "\t"))
	}
	if err := w.Flush(); err != nil {
		return err
	}
	more := ""
	if truncated {
		more = " (more not shown; add a LIMIT or --limit)"
	}
	fmt.Fprintf(a.errw(), "%d rows%s\n", len(rows), more)
	return nil
}

type savedQuery struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	SQL  string `json:"sql"`
}

// savedQueries: the database's saved queries (db queries, query, save-query, forget-query).
func (a *app) savedQueries(sub, id string, rest []string) error {
	var list struct {
		Queries []savedQuery `json:"queries"`
	}
	if err := a.c.do("GET", id+"/saved-queries", nil, &list); err != nil {
		return err
	}
	find := func(name string) (savedQuery, bool) {
		for _, q := range list.Queries {
			if strings.EqualFold(q.Name, name) {
				return q, true
			}
		}
		return savedQuery{}, false
	}
	switch sub {
	case "queries":
		if a.json {
			return a.printJSON(list.Queries)
		}
		if len(list.Queries) == 0 {
			fmt.Fprintln(a.out, `No saved queries. Save one: brctl db save-query NAME QUERY "select …"`)
			return nil
		}
		w := a.table("NAME", "SQL")
		for _, q := range list.Queries {
			fmt.Fprintf(w, "%s\t%s\n", q.Name, strings.Join(strings.Fields(q.SQL), " "))
		}
		return w.Flush()
	case "query":
		if len(rest) == 0 {
			return usageErr("usage: brctl db query NAME QUERY [--limit N]")
		}
		limit := 0
		var name []string
		for i := 0; i < len(rest); i++ {
			if rest[i] == "--limit" && i+1 < len(rest) {
				if _, err := fmt.Sscan(rest[i+1], &limit); err != nil {
					return usageErr("--limit takes a number")
				}
				i++
				continue
			}
			name = append(name, rest[i])
		}
		q, ok := find(strings.Join(name, " "))
		if !ok {
			return notFoundErr("brctl db queries DB lists them", "no saved query %q", strings.Join(name, " "))
		}
		body := map[string]any{"sql": q.SQL}
		if limit > 0 {
			body["limit"] = limit
		}
		var out struct {
			Columns   []string    `json:"columns"`
			Rows      [][]*string `json:"rows"`
			Truncated bool        `json:"truncated"`
		}
		if err := a.c.do("POST", id+"/sql", body, &out); err != nil {
			return err
		}
		return a.printRows(out.Columns, out.Rows, out.Truncated)
	case "save-query":
		if len(rest) < 2 {
			return usageErr(`usage: brctl db save-query NAME QUERY "select …"`)
		}
		body := map[string]any{"name": rest[0], "sql": strings.Join(rest[1:], " ")}
		if q, ok := find(rest[0]); ok {
			if err := a.c.do("PUT", id+"/saved-queries/"+q.ID, body, nil); err != nil {
				return err
			}
			return a.done(map[string]any{"name": rest[0], "replaced": true}, "Replaced the saved query %q", rest[0])
		}
		if err := a.c.do("POST", id+"/saved-queries", body, nil); err != nil {
			return err
		}
		return a.done(map[string]any{"name": rest[0], "replaced": false}, "Saved %q. Run it with: brctl db query DB %q", rest[0], rest[0])
	default: // forget-query
		if len(rest) == 0 {
			return usageErr("usage: brctl db forget-query NAME QUERY")
		}
		q, ok := find(strings.Join(rest, " "))
		if !ok {
			return notFoundErr("brctl db queries DB lists them", "no saved query %q", strings.Join(rest, " "))
		}
		if err := a.c.do("DELETE", id+"/saved-queries/"+q.ID, nil, nil); err != nil {
			return err
		}
		return a.done(map[string]any{"name": q.Name, "deleted": true}, "Deleted the saved query %q", q.Name)
	}
}

// backupKind says what made a backup, from its name (the worker names them),
// as the console does.
func backupKind(name string, scheduled bool) string {
	switch {
	case scheduled:
		return "daily"
	case strings.HasPrefix(name, "manual-"):
		return "backup-now"
	case strings.HasPrefix(name, "pre-upgrade-"):
		return "before upgrade"
	case strings.HasPrefix(name, "post-upgrade-"):
		return "after upgrade"
	case strings.HasPrefix(name, "fresh-for-"):
		return "before restore"
	}
	return "on demand"
}
