package main

import (
	"fmt"
	"strings"
)

// Static sites from Git: a GitHub repository built into a bucket that is
// served as a website (createSite). No server runs; a site costs only its
// storage. Pushes to the branch rebuild it; brctl site rebuild does too.

type siteBuild struct {
	ID        string `json:"id"`
	BucketID  string `json:"bucketId"`
	RepoURL   string `json:"repoUrl"`
	Ref       string `json:"ref"`
	CommitSHA string `json:"commitSha"`
	Framework string `json:"framework"`
	Status    string `json:"status"`
	Error     string `json:"error"`
	CreatedAt string `json:"createdAt"`
	UpdatedAt string `json:"updatedAt"`
}

type siteBucket struct {
	bucket
	Website *struct {
		Enabled bool   `json:"enabled"`
		URL     string `json:"url"`
	} `json:"website"`
}

const siteUsage = `  brctl site create NAME --repo https://github.com/OWNER/REPO [--branch B] [--framework F] [--region R]
                                        build a GitHub repository into a website at https://NAME.<region web address>;
                                        it goes in the project in use (--project NAME); pushes to the branch rebuild it
  brctl site rebuild NAME               build the site again from the latest commit on its branch
  brctl site builds NAME                the site's recent builds, newest first
                                        a site is a bucket: brctl bucket show, domain-add and delete work on it too
`

func (a *app) site(args []string) error {
	if len(args) == 0 {
		args = []string{"help"}
	}
	sub, args := args[0], args[1:]
	switch sub {
	case "create":
		return a.createSite(args)
	case "help":
		fmt.Fprint(a.out, siteUsage)
		return nil
	case "rebuild", "builds":
	default:
		return &cliError{Code: exitUsage, Msg: fmt.Sprintf("unknown command: brctl site %s", sub), Hint: "brctl site --help lists the site commands"}
	}
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return usageErr("brctl site %s needs the site's name, e.g. brctl site %s my-portfolio", sub, sub)
	}
	b, err := a.findBucket(args[0])
	if err != nil {
		return err
	}
	path := "/api/v1/buckets/" + b.ID + "/site/builds"
	if sub == "rebuild" {
		var build siteBuild
		if err := a.c.do("POST", path, nil, &build); err != nil {
			return err
		}
		return a.done(build, "Build %s queued for %s (%s); brctl site builds %s shows how it goes", build.ID, b.Name, branchText(build.Ref), b.Name)
	}
	var out struct {
		Builds []siteBuild `json:"builds"`
	}
	if err := a.c.do("GET", path, nil, &out); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(out.Builds)
	}
	w := a.table("ID", "STATUS", "BRANCH", "COMMIT", "STARTED", "ERROR")
	for _, bd := range out.Builds {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", bd.ID, bd.Status, branchText(bd.Ref), orDash(shortSHA(bd.CommitSHA)), orDash(bd.CreatedAt), orDash(bd.Error))
	}
	return w.Flush()
}

func (a *app) createSite(args []string) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return usageErr("brctl site create needs a name, e.g. brctl site create my-portfolio --repo https://github.com/you/portfolio")
	}
	fs := newFlags("site create")
	repo := fs.String("repo", "", "the GitHub repository, like https://github.com/you/portfolio")
	branch := fs.String("branch", "", "the branch to build and follow; the repository's default branch if empty")
	framework := fs.String("framework", "", "the framework's name, for display only (like Astro)")
	region := fs.String("region", "", "region id; the default region if empty")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if strings.TrimSpace(*repo) == "" {
		return usageErr("--repo is required: the GitHub repository to build, like https://github.com/you/portfolio")
	}
	p, err := a.project("")
	if err != nil {
		return err
	}
	body := map[string]any{"name": args[0], "repoUrl": *repo}
	if e, ok, err := a.currentEnv(p); err != nil {
		return err
	} else if ok {
		body["environmentId"] = e.ID
	}
	if *branch != "" {
		body["ref"] = *branch
	}
	if *framework != "" {
		body["framework"] = *framework
	}
	if *region != "" {
		body["region"] = *region
	}
	var out struct {
		Bucket siteBucket `json:"bucket"`
		Build  siteBuild  `json:"build"`
	}
	if err := a.c.do("POST", a.projectBase(p)+"/sites", body, &out); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(out)
	}
	fmt.Fprintf(a.out, "Created %s in %s; the first build (%s) is queued.\n", out.Bucket.Name, out.Bucket.RegionName, out.Build.ID)
	if out.Bucket.Website != nil && out.Bucket.Website.URL != "" {
		fmt.Fprintf(a.out, "It will be at %s once the build is ready.\n", out.Bucket.Website.URL)
	}
	fmt.Fprintf(a.out, "Follow the build: brctl site builds %s\n", out.Bucket.Name)
	return nil
}

func branchText(ref string) string {
	if ref == "" {
		return "default branch"
	}
	return ref
}

func shortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}
