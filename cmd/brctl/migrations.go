package main

import (
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
)

// Moving a database in: check a source Postgres, create the new database
// with a logical-replication subscription from it, then watch sync and
// cut over when ready. The source connection string is read from an env
// var by default so passwords don't land in shell history.

func sourceURI(fsArgs []string, envName, urlFlag string) (string, error) {
	if urlFlag != "" {
		return urlFlag, nil
	}
	if envName != "" {
		if v := strings.TrimSpace(os.Getenv(envName)); v != "" {
			return v, nil
		}
		if len(fsArgs) == 0 {
			return "", usageErr("%s is not set (or pass the source connection string as an argument)", envName)
		}
	}
	if len(fsArgs) > 0 {
		return fsArgs[0], nil
	}
	return "", usageErr("give the source connection string via --env %s (recommended) or as an argument", envName)
}

func (a *app) migrateCmd(args []string) error {
	if len(args) == 0 {
		return usageErr("usage: brctl migrate check [--env SOURCE_DATABASE_URL | SOURCE-URI] | create NAME --plan PLAN --allow IP[,IP...] [--source-url URI]")
	}
	sub, args := args[0], args[1:]
	slug, err := a.teamSlug()
	if err != nil {
		return err
	}
	base := "/api/v1/teams/" + url.PathEscape(slug) + "/migrations"
	switch sub {
	case "check":
		vals, _, pos, err := splitFlags(args, map[string]bool{"env": true}, nil)
		if err != nil {
			return err
		}
		envName := vals["env"]
		if envName == "" {
			envName = "SOURCE_DATABASE_URL"
		}
		uri, err := sourceURI(pos, envName, "")
		if err != nil {
			return err
		}
		var out any
		if err := a.c.do("POST", base+"/check", map[string]string{"sourceUri": uri}, &out); err != nil {
			return err
		}
		return a.printAny(out)
	case "create":
		vals, bools, pos, err := splitFlags(args,
			map[string]bool{"plan": true, "allow": true, "region": true, "env": true, "source-url": true},
			map[string]bool{"ha": true})
		if err != nil {
			return err
		}
		plan, allow, region := vals["plan"], vals["allow"], vals["region"]
		envName := vals["env"]
		if envName == "" {
			envName = "SOURCE_DATABASE_URL"
		}
		if len(pos) == 0 {
			return usageErr("usage: brctl migrate create NAME --plan PLAN --allow IP[,IP...] [--env SOURCE_DATABASE_URL]")
		}
		if !slices.Contains(plans, plan) {
			return usageErr("--plan is one of %s, not %q", strings.Join(plans, ", "), plan)
		}
		if strings.TrimSpace(allow) == "" {
			return usageErr("--allow is required (the IPs that may connect, comma-separated)")
		}
		uri, err := sourceURI(pos[1:], envName, vals["source-url"])
		if err != nil {
			return err
		}
		var allowList []string
		for _, ip := range strings.Split(allow, ",") {
			if ip = strings.TrimSpace(ip); ip != "" {
				allowList = append(allowList, ip)
			}
		}
		body := map[string]any{"name": pos[0], "plan": plan, "allowList": allowList, "sourceUri": uri}
		if err := a.placement(body); err != nil {
			return err
		}
		if bools["ha"] {
			body["ha"] = true
		}
		if region != "" {
			body["region"] = region
		}
		var out any
		if err := a.c.do("POST", base, body, &out); err != nil {
			return err
		}
		if a.json {
			return a.printJSON(out)
		}
		return a.printAny(out)
	}
	return usageErr("unknown migrate command %q: check or create", sub)
}

// dbMigration handles `brctl db migration NAME [show|cutover|retry|cancel]`.
func (a *app) dbMigration(d database, id string, rest []string) error {
	action := "show"
	if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		action, rest = rest[0], rest[1:]
	}
	switch action {
	case "show", "get", "status":
		return a.getPrint(id + "/migration")
	case "cutover":
		if err := a.confirm(rest, fmt.Sprintf("Cut %s over to Baserail? Stop writes on the source first; this verifies counts and switches you over", d.Name), ""); err != nil {
			return err
		}
		var out any
		if err := a.c.do("POST", id+"/migration/cutover", nil, &out); err != nil {
			return err
		}
		return a.done(out, "Cutover started for %s; watch it with: brctl db migration %s", d.Name, d.Name)
	case "retry":
		var out any
		if err := a.c.do("POST", id+"/migration/retry", nil, &out); err != nil {
			return err
		}
		return a.done(out, "Migration retry started for %s", d.Name)
	case "cancel":
		if err := a.confirm(rest, "Cancel the migration into "+d.Name+" and delete the new database?", ""); err != nil {
			return err
		}
		var out any
		if err := a.c.do("DELETE", id+"/migration", nil, &out); err != nil {
			return err
		}
		return a.done(out, "Migration into %s cancelled", d.Name)
	}
	return usageErr("usage: brctl db migration NAME [show|cutover|retry|cancel]")
}
