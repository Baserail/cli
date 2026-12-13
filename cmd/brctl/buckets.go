package main

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// Object storage: S3-compatible buckets.

type bucket struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Region        string `json:"region"`
	RegionName    string `json:"regionName"`
	Status        string `json:"status"`
	Endpoint      string `json:"endpoint"`
	SigningRegion string `json:"signingRegion"`
	SizeBytes     int64  `json:"sizeBytes"`
	Objects       int64  `json:"objects"`
	QuotaBytes    *int64 `json:"quotaBytes,omitempty"`
	CORS          []any  `json:"cors"`
	Expiry        []struct {
		Prefix string `json:"prefix"`
		Days   int    `json:"days"`
	} `json:"expiry"`
	Site      *bucketSite `json:"site,omitempty"`
	CreatedAt string      `json:"createdAt"`
}

// bucketSite: set when the bucket is a static site built from Git (brctl site).
type bucketSite struct {
	RepoURL   string `json:"repoUrl"`
	Ref       string `json:"ref"`
	Framework string `json:"framework,omitempty"`
}

type bucketKey struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	AccessKeyID string `json:"accessKeyId"`
	Access      string `json:"access"`
	CreatedAt   string `json:"createdAt"`
}

type bucketKeySecret struct {
	bucketKey
	SecretAccessKey string `json:"secretAccessKey"`
	Endpoint        string `json:"endpoint"`
	SigningRegion   string `json:"signingRegion"`
	Bucket          string `json:"bucket"`
}

const bucketUsage = `  brctl bucket list
  brctl bucket create NAME [--region R]
  brctl bucket show NAME
  brctl bucket keys NAME
  brctl bucket key NAME KEY-NAME [--read]   make a key (read-write, or read-only); prints it as environment variables
  brctl bucket env NAME KEY-NAME            print an existing key as environment variables
  brctl bucket revoke NAME KEY-NAME         the key stops working at once (asks first)
  brctl bucket cap NAME GB|off              refuse uploads past this size
  brctl bucket delete NAME                  delete it and every file in it (asks you to type its name)
`

func (a *app) buckets() ([]bucket, error) {
	slug, err := a.teamSlug()
	if err != nil {
		return nil, err
	}
	var out struct {
		Buckets []bucket `json:"buckets"`
	}
	err = a.c.do("GET", "/api/v1/teams/"+url.PathEscape(slug)+"/buckets", nil, &out)
	return out.Buckets, err
}

func (a *app) findBucket(name string) (bucket, error) {
	bs, err := a.buckets()
	if err != nil {
		return bucket{}, err
	}
	for _, b := range bs {
		if b.Name == name || b.ID == name {
			return b, nil
		}
	}
	return bucket{}, notFoundErr("brctl bucket list shows the team's buckets; add --team SLUG for another team's", "no bucket called %q", name)
}

func (a *app) findKey(b bucket, name string) (bucketKey, error) {
	var out struct {
		Keys []bucketKey `json:"keys"`
	}
	if err := a.c.do("GET", "/api/v1/buckets/"+b.ID+"/keys", nil, &out); err != nil {
		return bucketKey{}, err
	}
	for _, k := range out.Keys {
		if k.Name == name || k.ID == name || k.AccessKeyID == name {
			return k, nil
		}
	}
	return bucketKey{}, notFoundErr("brctl bucket keys "+b.Name+" lists them", "%s has no key called %q", b.Name, name)
}

func (a *app) bucket(args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	sub, args := args[0], args[1:]
	switch sub {
	case "list", "ls":
		bs, err := a.buckets()
		if err != nil {
			return err
		}
		if a.json {
			return a.printJSON(bs)
		}
		w := a.table("NAME", "STATUS", "SIZE", "OBJECTS", "REGION")
		for _, b := range bs {
			fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%s\n", b.Name, b.Status, humanBytes(b.SizeBytes), b.Objects, b.Region)
		}
		return w.Flush()
	case "create":
		return a.createBucket(args)
	case "help":
		fmt.Fprint(a.out, bucketUsage+bucketFilesUsage)
		return nil
	}
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return usageErr("brctl bucket %s needs a bucket name", sub)
	}
	b, err := a.findBucket(args[0])
	if err != nil {
		return err
	}
	rest := args[1:]
	path := "/api/v1/buckets/" + b.ID
	keyName := func() (string, error) {
		if len(rest) == 0 || strings.HasPrefix(rest[0], "-") {
			return "", usageErr("brctl bucket %s %s needs a key name", sub, b.Name)
		}
		return rest[0], nil
	}
	if ok, err := a.bucketMore(sub, b, rest); ok {
		return err
	}
	switch sub {
	case "show", "get":
		if err := a.c.do("GET", path, nil, &b); err != nil {
			return err
		}
		if a.json {
			return a.printJSON(b)
		}
		capText := "none"
		if b.QuotaBytes != nil {
			capText = humanBytes(*b.QuotaBytes)
		}
		fmt.Fprintf(a.out, "%s\n  status    %s\n  region    %s (%s)\n  endpoint  %s (path-style, sign for %s)\n  stored    %s in %d objects\n  cap       %s\n  CORS      %s\n  expiry    %s\n",
			b.Name, b.Status, b.RegionName, b.Region, or(b.Endpoint, "-"), b.SigningRegion, humanBytes(b.SizeBytes), b.Objects, capText, count(len(b.CORS), "rule"), count(len(b.Expiry), "rule"))
		if b.Site != nil {
			fmt.Fprintf(a.out, "  site      built from %s (%s); brctl site builds %s\n", b.Site.RepoURL, branchText(b.Site.Ref), b.Name)
		}
		return nil
	case "keys":
		var out struct {
			Keys []bucketKey `json:"keys"`
		}
		if err := a.c.do("GET", path+"/keys", nil, &out); err != nil {
			return err
		}
		if a.json {
			return a.printJSON(out.Keys)
		}
		w := a.table("NAME", "ACCESS KEY ID", "ACCESS", "CREATED")
		for _, k := range out.Keys {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", k.Name, k.AccessKeyID, k.Access, strings.SplitN(k.CreatedAt, "T", 2)[0])
		}
		return w.Flush()
	case "key":
		name, err := keyName()
		if err != nil {
			return err
		}
		access := "readwrite"
		if hasFlag(rest, "--read") {
			access = "read"
		}
		var s bucketKeySecret
		if err := a.c.do("POST", path+"/keys", map[string]string{"name": name, "access": access}, &s); err != nil {
			return err
		}
		return a.printKey(s)
	case "env":
		name, err := keyName()
		if err != nil {
			return err
		}
		k, err := a.findKey(b, name)
		if err != nil {
			return err
		}
		var s bucketKeySecret
		if err := a.c.do("GET", path+"/keys/"+k.ID+"/secret", nil, &s); err != nil {
			return err
		}
		return a.printKey(s)
	case "revoke":
		name, err := keyName()
		if err != nil {
			return err
		}
		k, err := a.findKey(b, name)
		if err != nil {
			return err
		}
		if err := a.confirm(rest, "This revokes "+k.Name+" ("+k.AccessKeyID+") on "+b.Name+"; anything using it stops working at once", ""); err != nil {
			return err
		}
		if err := a.c.do("DELETE", path+"/keys/"+k.ID, nil, nil); err != nil {
			return err
		}
		return a.done(map[string]any{"bucket": b.Name, "revoked": k}, "Revoked %s on %s", k.Name, b.Name)
	case "cap":
		if len(rest) == 0 {
			return usageErr("usage: brctl bucket cap NAME GB|off")
		}
		var quota any
		if rest[0] != "off" {
			gb, err := strconv.ParseFloat(rest[0], 64)
			if err != nil || gb <= 0 {
				return usageErr("%q isn't a size in GB (or off)", rest[0])
			}
			quota = int64(gb * (1 << 30))
		}
		// The API replaces all the settings: keep CORS and expiry as they are.
		if err := a.c.do("GET", path, nil, &b); err != nil {
			return err
		}
		if err := a.c.do("PUT", path+"/settings", map[string]any{"quotaBytes": quota, "cors": b.CORS, "expiry": b.Expiry}, &b); err != nil {
			return err
		}
		if quota == nil {
			return a.done(b, "%s has no size cap", b.Name)
		}
		return a.done(b, "%s is capped at %s; uploads past it are refused", b.Name, humanBytes(*b.QuotaBytes))
	case "delete", "rm":
		if err := a.confirm(rest, fmt.Sprintf("This deletes %s and every file in it (%s, %s), for good", b.Name, humanBytes(b.SizeBytes), count(int(b.Objects), "file")), b.Name); err != nil {
			return err
		}
		if err := a.c.do("DELETE", path, nil, nil); err != nil {
			return err
		}
		return a.done(map[string]any{"bucket": b.Name, "id": b.ID, "deleting": true}, "Deleting %s; its keys have stopped working", b.Name)
	}
	return &cliError{Code: exitUsage, Msg: fmt.Sprintf("unknown command: brctl bucket %s", sub), Hint: "brctl bucket --help lists the bucket commands"}
}

func (a *app) createBucket(args []string) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return usageErr("brctl bucket create needs a name, e.g. brctl bucket create acme-uploads")
	}
	fs := newFlags("create")
	region := fs.String("region", "", "region id; the default region if empty")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	slug, err := a.teamSlug()
	if err != nil {
		return err
	}
	body := map[string]any{"name": args[0]}
	if err := a.placement(body); err != nil {
		return err
	}
	if *region != "" {
		body["region"] = *region
	}
	var b bucket
	if err := a.c.do("POST", "/api/v1/teams/"+url.PathEscape(slug)+"/buckets", body, &b); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(b)
	}
	fmt.Fprintf(a.out, "Created %s in %s. Make a key: brctl bucket key %s app\n", b.Name, b.RegionName, b.Name)
	return nil
}

// printKey prints a key as environment variables (or JSON).
func (a *app) printKey(s bucketKeySecret) error {
	if a.json {
		return a.printJSON(s)
	}
	fmt.Fprintf(a.out, "S3_ENDPOINT=%s\nS3_BUCKET=%s\nAWS_REGION=%s\nAWS_ACCESS_KEY_ID=%s\nAWS_SECRET_ACCESS_KEY=%s\n",
		s.Endpoint, s.Bucket, s.SigningRegion, s.AccessKeyID, s.SecretAccessKey)
	return nil
}

func humanBytes(n int64) string {
	units := []string{"B", "KB", "MB", "GB", "TB"}
	f, i := float64(n), 0
	for f >= 1024 && i < len(units)-1 {
		f /= 1024
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%d B", n)
	}
	return fmt.Sprintf("%.1f %s", f, units[i])
}

func count(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}
