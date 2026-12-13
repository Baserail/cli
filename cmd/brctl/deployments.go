package main

import (
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Deployments: apps running in a project's environment, from an image or
// built from a GitHub repository; their builds, logs, links to databases
// and buckets, and custom domains.

const deployUsage = `  brctl deploy list                     the project's deployments (in every environment, or the one in use)
  brctl deploy create NAME --image IMAGE [--port 8080] [--type web|static|worker|mcp] [--size small|medium|large] [--replicas N] [--internal] [--health-path P] [--var KEY=VALUE]...
                                        run a container image in the environment in use; --internal gives it no public address
  brctl deploy build NAME --repo URL [--ref BRANCH] [--dockerfile PATH] [--port N] [--type T] [--internal] [--wait]
                                        build a GitHub repository and run it (makes the deployment the first time)
  brctl deploy show NAME                status, address, private name and variables
  brctl deploy update NAME [--image IMAGE] [--port N] [--size S] [--replicas N] [--internal|--public] [--health-path P]   change it and roll it out
  brctl deploy autoscale NAME --min N --max N [--cpu 70] [--memory 80]
                                        run between min and max copies by load: more when they're busy (CPU, and memory
                                        if set, above that % of what each copy asks for), fewer after 5 quiet minutes.
                                        Each copy costs the same as any copy, so the most it can cost is max copies
  brctl deploy autoscale NAME --off     back to its fixed number of copies (--replicas)
  brctl deploy scale-events NAME        recent changes in its number of copies, and why
  brctl deploy restart NAME             replace its copies one at a time, changing nothing
  brctl deploy rollback NAME [--build ID]   run an earlier successful build again (default: the one before the current image)
  brctl deploy logs NAME [--tail 200]   recent log lines from each of its copies
  brctl deploy builds NAME              its builds, newest first
  brctl deploy build-logs NAME BUILD-ID [--tail 200]   one build's log
  brctl deploy vars NAME [list|set KEY=VALUE...|unset KEY...] [--secret]   its own variables, which win over the environment's and project's
  brctl deploy link NAME (--database DB | --bucket BUCKET) [--read-only] [--prefix P_]   give it DATABASE_URL and PG* (or S3_* and AWS_*) that stay current
  brctl deploy links NAME               the databases and buckets linked to it
  brctl deploy unlink NAME LINK-ID      remove a link; its variables go at the next deploy (asks first)
  brctl deploy domains NAME             its custom domains, and the DNS records each needs
  brctl deploy domain-add NAME DOMAIN   serve it on your own domain; prints the CNAME and TXT records to make
  brctl deploy domain-check NAME DOMAIN   check a domain's DNS records again now
  brctl deploy domain-remove NAME DOMAIN   stop serving it on that domain (asks first)
  brctl deploy delete NAME              stop it and remove its address (asks you to type its name)
`

type deployment struct {
	ID            string      `json:"id"`
	Name          string      `json:"name"`
	Slug          string      `json:"slug"`
	ProjectID     string      `json:"projectId"`
	EnvironmentID *string     `json:"environmentId"`
	Image         string      `json:"image"`
	Type          string      `json:"type"`
	Size          string      `json:"size"`
	Port          int         `json:"port"`
	Replicas      int         `json:"replicas"`
	ReadyReplicas int         `json:"readyReplicas"`
	Autoscaling   autoscaling `json:"autoscaling"`
	Status        string      `json:"status"`
	LastError     string      `json:"lastError"`
	URL           string      `json:"url"`
	ServiceHost   string      `json:"serviceHost"`
	InternalOnly  bool        `json:"internalOnly"`
	RepoURL       string      `json:"repoUrl"`
	RepoRef       string      `json:"repoRef"`
	HealthPath    string      `json:"healthPath"`
	EffectiveEnv  []envVarOut `json:"effectiveEnv"`
	UpdatedAt     string      `json:"updatedAt"`
}

// autoscaling is a deployment's autoscaling (setDeploymentAutoscaling).
type autoscaling struct {
	Enabled             bool   `json:"enabled"`
	Min                 int    `json:"min"`
	Max                 int    `json:"max"`
	TargetCPUPercent    int    `json:"targetCpuPercent"`
	TargetMemoryPercent *int   `json:"targetMemoryPercent"`
	Running             int    `json:"running"`
	Held                string `json:"held"`
	MaxAllowed          int    `json:"maxAllowed"`
}

// copies is a deployment's copies for a table: ready of wanted, and the
// range when it autoscales ("3/3 (2-6)").
func (d deployment) copies() string {
	if !d.Autoscaling.Enabled {
		return fmt.Sprintf("%d/%d", d.ReadyReplicas, d.Replicas)
	}
	want := max(d.Autoscaling.Running, d.Autoscaling.Min)
	return fmt.Sprintf("%d/%d (%d-%d)", d.ReadyReplicas, want, d.Autoscaling.Min, d.Autoscaling.Max)
}

// copiesWord is "1 copy" or "N copies".
func copiesWord(n int) string {
	if n == 1 {
		return "1 copy"
	}
	return fmt.Sprintf("%d copies", n)
}

type scaleEvent struct {
	From      int    `json:"from"`
	To        int    `json:"to"`
	Reason    string `json:"reason"`
	CreatedAt string `json:"createdAt"`
}

type build struct {
	ID           string `json:"id"`
	DeploymentID string `json:"deploymentId"`
	Status       string `json:"status"`
	Ref          string `json:"ref"`
	CommitSHA    string `json:"commitSha"`
	Image        string `json:"image"`
	Error        string `json:"error"`
	CreatedAt    string `json:"createdAt"`
}

type domainOut struct {
	ID          string  `json:"id"`
	Domain      string  `json:"domain"`
	Status      string  `json:"status"`
	CNAMETarget string  `json:"cnameTarget"`
	TXTName     string  `json:"txtName"`
	TXTValue    string  `json:"txtValue"`
	Error       string  `json:"error"`
	ActiveAt    *string `json:"activeAt"`
}

func (a *app) deployments(p project) ([]deployment, error) {
	var out struct {
		Deployments []deployment `json:"deployments"`
	}
	err := a.c.do("GET", a.projectBase(p)+"/deployments", nil, &out)
	return out.Deployments, err
}

// findDeployment finds a deployment by name, slug or id. The same name can
// run in several environments: then the environment in use decides.
func (a *app) findDeployment(p project, name string) (deployment, error) {
	deps, err := a.deployments(p)
	if err != nil {
		return deployment{}, err
	}
	var found []deployment
	for _, d := range deps {
		if matches(name, d.Slug, d.Name, d.ID) {
			found = append(found, d)
		}
	}
	if len(found) > 1 {
		e, err := a.envOrProduction(p)
		if err != nil {
			return deployment{}, err
		}
		for _, d := range found {
			if d.EnvironmentID != nil && *d.EnvironmentID == e.ID {
				return d, nil
			}
		}
		return deployment{}, &cliError{Code: exitUsage, Msg: fmt.Sprintf("%d deployments are called %q; say which environment with --environment NAME", len(found), name)}
	}
	if len(found) == 1 {
		return found[0], nil
	}
	return deployment{}, notFoundErr("brctl deploy list shows the project's deployments", "no deployment called %q in %s", name, p.Name)
}

func (a *app) printDeployments(p project, envs []environment, deps []deployment) error {
	if a.json {
		return a.printJSON(deps)
	}
	if len(deps) == 0 {
		fmt.Fprintln(a.out, "No deployments yet. Run an image: brctl deploy create NAME --image IMAGE")
		return nil
	}
	envName := map[string]string{}
	for _, e := range envs {
		envName[e.ID] = e.Slug
	}
	w := a.table("DEPLOYMENT", "ENVIRONMENT", "TYPE", "STATUS", "COPIES", "ADDRESS")
	for _, d := range deps {
		env := "-"
		if d.EnvironmentID != nil {
			env = envName[*d.EnvironmentID]
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", d.Slug, env, d.Type, d.Status, d.copies(), a.address(p, envs, d))
	}
	return w.Flush()
}

var dnsLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// privateName is a deployment's name on its project's private network,
// <deployment>.<environment>.<project>.<team>.baserail.internal, as the
// console shows it; "" for a worker (nothing listens) or an odd slug.
// Inside the same network the deployment's slug alone resolves too.
func (a *app) privateName(p project, envs []environment, d deployment) string {
	if d.Type == "worker" {
		return ""
	}
	envSlug := ""
	for _, e := range envs {
		if (d.EnvironmentID != nil && e.ID == *d.EnvironmentID) || (d.EnvironmentID == nil && e.Slug == "production") {
			envSlug = e.Slug
		}
	}
	parts := []string{d.Slug, envSlug, p.Slug, a.team}
	for _, part := range parts {
		if !dnsLabel.MatchString(part) {
			return ""
		}
	}
	return strings.Join(parts, ".") + ".baserail.internal"
}

// address is where a deployment answers: its public address, or its
// private name when it's internal-only.
func (a *app) address(p project, envs []environment, d deployment) string {
	if d.URL != "" && !d.InternalOnly {
		return d.URL
	}
	if n := a.privateName(p, envs, d); n != "" {
		return n + " (private)"
	}
	return "-"
}

// deploySpec reads the deployment flags shared by create, build and update.
func deploySpec(vals map[string]string, bools map[string]bool, vars []string, body map[string]any) error {
	for flag, key := range map[string]string{"image": "image", "type": "type", "size": "size", "health-path": "healthPath", "dockerfile": "dockerfile",
		"cpu-request": "cpuRequest", "memory-request": "memoryRequest", "cpu-limit": "cpuLimit", "memory-limit": "memoryLimit"} {
		if v, ok := vals[flag]; ok {
			body[key] = v
		}
	}
	for flag, key := range map[string]string{"port": "port", "replicas": "replicas"} {
		if v, ok := vals[flag]; ok {
			n, err := strconv.Atoi(v)
			if err != nil {
				return usageErr("--%s needs a number, not %q", flag, v)
			}
			body[key] = n
		}
	}
	if bools["internal"] && bools["public"] {
		return usageErr("--internal and --public don't go together")
	}
	if v, ok := bools["internal"]; ok {
		body["internalOnly"] = v
	}
	if bools["public"] {
		body["internalOnly"] = false
	}
	if len(vars) > 0 {
		env := []map[string]any{}
		for _, kv := range vars {
			k, v, ok := strings.Cut(kv, "=")
			if !ok || k == "" {
				return usageErr("--var takes KEY=VALUE, not %q", kv)
			}
			env = append(env, map[string]any{"key": k, "value": v})
		}
		body["env"] = env
	}
	return nil
}

// varFlags pulls every --var KEY=VALUE (the flag may repeat) out of args.
func varFlags(args []string) (vars, rest []string) {
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--var" && i+1 < len(args):
			vars = append(vars, args[i+1])
			i++
		case strings.HasPrefix(args[i], "--var="):
			vars = append(vars, strings.TrimPrefix(args[i], "--var="))
		default:
			rest = append(rest, args[i])
		}
	}
	return vars, rest
}

func (a *app) deployCmd(args []string) error {
	sub := "list"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	vars, args := varFlags(args)
	vals, bools, pos, err := splitFlags(args,
		map[string]bool{"image": true, "port": true, "type": true, "size": true, "replicas": true, "health-path": true, "dockerfile": true,
			"cpu-request": true, "memory-request": true, "cpu-limit": true, "memory-limit": true,
			"repo": true, "ref": true, "build": true, "tail": true, "database": true, "bucket": true, "prefix": true,
			"min": true, "max": true, "cpu": true, "memory": true},
		map[string]bool{"internal": true, "public": true, "wait": true, "read-only": true, "secret": true, "yes": true, "off": true})
	if err != nil {
		return err
	}
	p, err := a.project("")
	if err != nil {
		return err
	}
	pb := a.projectBase(p)
	name := ""
	if len(pos) > 0 {
		name = pos[0]
	}
	needName := func(use string) error {
		if name == "" {
			return usageErr("usage: brctl deploy %s", use)
		}
		return nil
	}
	tail := func() (string, error) {
		if v := vals["tail"]; v != "" {
			if n, err := strconv.Atoi(v); err != nil || n <= 0 {
				return "", usageErr("--tail needs a number of lines, not %q", v)
			}
			return "?tail=" + v, nil
		}
		return "", nil
	}

	switch sub {
	case "list", "ls":
		deps, err := a.deployments(p)
		if err != nil {
			return err
		}
		envs, err := a.environments(p)
		if err != nil {
			return err
		}
		if e, ok, err := a.currentEnv(p); err != nil {
			return err
		} else if ok {
			var in []deployment
			for _, d := range deps {
				if d.EnvironmentID != nil && *d.EnvironmentID == e.ID {
					in = append(in, d)
				}
			}
			deps = in
		}
		return a.printDeployments(p, envs, deps)
	case "create", "new":
		if err := needName("create NAME --image IMAGE [--port 8080] [--internal]"); err != nil {
			return err
		}
		if vals["image"] == "" {
			return usageErr("--image is required (or build from Git: brctl deploy build %s --repo URL)", name)
		}
		body := map[string]any{"name": name}
		if err := deploySpec(vals, bools, vars, body); err != nil {
			return err
		}
		if e, ok, err := a.currentEnv(p); err != nil {
			return err
		} else if ok {
			body["environmentId"] = e.ID
		}
		var d deployment
		if err := a.c.do("POST", pb+"/deployments", body, &d); err != nil {
			return err
		}
		return a.deployed(p, d, "Created")
	case "build":
		if err := needName("build NAME --repo URL [--ref BRANCH]"); err != nil {
			return err
		}
		body := map[string]any{}
		for flag, key := range map[string]string{"repo": "repoUrl", "ref": "ref", "dockerfile": "dockerfile"} {
			if vals[flag] != "" {
				body[key] = vals[flag]
			}
		}
		existing, ferr := a.findDeployment(p, name)
		switch {
		case ferr == nil:
			body["deploymentId"] = existing.ID
			if body["repoUrl"] == nil {
				if existing.RepoURL == "" {
					return usageErr("%s wasn't built from Git; give --repo URL", name)
				}
				body["repoUrl"] = existing.RepoURL
			}
		case classify(ferr, "").Code == exitNotFound:
			if body["repoUrl"] == nil {
				return usageErr("--repo is required for a new deployment: https://github.com/OWNER/REPO")
			}
			spec := map[string]any{"name": name}
			delete(vals, "image")
			if err := deploySpec(vals, bools, vars, spec); err != nil {
				return err
			}
			delete(spec, "dockerfile")
			body["deployment"] = spec
			if e, ok, err := a.currentEnv(p); err != nil {
				return err
			} else if ok {
				body["environmentId"] = e.ID
			}
		default:
			return ferr
		}
		var b build
		if err := a.c.do("POST", pb+"/builds", body, &b); err != nil {
			return err
		}
		if !bools["wait"] {
			return a.done(b, "Build %s queued for %s. Follow it: brctl deploy builds %s, or brctl deploy build-logs %s %s", b.ID, name, name, name, b.ID)
		}
		return a.waitBuild(p, b, name)
	case "show", "get":
		if err := needName("show NAME"); err != nil {
			return err
		}
		d, err := a.findDeployment(p, name)
		if err != nil {
			return err
		}
		if a.json {
			return a.printJSON(d)
		}
		fmt.Fprintf(a.out, "%s (%s)\n  id: %s\n  status: %s, %d of %d copies ready\n  type: %s, size %s, port %d\n  image: %s\n",
			d.Name, d.Slug, d.ID, d.Status, d.ReadyReplicas, d.Replicas, d.Type, d.Size, d.Port, d.Image)
		if d.RepoURL != "" {
			fmt.Fprintf(a.out, "  built from: %s %s\n", d.RepoURL, d.RepoRef)
		}
		if as := d.Autoscaling; as.Enabled {
			fmt.Fprintf(a.out, "  autoscaling: %d to %d copies, %d wanted now; aim CPU %d%%", as.Min, as.Max, as.Running, as.TargetCPUPercent)
			if as.TargetMemoryPercent != nil {
				fmt.Fprintf(a.out, ", memory %d%%", *as.TargetMemoryPercent)
			}
			fmt.Fprintln(a.out)
			if as.Held != "" {
				fmt.Fprintf(a.out, "  %s\n", as.Held)
			}
		}
		if d.InternalOnly {
			fmt.Fprintln(a.out, "  public address: none (internal-only)")
		} else if d.URL != "" {
			fmt.Fprintf(a.out, "  public address: %s\n", d.URL)
		}
		envs, err := a.environments(p)
		if err != nil {
			return err
		}
		if n := a.privateName(p, envs, d); n != "" {
			fmt.Fprintf(a.out, "  private name: %s (deployments in the same environment can use just %s)\n", n, d.Slug)
		}
		if d.LastError != "" {
			fmt.Fprintf(a.out, "  last error: %s\n", d.LastError)
		}
		if len(d.EffectiveEnv) > 0 {
			fmt.Fprintln(a.out, "\nVariables:")
			w := a.table("KEY", "VALUE", "FROM")
			for _, v := range d.EffectiveEnv {
				val := v.Value
				if v.Masked {
					val = "(secret)"
				}
				fmt.Fprintf(w, "%s\t%s\t%s\n", v.Key, val, v.Source)
			}
			return w.Flush()
		}
		return nil
	case "update":
		if err := needName("update NAME [--image IMAGE] [--internal|--public]"); err != nil {
			return err
		}
		d, err := a.findDeployment(p, name)
		if err != nil {
			return err
		}
		body := map[string]any{}
		if err := deploySpec(vals, bools, vars, body); err != nil {
			return err
		}
		if len(body) == 0 {
			return usageErr("say what to change, e.g. --image IMAGE, --replicas 2 or --internal")
		}
		if body["internalOnly"] == true && !d.InternalOnly {
			if err := a.confirm(args, d.Name+" loses its public address and custom domains; only deployments in its project reach it", ""); err != nil {
				return err
			}
		}
		var out deployment
		if err := a.c.do("PUT", pb+"/deployments/"+d.ID, body, &out); err != nil {
			return err
		}
		return a.deployed(p, out, "Updated")
	case "autoscale":
		if err := needName("autoscale NAME --min N --max N [--cpu 70] [--memory 80], or --off"); err != nil {
			return err
		}
		d, err := a.findDeployment(p, name)
		if err != nil {
			return err
		}
		body := map[string]any{"enabled": !bools["off"]}
		if !bools["off"] {
			if vals["min"] == "" || vals["max"] == "" {
				return usageErr("say the range: brctl deploy autoscale %s --min 1 --max 4 (or --off)", name)
			}
			for flag, key := range map[string]string{"min": "min", "max": "max", "cpu": "targetCpuPercent", "memory": "targetMemoryPercent"} {
				v := vals[flag]
				if v == "" {
					continue
				}
				n, err := strconv.Atoi(strings.TrimSuffix(v, "%"))
				if err != nil || n < 0 {
					return usageErr("--%s needs a whole number, not %q", flag, v)
				}
				body[key] = n
			}
		}
		var out deployment
		if err := a.c.do("PUT", pb+"/deployments/"+d.ID+"/autoscaling", body, &out); err != nil {
			return err
		}
		if !out.Autoscaling.Enabled {
			return a.done(out, "Autoscaling off for %s: it runs %s", d.Name, copiesWord(out.Replicas))
		}
		as := out.Autoscaling
		return a.done(out, "%s now runs %d to %d copies: more when CPU passes %d%% of what each copy asks for, fewer after 5 quiet minutes. Each copy is charged like any copy, so it costs at most %d copies' worth", d.Name, as.Min, as.Max, as.TargetCPUPercent, as.Max)
	case "scale-events":
		if err := needName("scale-events NAME"); err != nil {
			return err
		}
		d, err := a.findDeployment(p, name)
		if err != nil {
			return err
		}
		var out struct {
			Events []scaleEvent `json:"events"`
		}
		if err := a.c.do("GET", pb+"/deployments/"+d.ID+"/scale-events", nil, &out); err != nil {
			return err
		}
		if a.json {
			return a.printJSON(out.Events)
		}
		if len(out.Events) == 0 {
			if !d.Autoscaling.Enabled {
				fmt.Fprintf(a.out, "%s doesn't autoscale. Turn it on: brctl deploy autoscale %s --min 1 --max 4\n", d.Name, name)
			} else {
				fmt.Fprintf(a.out, "No changes in %s's copies in the last 30 days.\n", d.Name)
			}
			return nil
		}
		w := a.table("WHEN", "COPIES", "WHY")
		for _, e := range out.Events {
			fmt.Fprintf(w, "%s\t%d -> %d\t%s\n", e.CreatedAt, e.From, e.To, e.Reason)
		}
		return w.Flush()
	case "restart":
		if err := needName("restart NAME"); err != nil {
			return err
		}
		d, err := a.findDeployment(p, name)
		if err != nil {
			return err
		}
		var out deployment
		if err := a.c.do("POST", pb+"/deployments/"+d.ID+"/restart", nil, &out); err != nil {
			return err
		}
		return a.done(out, "Restarting %s: its copies are replaced one at a time", d.Name)
	case "rollback":
		if err := needName("rollback NAME [--build ID]"); err != nil {
			return err
		}
		d, err := a.findDeployment(p, name)
		if err != nil {
			return err
		}
		body := map[string]any{}
		if vals["build"] != "" {
			body["buildId"] = vals["build"]
		}
		if err := a.confirm(args, "Run an earlier build of "+d.Name+" again", ""); err != nil {
			return err
		}
		var out struct {
			BuildID   string `json:"buildId"`
			FromImage string `json:"fromImage"`
			ToImage   string `json:"toImage"`
		}
		if err := a.c.do("POST", pb+"/deployments/"+d.ID+"/rollback", body, &out); err != nil {
			return err
		}
		return a.done(out, "Rolling %s back to build %s\n  from %s\n  to   %s", d.Name, out.BuildID, out.FromImage, out.ToImage)
	case "logs", "log":
		if err := needName("logs NAME [--tail 200]"); err != nil {
			return err
		}
		d, err := a.findDeployment(p, name)
		if err != nil {
			return err
		}
		q, err := tail()
		if err != nil {
			return err
		}
		return a.printTail(pb+"/deployments/"+d.ID+"/log-tail"+q, "brctl logs --source "+d.Slug+" searches older lines")
	case "builds":
		if err := needName("builds NAME"); err != nil {
			return err
		}
		d, err := a.findDeployment(p, name)
		if err != nil {
			return err
		}
		var out struct {
			Builds []build `json:"builds"`
		}
		if err := a.c.do("GET", pb+"/builds", nil, &out); err != nil {
			return err
		}
		var mine []build
		for _, b := range out.Builds {
			if b.DeploymentID == d.ID {
				mine = append(mine, b)
			}
		}
		if a.json {
			return a.printJSON(mine)
		}
		if len(mine) == 0 {
			fmt.Fprintln(a.out, "No builds: it runs an image. Build from Git: brctl deploy build "+d.Slug+" --repo URL")
			return nil
		}
		w := a.table("BUILD", "STATUS", "REF", "COMMIT", "STARTED", "ERROR")
		for _, b := range mine {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", b.ID, b.Status, b.Ref, short(b.CommitSHA, 7), b.CreatedAt, short(b.Error, 60))
		}
		return w.Flush()
	case "build-logs":
		if len(pos) < 2 {
			return usageErr("usage: brctl deploy build-logs NAME BUILD-ID [--tail 200]")
		}
		q, err := tail()
		if err != nil {
			return err
		}
		return a.printTail(pb+"/builds/"+url.PathEscape(pos[1])+"/log-tail"+q, "")
	case "vars", "env":
		if err := needName("vars NAME [list|set KEY=VALUE...|unset KEY...]"); err != nil {
			return err
		}
		d, err := a.findDeployment(p, name)
		if err != nil {
			return err
		}
		return a.deployVars(pb, d, pos[1:], bools["secret"])
	case "link":
		if err := needName("link NAME (--database DB | --bucket BUCKET) [--read-only] [--prefix P_]"); err != nil {
			return err
		}
		d, err := a.findDeployment(p, name)
		if err != nil {
			return err
		}
		body := map[string]any{}
		switch {
		case vals["database"] != "" && vals["bucket"] != "":
			return usageErr("link one at a time: --database or --bucket")
		case vals["database"] != "":
			db, err := a.find(vals["database"])
			if err != nil {
				return err
			}
			body["databaseId"] = db.ID
		case vals["bucket"] != "":
			b, err := a.findBucket(vals["bucket"])
			if err != nil {
				return err
			}
			body["bucketId"] = b.ID
			if bools["read-only"] {
				body["access"] = "read"
			}
		default:
			return usageErr("say what to link: --database NAME or --bucket NAME")
		}
		if vals["prefix"] != "" {
			body["prefix"] = vals["prefix"]
		}
		var out map[string]any
		if err := a.c.do("POST", pb+"/deployments/"+d.ID+"/links", body, &out); err != nil {
			return err
		}
		if a.json {
			return a.printJSON(out)
		}
		names := []string{}
		if vs, ok := out["variables"].([]any); ok {
			for _, v := range vs {
				names = append(names, fmt.Sprint(v))
			}
		}
		fmt.Fprintf(a.out, "Linked %v to %s. It gets %s at its next deploy, and reaches it privately.\n", out["resourceName"], d.Name, strings.Join(names, ", "))
		return nil
	case "links":
		if err := needName("links NAME"); err != nil {
			return err
		}
		d, err := a.findDeployment(p, name)
		if err != nil {
			return err
		}
		var out struct {
			Links []map[string]any `json:"links"`
		}
		if err := a.c.do("GET", pb+"/deployments/"+d.ID+"/links", nil, &out); err != nil {
			return err
		}
		if a.json {
			return a.printJSON(out.Links)
		}
		if len(out.Links) == 0 {
			fmt.Fprintf(a.out, "Nothing linked to %s. Link a database: brctl deploy link %s --database NAME\n", d.Name, d.Slug)
			return nil
		}
		w := a.table("LINK", "KIND", "RESOURCE", "ACCESS", "VARIABLES")
		for _, l := range out.Links {
			var vs []string
			if list, ok := l["variables"].([]any); ok {
				for _, v := range list {
					vs = append(vs, fmt.Sprint(v))
				}
			}
			fmt.Fprintf(w, "%v\t%v\t%v\t%v\t%s\n", l["id"], l["kind"], l["resourceName"], anyOrDash(l["access"]), strings.Join(vs, " "))
		}
		return w.Flush()
	case "unlink":
		if len(pos) < 2 {
			return usageErr("usage: brctl deploy unlink NAME LINK-ID (brctl deploy links NAME shows the ids)")
		}
		if err := a.confirm(args, "Remove link "+pos[1]+"; "+name+" loses those variables at its next deploy", ""); err != nil {
			return err
		}
		var out any
		if err := a.c.do("DELETE", pb+"/links/"+url.PathEscape(pos[1]), nil, &out); err != nil {
			return err
		}
		return a.done(out, "Removed link %s", pos[1])
	case "domains":
		if err := needName("domains NAME"); err != nil {
			return err
		}
		d, err := a.findDeployment(p, name)
		if err != nil {
			return err
		}
		ds, err := a.deploymentDomains(pb, d)
		if err != nil {
			return err
		}
		if a.json {
			return a.printJSON(ds)
		}
		if len(ds) == 0 {
			fmt.Fprintf(a.out, "No custom domains on %s. Add one: brctl deploy domain-add %s www.example.com\n", d.Name, d.Slug)
			return nil
		}
		w := a.table("DOMAIN", "STATUS", "CNAME TO", "TXT NAME", "TXT VALUE", "ERROR")
		for _, x := range ds {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", x.Domain, x.Status, x.CNAMETarget, x.TXTName, x.TXTValue, x.Error)
		}
		return w.Flush()
	case "domain-add":
		if len(pos) < 2 {
			return usageErr("usage: brctl deploy domain-add NAME DOMAIN")
		}
		d, err := a.findDeployment(p, name)
		if err != nil {
			return err
		}
		if d.InternalOnly {
			return usageErr("%s is internal-only, so it has no public address to put a domain on: brctl deploy update %s --public first", d.Name, d.Slug)
		}
		var x domainOut
		if err := a.c.do("POST", pb+"/deployments/"+d.ID+"/domains", map[string]any{"domain": pos[1]}, &x); err != nil {
			return err
		}
		if a.json {
			return a.printJSON(x)
		}
		fmt.Fprintf(a.out, "Added %s to %s. At your DNS provider, make these two records:\n\n  CNAME  %s  →  %s\n  TXT    %s  →  %s\n\n", x.Domain, d.Name, x.Domain, x.CNAMETarget, x.TXTName, x.TXTValue)
		fmt.Fprintf(a.out, "Baserail checks them every few minutes and issues a certificate once they're right.\nCheck now: brctl deploy domain-check %s %s\n", d.Slug, x.Domain)
		return nil
	case "domain-check", "domain-retry", "domain-remove":
		if len(pos) < 2 {
			return usageErr("usage: brctl deploy %s NAME DOMAIN", sub)
		}
		d, err := a.findDeployment(p, name)
		if err != nil {
			return err
		}
		ds, err := a.deploymentDomains(pb, d)
		if err != nil {
			return err
		}
		var x *domainOut
		for i := range ds {
			if strings.EqualFold(ds[i].Domain, pos[1]) || ds[i].ID == pos[1] {
				x = &ds[i]
			}
		}
		if x == nil {
			return notFoundErr("brctl deploy domains "+d.Slug+" lists them", "%s has no domain %s", d.Name, pos[1])
		}
		path := pb + "/deployments/" + d.ID + "/domains/" + x.ID
		if sub == "domain-remove" {
			if err := a.confirm(args, d.Name+" stops answering on "+x.Domain, ""); err != nil {
				return err
			}
			var out any
			if err := a.c.do("DELETE", path, nil, &out); err != nil {
				return err
			}
			return a.done(out, "Removed %s from %s. You can delete its DNS records now.", x.Domain, d.Name)
		}
		var out domainOut
		if err := a.c.do("POST", path+"/retry", nil, &out); err != nil {
			return err
		}
		if a.json {
			return a.printJSON(out)
		}
		fmt.Fprintf(a.out, "%s: %s\n", out.Domain, out.Status)
		if out.Error != "" {
			fmt.Fprintf(a.out, "  %s\n  It needs CNAME %s → %s and TXT %s → %s\n", out.Error, out.Domain, out.CNAMETarget, out.TXTName, out.TXTValue)
		}
		return nil
	case "delete", "rm":
		if err := needName("delete NAME"); err != nil {
			return err
		}
		d, err := a.findDeployment(p, name)
		if err != nil {
			return err
		}
		if err := a.confirm(args, "Delete deployment "+d.Name+"; its address stops answering", d.Slug); err != nil {
			return err
		}
		var out any
		if err := a.c.do("DELETE", pb+"/deployments/"+d.ID, nil, &out); err != nil {
			return err
		}
		return a.done(out, "Deleting %s", d.Name)
	}
	return usageErr("unknown deploy command %q: brctl deploy --help lists them", sub)
}

func (a *app) deploymentDomains(pb string, d deployment) ([]domainOut, error) {
	var out struct {
		Domains []domainOut `json:"domains"`
	}
	err := a.c.do("GET", pb+"/deployments/"+d.ID+"/domains", nil, &out)
	return out.Domains, err
}

func (a *app) deployed(p project, d deployment, verb string) error {
	if a.json {
		return a.printJSON(d)
	}
	fmt.Fprintf(a.out, "%s %s (%s).", verb, d.Name, d.Status)
	envs, _ := a.environments(p) // only for the private name
	switch {
	case d.InternalOnly && a.privateName(p, envs, d) != "":
		fmt.Fprintf(a.out, " No public address; other deployments reach it at %s.", a.privateName(p, envs, d))
	case d.InternalOnly:
		fmt.Fprint(a.out, " No public address.")
	case d.URL != "":
		fmt.Fprintf(a.out, " It will answer at %s.", d.URL)
	}
	fmt.Fprintf(a.out, "\nFollow it: brctl deploy show %s, brctl deploy logs %s\n", d.Slug, d.Slug)
	return nil
}

// deployVars edits a deployment's own layer: the env field of
// updateDeployment, which replaces the whole set like the other layers.
func (a *app) deployVars(pb string, d deployment, pos []string, secret bool) error {
	var full struct {
		Env []envVarOut `json:"env"`
	}
	path := pb + "/deployments/" + d.ID
	if err := a.c.do("GET", path, nil, &full); err != nil {
		return err
	}
	if len(pos) == 0 || pos[0] == "list" || pos[0] == "ls" {
		if a.json {
			return a.printJSON(full.Env)
		}
		if len(full.Env) == 0 {
			fmt.Fprintf(a.out, "No variables of its own on %s (brctl deploy show %s shows what it gets from its environment and project).\n", d.Name, d.Slug)
			return nil
		}
		w := a.table("KEY", "VALUE")
		for _, v := range full.Env {
			val := v.Value
			if v.Masked {
				val = "(secret)"
			}
			fmt.Fprintf(w, "%s\t%s\n", v.Key, val)
		}
		return w.Flush()
	}
	// Reuse the layer editor against a small adapter: read from the
	// deployment, write with updateDeployment's env field.
	sub, args := pos[0], pos[1:]
	if sub != "set" && sub != "unset" {
		return usageErr("vars takes list, set KEY=VALUE... or unset KEY...")
	}
	if len(args) == 0 {
		return usageErr("vars %s needs at least one KEY", sub)
	}
	env := []map[string]any{}
	index := map[string]int{}
	for _, v := range full.Env {
		item := map[string]any{"key": v.Key, "secret": v.Masked, "value": ""}
		if !v.Masked {
			item["value"] = v.Value
		}
		index[v.Key] = len(env)
		env = append(env, item)
	}
	for _, arg := range args {
		if sub == "set" {
			k, v, ok := strings.Cut(arg, "=")
			if !ok || k == "" {
				return usageErr("%q isn't KEY=VALUE", arg)
			}
			item := map[string]any{"key": k, "value": v, "secret": secret}
			if i, ok := index[k]; ok {
				env[i] = item
			} else {
				index[k] = len(env)
				env = append(env, item)
			}
			continue
		}
		i, ok := index[arg]
		if !ok {
			return notFoundErr("", "%s has no variable %s of its own", d.Name, arg)
		}
		env[i] = nil
	}
	kept := []map[string]any{}
	for _, item := range env {
		if item != nil {
			kept = append(kept, item)
		}
	}
	var out deployment
	if err := a.c.do("PUT", path, map[string]any{"env": kept}, &out); err != nil {
		return err
	}
	return a.done(out, "Updated %s's variables; it redeploys with them", d.Name)
}

func (a *app) printTail(path, more string) error {
	var out struct {
		Lines []struct {
			Pod       string `json:"pod"`
			Container string `json:"container"`
			TS        string `json:"ts"`
			Line      string `json:"line"`
		} `json:"lines"`
		Truncated bool `json:"truncated"`
	}
	if err := a.c.do("GET", path, nil, &out); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(out)
	}
	if len(out.Lines) == 0 {
		fmt.Fprintln(a.out, "No log lines yet.")
		return nil
	}
	for _, l := range out.Lines {
		fmt.Fprintf(a.out, "%s %s %s\n", l.TS, l.Pod, l.Line)
	}
	if out.Truncated && more != "" {
		fmt.Fprintln(a.errw(), "(older lines left out; "+more+")")
	}
	return nil
}

// waitBuild polls a build until it's ready or failed.
func (a *app) waitBuild(p project, b build, name string) error {
	path := a.projectBase(p) + "/builds/" + b.ID
	fmt.Fprintf(a.errw(), "Building %s", name)
	deadline := time.Now().Add(30 * time.Minute)
	for b.Status == "queued" || b.Status == "building" {
		if time.Now().After(deadline) {
			return fmt.Errorf("build %s isn't done after 30 minutes; check brctl deploy builds %s", b.ID, name)
		}
		time.Sleep(5 * time.Second)
		fmt.Fprint(a.errw(), ".")
		if err := a.c.do("GET", path, nil, &b); err != nil {
			return err
		}
	}
	fmt.Fprintln(a.errw(), " "+b.Status)
	if b.Status == "failed" {
		return &cliError{Code: exitError, Msg: fmt.Sprintf("build %s failed: %s", b.ID, b.Error),
			Hint: "brctl deploy build-logs " + name + " " + b.ID + " shows its log"}
	}
	return a.done(b, "Built %s; %s is rolling it out. brctl deploy show %s", short(b.CommitSHA, 7), name, name)
}

func short(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func anyOrDash(v any) string {
	if v == nil || v == "" {
		return "-"
	}
	return fmt.Sprint(v)
}
