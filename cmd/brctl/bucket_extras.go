package main

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
)

// Bucket extras: webhooks, custom domains, website settings, recovery
// (version retention + restore) and bucket-to-bucket copy.

type bucketWebhook struct {
	ID             string   `json:"id"`
	URLHint        string   `json:"urlHint"`
	Events         []string `json:"events"`
	Prefix         string   `json:"prefix"`
	CreatedAt      string   `json:"createdAt"`
	LastDeliveryAt *string  `json:"lastDeliveryAt"`
	LastError      string   `json:"lastError"`
}

func (a *app) bucketWebhooks(path string) ([]bucketWebhook, error) {
	var out struct {
		Webhooks []bucketWebhook `json:"webhooks"`
	}
	err := a.c.do("GET", path+"/webhooks", nil, &out)
	return out.Webhooks, err
}

func (a *app) bucketWebhooksCmd(path string, b bucket, rest []string) error {
	hooks, err := a.bucketWebhooks(path)
	if err != nil {
		return err
	}
	if a.json {
		return a.printJSON(hooks)
	}
	w := a.table("ID", "URL", "EVENTS", "PREFIX", "LAST ERROR")
	for _, h := range hooks {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", h.ID, h.URLHint, strings.Join(h.Events, ","), orDash(h.Prefix), orDash(h.LastError))
	}
	return w.Flush()
}

func (a *app) bucketWebhookCreate(path string, b bucket, rest []string) error {
	vals, _, pos, err := splitFlags(rest,
		map[string]bool{"events": true, "prefix": true}, nil)
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		return usageErr("usage: brctl bucket webhook NAME URL --events object.created[,object.deleted] [--prefix FOLDER/]")
	}
	eventsFlag, prefix := vals["events"], vals["prefix"]
	var events []string
	for _, e := range strings.Split(eventsFlag, ",") {
		if e = strings.TrimSpace(e); e != "" {
			if e != "object.created" && e != "object.deleted" {
				return usageErr("--events values are object.created and object.deleted, not %q", e)
			}
			events = append(events, e)
		}
	}
	if len(events) == 0 {
		return usageErr("--events is required: object.created, object.deleted, or both")
	}
	body := map[string]any{"url": pos[0], "events": events}
	if prefix != "" {
		body["prefix"] = prefix
	}
	var out struct {
		bucketWebhook
		SigningSecret string `json:"signingSecret"`
	}
	if err := a.c.do("POST", path+"/webhooks", body, &out); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(out)
	}
	fmt.Fprintf(a.out, "Webhook %s on %s (%s)\n", out.ID, b.Name, strings.Join(out.Events, ","))
	if out.SigningSecret != "" {
		fmt.Fprintf(a.errw(), "Signing secret (save it now, it is shown once): %s\n", out.SigningSecret)
	}
	return nil
}

func (a *app) findWebhook(path string, idOrURL string) (bucketWebhook, error) {
	hooks, err := a.bucketWebhooks(path)
	if err != nil {
		return bucketWebhook{}, err
	}
	for _, h := range hooks {
		if h.ID == idOrURL || h.URLHint == idOrURL {
			return h, nil
		}
	}
	return bucketWebhook{}, notFoundErr("brctl bucket webhooks "+path+" lists them", "no webhook %q", idOrURL)
}

func (a *app) bucketWebhookDeleteTest(path string, b bucket, rest []string, del bool) error {
	verb := "test"
	if del {
		verb = "delete"
	}
	if len(rest) == 0 || strings.HasPrefix(rest[0], "-") {
		return usageErr("usage: brctl bucket webhook-%s NAME ID|URL", verb)
	}
	h, err := a.findWebhook(path, rest[0])
	if err != nil {
		return err
	}
	if del {
		if err := a.confirm(rest, "Delete webhook "+h.ID+" ("+h.URLHint+") on "+b.Name+"?", ""); err != nil {
			return err
		}
		var out any
		if err := a.c.do("DELETE", path+"/webhooks/"+h.ID, nil, &out); err != nil {
			return err
		}
		return a.done(out, "Deleted webhook %s on %s", h.ID, b.Name)
	}
	var out struct {
		Delivered bool   `json:"delivered"`
		Error     string `json:"error"`
	}
	if err := a.c.do("POST", path+"/webhooks/"+h.ID+"/test", nil, &out); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(out)
	}
	if out.Delivered {
		return a.done(out, "Test event delivered by webhook %s on %s", h.ID, b.Name)
	}
	return fmt.Errorf("webhook %s test was not delivered: %s", h.ID, orDash(out.Error))
}

// ---- custom domains ----

type bucketDomain struct {
	ID          string  `json:"id"`
	Domain      string  `json:"domain"`
	Status      string  `json:"status"`
	CNAMETarget string  `json:"cnameTarget"`
	TXTName     string  `json:"txtName"`
	TXTValue    string  `json:"txtValue"`
	Error       string  `json:"error"`
	ActiveAt    *string `json:"activeAt"`
	CreatedAt   string  `json:"createdAt"`
}

func (a *app) bucketDomains(path string) ([]bucketDomain, error) {
	var out struct {
		Domains []bucketDomain `json:"domains"`
	}
	err := a.c.do("GET", path+"/domains", nil, &out)
	return out.Domains, err
}

func (a *app) findDomain(path, idOrDomain string) (bucketDomain, error) {
	ds, err := a.bucketDomains(path)
	if err != nil {
		return bucketDomain{}, err
	}
	for _, d := range ds {
		if d.ID == idOrDomain || strings.EqualFold(d.Domain, idOrDomain) {
			return d, nil
		}
	}
	return bucketDomain{}, notFoundErr("brctl bucket domains lists them", "no domain %q", idOrDomain)
}

func (a *app) bucketDomainsCmd(path string, b bucket, rest []string) error {
	ds, err := a.bucketDomains(path)
	if err != nil {
		return err
	}
	if a.json {
		return a.printJSON(ds)
	}
	w := a.table("DOMAIN", "STATUS", "CNAME TARGET", "TXT")
	for _, d := range ds {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s = %s\n", d.Domain, d.Status, orDash(d.CNAMETarget), orDash(d.TXTName), orDash(d.TXTValue))
	}
	return w.Flush()
}

func (a *app) bucketDomainAdd(path string, b bucket, rest []string) error {
	if len(rest) == 0 || strings.HasPrefix(rest[0], "-") {
		return usageErr("usage: brctl bucket domain-add NAME DOMAIN")
	}
	var d bucketDomain
	if err := a.c.do("POST", path+"/domains", map[string]string{"domain": rest[0]}, &d); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(d)
	}
	fmt.Fprintf(a.out, "Domain %s on %s (status %s)\n", d.Domain, b.Name, d.Status)
	fmt.Fprintf(a.out, "Point it at Baserail:  CNAME %s -> %s\n", d.Domain, d.CNAMETarget)
	fmt.Fprintf(a.out, "Prove you own it:       TXT %s = %s\n", d.TXTName, d.TXTValue)
	fmt.Fprintln(a.errw(), "DNS can take a while to propagate; status updates on its own (brctl bucket domains).")
	return nil
}

func (a *app) bucketDomainDeleteRetry(path string, b bucket, rest []string, del bool) error {
	verb := "retry"
	if del {
		verb = "delete"
	}
	if len(rest) == 0 || strings.HasPrefix(rest[0], "-") {
		return usageErr("usage: brctl bucket domain-%s NAME DOMAIN|ID", verb)
	}
	d, err := a.findDomain(path, rest[0])
	if err != nil {
		return err
	}
	if del {
		if err := a.confirm(rest, "Remove custom domain "+d.Domain+" from "+b.Name+"?", ""); err != nil {
			return err
		}
		var out any
		if err := a.c.do("DELETE", path+"/domains/"+d.ID, nil, &out); err != nil {
			return err
		}
		return a.done(out, "Removed domain %s from %s", d.Domain, b.Name)
	}
	var out bucketDomain
	if err := a.c.do("POST", path+"/domains/"+d.ID+"/retry", nil, &out); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(out)
	}
	return a.done(out, "Domain %s re-checked: %s", d.Domain, out.Status)
}

// ---- website, recovery, copy ----

func (a *app) bucketWebsite(path string, b bucket, rest []string) error {
	if len(rest) == 0 || strings.HasPrefix(rest[0], "-") {
		return usageErr("usage: brctl bucket website NAME on|off [--index index.html] [--error error.html]")
	}
	action, rest := rest[0], rest[1:]
	fs := newFlags("bucket website")
	index := fs.String("index", "", "index document (default: index.html)")
	edoc := fs.String("error", "", "error document")
	if err := fs.Parse(rest); err != nil {
		return err
	}
	var enabled bool
	switch strings.ToLower(action) {
	case "on", "enable", "true":
		enabled = true
	case "off", "disable", "false":
		enabled = false
	default:
		return usageErr("usage: brctl bucket website NAME on|off [--index index.html] [--error error.html]")
	}
	body := map[string]any{"enabled": enabled}
	if *index != "" {
		body["indexDocument"] = *index
	}
	if *edoc != "" {
		body["errorDocument"] = *edoc
	}
	var out any
	if err := a.c.do("PUT", path+"/website", body, &out); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(out)
	}
	if enabled {
		return a.done(out, "Website hosting on for %s", b.Name)
	}
	return a.done(out, "Website hosting off for %s", b.Name)
}

func (a *app) bucketRecovery(path string, b bucket, rest []string) error {
	fs := newFlags("bucket recovery")
	prefix := fs.String("prefix", "", "only versions under this prefix")
	if err := fs.Parse(rest); err != nil {
		return err
	}
	p := path + "/recovery"
	if *prefix != "" {
		p += "?prefix=" + url.QueryEscape(*prefix)
	}
	return a.getPrint(p)
}

func (a *app) bucketRecoverySet(path string, b bucket, rest []string) error {
	fs := newFlags("bucket recovery-set")
	days := fs.Int("days", 0, "keep deleted/overwritten versions for 7, 14 or 30 days")
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if !slices.Contains([]int{7, 14, 30}, *days) {
		return usageErr("--days is 7, 14 or 30, not %d", *days)
	}
	var out any
	if err := a.c.do("PUT", path+"/recovery", map[string]any{"days": *days}, &out); err != nil {
		return err
	}
	return a.done(out, "%s keeps file versions for %d days", b.Name, *days)
}

func (a *app) bucketRecoveryRestore(path string, b bucket, rest []string) error {
	var versions []string
	for _, v := range rest {
		if !strings.HasPrefix(v, "-") {
			versions = append(versions, v)
		}
	}
	if len(versions) == 0 {
		return usageErr("usage: brctl bucket recovery-restore NAME VERSION-ID...")
	}
	var out any
	if err := a.c.do("POST", path+"/recovery/restore", map[string]any{"versions": versions}, &out); err != nil {
		return err
	}
	return a.done(out, "Restoring %d version(s) in %s", len(versions), b.Name)
}

func (a *app) bucketCopy(path string, b bucket, rest []string) error {
	fs := newFlags("bucket copy")
	name := fs.String("name", "", "new bucket to copy into (give this or --to)")
	to := fs.String("to", "", "existing bucket (id or name) to copy into")
	prefix := fs.String("prefix", "", "only this folder of the source")
	intoPrefix := fs.String("into-prefix", "", "put the files under this folder there")
	region := fs.String("region", "", "where the new bucket goes (default: the source's region)")
	if err := fs.Parse(rest); err != nil {
		return err
	}
	body := map[string]any{}
	if *name != "" && *to != "" {
		return usageErr("give --name (a new bucket) or --to (an existing bucket), not both")
	}
	switch {
	case *name != "":
		body["name"] = *name
	case *to != "":
		dest, err := a.findBucket(*to)
		if err != nil {
			return err
		}
		body["intoBucketId"] = dest.ID
	default:
		return usageErr("usage: brctl bucket copy NAME (--name NEW | --to BUCKET) [--prefix FOLDER/] [--into-prefix FOLDER/]")
	}
	if *prefix != "" {
		body["prefix"] = *prefix
	}
	if *intoPrefix != "" {
		body["destPrefix"] = *intoPrefix
	}
	if *region != "" {
		body["region"] = *region
	}
	var out any
	if err := a.c.do("POST", path+"/copy", body, &out); err != nil {
		return err
	}
	return a.done(out, "Copying %s (watch it with: brctl bucket imports %s)", b.Name, b.Name)
}
