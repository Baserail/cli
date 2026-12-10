package main

import (
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// A bucket's files, share links, usage over time and imports; and dumps of
// a database into a bucket. Files move straight between this machine and
// storage on presigned URLs the API signs; brctl never holds a bucket key.

const bucketFilesUsage = `  brctl bucket files NAME [FOLDER/] [--all]        list files and folders (--all: everything under it)
  brctl bucket upload NAME FILE [KEY|FOLDER/]       upload a file (in parts when it's large)
  brctl bucket download NAME KEY [-o FILE]         download a file
  brctl bucket del NAME KEY... | FOLDER/           delete files, or a folder and everything in it (asks first)
  brctl bucket share NAME KEY [--for 24h|3d] [--download]   a link anyone can open until it expires (1h to 7d)
  brctl bucket links NAME                          share links: those that work, then those that stopped lately
  brctl bucket unshare NAME LINK-ID | KEY | --all  turn off one link, a file's links, or every link on the bucket
  brctl bucket usage NAME [--days 30]              size each day, the biggest folders, and this month's storage bill
  brctl bucket import NAME --from aws|r2|spaces|minio|other --bucket SRC [--region R] [--endpoint URL]
                       [--prefix FOLDER/] [--into FOLDER/] [--wait]
                                                   copy another S3 bucket in; keys from SOURCE_ACCESS_KEY_ID
                                                   and SOURCE_SECRET_ACCESS_KEY
  brctl bucket imports NAME                        imports into it, with progress
  brctl bucket import-cancel NAME                  stop the running import (copied files stay; asks first)
  brctl bucket webhooks NAME                       webhooks on a bucket (object.created / object.deleted)
  brctl bucket webhook NAME URL --events object.created,object.deleted [--prefix FOLDER/]
  brctl bucket webhook-delete NAME ID              delete a webhook (asks first)
  brctl bucket webhook-test NAME ID|URL            send a test event to a webhook
  brctl bucket domains NAME                        custom domains and their DNS checks
  brctl bucket domain-add NAME DOMAIN              add a custom domain (prints the DNS records to set)
  brctl bucket domain-delete NAME DOMAIN|ID        remove a custom domain (asks first)
  brctl bucket domain-retry NAME DOMAIN|ID         re-check a domain's DNS
  brctl bucket website NAME on|off [--index index.html] [--error error.html]
  brctl bucket recovery NAME [--prefix FOLDER/]    deleted/overwritten versions kept for restore
  brctl bucket recovery-set NAME --days 7|14|30    how long file versions are kept
  brctl bucket recovery-restore NAME VERSION-ID... put kept versions back
  brctl bucket copy NAME (--name NEW | --to BUCKET) [--prefix FOLDER/] [--into-prefix FOLDER/] [--region R]
`

const dbDumpsUsage = `  brctl db dumps NAME                    daily exports to a bucket: the schedule and the latest runs
  brctl db dump-to NAME BUCKET --hour H [--prefix dumps/] [--keep DAYS]   export it to a bucket daily at H:00 UTC
  brctl db dump-to NAME off              stop the daily exports (exports already made stay)
  brctl db dump-now NAME [BUCKET]        export it to a bucket now (the schedule's if none given)
`

type object struct {
	Key          string `json:"key"`
	Size         int64  `json:"size"`
	LastModified string `json:"lastModified"`
}

type objectPage struct {
	Folders []string `json:"folders"`
	Objects []object `json:"objects"`
	Next    string   `json:"next"`
}

// bucketMore runs the commands in this file; ok is false for others.
func (a *app) bucketMore(sub string, b bucket, rest []string) (bool, error) {
	path := "/api/v1/buckets/" + b.ID
	switch sub {
	case "files":
		return true, a.bucketFiles(path, rest)
	case "put", "upload":
		return true, a.bucketPut(path, b, rest)
	case "download":
		return true, a.bucketGet(path, rest)
	case "del":
		return true, a.bucketDel(path, b, rest)
	case "share":
		return true, a.bucketShare(path, rest)
	case "links":
		return true, a.bucketLinks(path)
	case "unshare":
		return true, a.bucketUnshare(path, rest)
	case "usage":
		return true, a.bucketUsageCmd(path, b, rest)
	case "import":
		return true, a.bucketImport(path, b, rest)
	case "imports":
		return true, a.bucketImports(path)
	case "import-cancel":
		return true, a.bucketImportCancel(path, b, rest)
	case "webhooks":
		return true, a.bucketWebhooksCmd(path, b, rest)
	case "webhook":
		return true, a.bucketWebhookCreate(path, b, rest)
	case "webhook-delete":
		return true, a.bucketWebhookDeleteTest(path, b, rest, true)
	case "webhook-test":
		return true, a.bucketWebhookDeleteTest(path, b, rest, false)
	case "domains":
		return true, a.bucketDomainsCmd(path, b, rest)
	case "domain-add":
		return true, a.bucketDomainAdd(path, b, rest)
	case "domain-delete":
		return true, a.bucketDomainDeleteRetry(path, b, rest, true)
	case "domain-retry":
		return true, a.bucketDomainDeleteRetry(path, b, rest, false)
	case "website":
		return true, a.bucketWebsite(path, b, rest)
	case "recovery":
		return true, a.bucketRecovery(path, b, rest)
	case "recovery-set":
		return true, a.bucketRecoverySet(path, b, rest)
	case "recovery-restore":
		return true, a.bucketRecoveryRestore(path, b, rest)
	case "copy":
		return true, a.bucketCopy(path, b, rest)
	}
	return false, nil
}

func (a *app) bucketFiles(path string, rest []string) error {
	prefix, all := "", hasFlag(rest, "--all")
	for _, r := range rest {
		if !strings.HasPrefix(r, "-") {
			prefix = r
			if !strings.HasSuffix(prefix, "/") {
				prefix += "/"
			}
		}
	}
	var folders []string
	var objects []object
	listOne := func(p string) (objectPage, error) {
		var out objectPage
		cursor := ""
		for {
			var page objectPage
			q := url.Values{"prefix": {p}, "limit": {"1000"}}
			if cursor != "" {
				q.Set("cursor", cursor)
			}
			if err := a.c.do("GET", path+"/objects?"+q.Encode(), nil, &page); err != nil {
				return out, err
			}
			out.Folders, out.Objects = append(out.Folders, page.Folders...), append(out.Objects, page.Objects...)
			if cursor = page.Next; cursor == "" {
				return out, nil
			}
		}
	}
	queue := []string{prefix}
	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]
		page, err := listOne(p)
		if err != nil {
			return err
		}
		objects = append(objects, page.Objects...)
		if all {
			queue = append(queue, page.Folders...)
		} else {
			folders = append(folders, page.Folders...)
		}
	}
	if a.json {
		return a.printJSON(map[string]any{"prefix": prefix, "folders": folders, "objects": objects})
	}
	sort.Slice(objects, func(i, j int) bool { return objects[i].Key < objects[j].Key })
	w := a.table("NAME", "SIZE", "MODIFIED")
	for _, f := range folders {
		fmt.Fprintf(w, "%s\t-\t-\n", f)
	}
	for _, o := range objects {
		fmt.Fprintf(w, "%s\t%s\t%s\n", o.Key, humanBytes(o.Size), strings.Replace(strings.SplitN(o.LastModified, ".", 2)[0], "T", " ", 1))
	}
	return w.Flush()
}

func (a *app) bucketPut(path string, b bucket, rest []string) error {
	if len(rest) == 0 || strings.HasPrefix(rest[0], "-") {
		return usageErr("usage: brctl bucket upload NAME FILE [KEY|FOLDER/]")
	}
	file := rest[0]
	key := filepath.Base(file)
	if len(rest) > 1 && !strings.HasPrefix(rest[1], "-") {
		key = rest[1]
		if strings.HasSuffix(key, "/") {
			key += filepath.Base(file) // into a folder
		}
	}
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	ct := mime.TypeByExtension(filepath.Ext(file))
	var start struct {
		URL      string `json:"url"`
		UploadID string `json:"uploadId"`
		PartSize int64  `json:"partSize"`
		Parts    int    `json:"parts"`
	}
	if err := a.c.do("POST", path+"/uploads", map[string]any{"key": key, "size": st.Size(), "contentType": ct}, &start); err != nil {
		return err
	}
	if start.URL != "" {
		if _, err := putTo(start.URL, io.NewSectionReader(f, 0, st.Size()), st.Size(), ct); err != nil {
			return err
		}
		if err := a.c.do("POST", path+"/uploads/complete", map[string]any{"key": key, "size": st.Size()}, nil); err != nil {
			return err
		}
		return a.done(map[string]any{"bucket": b.Name, "key": key, "size": st.Size(), "parts": 1}, "Uploaded %s to %s/%s (%s)", file, b.Name, key, humanBytes(st.Size()))
	}
	type part struct {
		Number int    `json:"number"`
		ETag   string `json:"etag"`
	}
	var done []part
	abort := func(err error) error {
		_ = a.c.do("POST", path+"/uploads/abort", map[string]any{"key": key, "uploadId": start.UploadID}, nil)
		return err
	}
	for first := 1; first <= start.Parts; first += 100 {
		var nums []int
		for n := first; n < first+100 && n <= start.Parts; n++ {
			nums = append(nums, n)
		}
		var signed struct {
			URLs map[string]string `json:"urls"`
		}
		if err := a.c.do("POST", path+"/uploads/parts", map[string]any{"key": key, "uploadId": start.UploadID, "parts": nums}, &signed); err != nil {
			return abort(err)
		}
		for _, n := range nums {
			off := int64(n-1) * start.PartSize
			size := min(start.PartSize, st.Size()-off)
			etag, err := putTo(signed.URLs[strconv.Itoa(n)], io.NewSectionReader(f, off, size), size, "")
			if err != nil {
				return abort(fmt.Errorf("part %d: %w", n, err))
			}
			done = append(done, part{n, etag})
			fmt.Fprintf(a.errw(), "\r%d of %d parts", n, start.Parts)
		}
	}
	fmt.Fprintln(a.errw())
	if err := a.c.do("POST", path+"/uploads/complete", map[string]any{"key": key, "uploadId": start.UploadID, "size": st.Size(), "parts": done}, nil); err != nil {
		return abort(err)
	}
	return a.done(map[string]any{"bucket": b.Name, "key": key, "size": st.Size(), "parts": len(done)}, "Uploaded %s to %s/%s (%s, %d parts)", file, b.Name, key, humanBytes(st.Size()), len(done))
}

// putTo PUTs a body to a presigned URL and returns the ETag storage gives.
func putTo(u string, body io.Reader, size int64, contentType string) (string, error) {
	req, err := http.NewRequest(http.MethodPut, u, body)
	if err != nil {
		return "", err
	}
	req.ContentLength = size
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return "", fmt.Errorf("storage answered %d: %s", resp.StatusCode, s3Message(string(msg)))
	}
	return strings.Trim(resp.Header.Get("ETag"), `"`), nil
}

// s3Message pulls <Message> out of an S3 error body.
func s3Message(body string) string {
	if _, after, ok := strings.Cut(body, "<Message>"); ok {
		if m, _, ok := strings.Cut(after, "</Message>"); ok {
			return m
		}
	}
	return strings.TrimSpace(body)
}

func (a *app) bucketGet(path string, rest []string) error {
	if len(rest) == 0 || strings.HasPrefix(rest[0], "-") {
		return usageErr("usage: brctl bucket download NAME KEY [-o FILE]")
	}
	key := rest[0]
	fs := newFlags("download")
	file := fs.String("o", "", "where to save it (default: the file's name, here)")
	if err := fs.Parse(rest[1:]); err != nil {
		return err
	}
	if *file == "" {
		*file = filepath.Base(key)
	}
	var link struct {
		URL string `json:"url"`
	}
	if err := a.c.do("POST", path+"/objects/url", map[string]any{"key": key, "download": true}, &link); err != nil {
		return err
	}
	resp, err := http.Get(link.URL)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return fmt.Errorf("storage answered %d: %s", resp.StatusCode, s3Message(string(msg)))
	}
	part := *file + ".part"
	f, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, resp.Body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(part)
		return err
	}
	if err := os.Rename(part, *file); err != nil {
		return err
	}
	return a.done(map[string]any{"key": key, "file": *file, "size": n}, "Saved %s (%s)", *file, humanBytes(n))
}

func (a *app) bucketDel(path string, b bucket, rest []string) error {
	var keys []string
	for _, r := range rest {
		if !strings.HasPrefix(r, "-") {
			keys = append(keys, r)
		}
	}
	if len(keys) == 0 {
		return usageErr("usage: brctl bucket del NAME KEY... | FOLDER/")
	}
	if err := a.confirm(rest, fmt.Sprintf("This deletes %s from %s for good (there are no versions to go back to)", strings.Join(keys, ", "), b.Name), ""); err != nil {
		return err
	}
	if len(keys) == 1 && strings.HasSuffix(keys[0], "/") {
		total := 0
		for {
			var out struct {
				Deleted int  `json:"deleted"`
				More    bool `json:"more"`
			}
			if err := a.c.do("POST", path+"/objects/delete", map[string]any{"prefix": keys[0]}, &out); err != nil {
				return err
			}
			total += out.Deleted
			if !out.More {
				break
			}
		}
		return a.done(map[string]any{"bucket": b.Name, "prefix": keys[0], "deleted": total}, "Deleted %s (%s) from %s", keys[0], count(total, "file"), b.Name)
	}
	if err := a.c.do("POST", path+"/objects/delete", map[string]any{"keys": keys}, nil); err != nil {
		return err
	}
	return a.done(map[string]any{"bucket": b.Name, "keys": keys, "deleted": len(keys)}, "Deleted %s from %s", count(len(keys), "file"), b.Name)
}

func (a *app) bucketShare(path string, rest []string) error {
	if len(rest) == 0 || strings.HasPrefix(rest[0], "-") {
		return usageErr("usage: brctl bucket share NAME KEY [--for 24h|3d] [--download]")
	}
	fs := newFlags("share")
	dur := fs.String("for", "24h", "how long the link works: 1h to 7d")
	download := fs.Bool("download", false, "save as a file when opened")
	if err := fs.Parse(rest[1:]); err != nil {
		return err
	}
	hours, err := parseHours(*dur)
	if err != nil {
		return err
	}
	if hours > 168 {
		return usageErr("a link lasts at most 7 days (--for 7d)")
	}
	var out struct {
		URL       string `json:"url"`
		ExpiresAt string `json:"expiresAt"`
	}
	if err := a.c.do("POST", path+"/share", map[string]any{"key": rest[0], "hours": hours, "download": *download}, &out); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(out)
	}
	fmt.Fprintln(a.out, out.URL)
	fmt.Fprintf(a.errw(), "Anyone with this link can download %s until %s UTC, unless you turn it off first (brctl bucket unshare) or the file is deleted or replaced.\n", rest[0], strings.Replace(strings.SplitN(out.ExpiresAt, ".", 2)[0], "T", " ", 1))
	return nil
}

type shareLink struct {
	ID        string `json:"id"`
	Key       string `json:"key"`
	State     string `json:"state"`
	CreatedBy string `json:"createdBy"`
	ExpiresAt string `json:"expiresAt"`
	Uses      int64  `json:"uses"`
}

func (a *app) bucketLinks(path string) error {
	var out struct {
		Links []shareLink `json:"links"`
	}
	if err := a.c.do("GET", path+"/share", nil, &out); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(out.Links)
	}
	if len(out.Links) == 0 {
		fmt.Fprintln(a.out, "No share links.")
		return nil
	}
	w := a.table("ID", "FILE", "STATE", "EXPIRES (UTC)", "OPENED", "BY")
	for _, l := range out.Links {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%d\t%s\n", l.ID, l.Key, l.State, strings.Replace(strings.SplitN(l.ExpiresAt, ".", 2)[0], "T", " ", 1), l.Uses, l.CreatedBy)
	}
	return w.Flush()
}

func (a *app) bucketUnshare(path string, rest []string) error {
	if len(rest) != 1 {
		return usageErr("usage: brctl bucket unshare NAME LINK-ID | KEY | --all")
	}
	arg := rest[0]
	if isUUID(arg) {
		if err := a.c.do("DELETE", path+"/share/"+arg, nil, nil); err != nil {
			return err
		}
		return a.done(map[string]any{"revoked": 1, "id": arg}, "Turned the link off.")
	}
	body := map[string]any{}
	if arg != "--all" {
		body["key"] = arg
	}
	var out struct {
		Revoked int64 `json:"revoked"`
	}
	if err := a.c.do("POST", path+"/share/revoke", body, &out); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(out)
	}
	fmt.Fprintf(a.out, "Turned off %d link(s).\n", out.Revoked)
	return nil
}

// isUUID: a link's id rather than a file's name.
func isUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, r := range s {
		switch i {
		case 8, 13, 18, 23:
			if r != '-' {
				return false
			}
		default:
			if !strings.ContainsRune("0123456789abcdefABCDEF", r) {
				return false
			}
		}
	}
	return true
}

func (a *app) bucketUsageCmd(path string, b bucket, rest []string) error {
	fs := newFlags("usage")
	days := fs.Int("days", 30, "how many days back (7-366)")
	if err := fs.Parse(rest); err != nil {
		return err
	}
	var out struct {
		Days []struct {
			Day     string `json:"day"`
			Bytes   int64  `json:"bytes"`
			Objects int64  `json:"objects"`
		} `json:"days"`
		InventoryDay string `json:"inventoryDay"`
		Folders      []struct {
			Prefix      string `json:"prefix"`
			Bytes       int64  `json:"bytes"`
			Objects     int64  `json:"objects"`
			BytesBefore *int64 `json:"bytesBefore"`
		} `json:"folders"`
		Bill struct {
			CurrencySymbol   string  `json:"currencySymbol"`
			MinorUnits       int     `json:"minorUnits"`
			RegionName       string  `json:"regionName"`
			GBMonths         float64 `json:"gbMonths"`
			BillableGBMonths float64 `json:"billableGbMonths"`
			ChargedMinor     int64   `json:"chargedMinor"`
			PriceMinor       *int64  `json:"priceMinor"`
			Share            float64 `json:"share"`
		} `json:"bill"`
	}
	if err := a.c.do("GET", path+"/usage?days="+strconv.Itoa(*days), nil, &out); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(out)
	}
	if len(out.Days) == 0 {
		fmt.Fprintf(a.out, "%s hasn't been counted yet: the inventory runs nightly.\n", b.Name)
	} else {
		w := a.table("DAY", "SIZE", "FILES")
		for _, d := range out.Days {
			fmt.Fprintf(w, "%s\t%s\t%d\n", d.Day[:10], humanBytes(d.Bytes), d.Objects)
		}
		if err := w.Flush(); err != nil {
			return err
		}
	}
	if len(out.Folders) > 0 {
		fmt.Fprintf(a.out, "\nBiggest folders (counted %s):\n", out.InventoryDay[:10])
		w := a.table("FOLDER", "SIZE", "FILES", "CHANGE")
		for _, f := range out.Folders {
			change := "new"
			if f.BytesBefore != nil {
				change = signedBytes(f.Bytes - *f.BytesBefore)
			}
			fmt.Fprintf(w, "%s\t%s\t%d\t%s\n", f.Prefix, humanBytes(f.Bytes), f.Objects, change)
		}
		if err := w.Flush(); err != nil {
			return err
		}
	}
	bl := out.Bill
	money := func(minor int64) string {
		return bl.CurrencySymbol + strconv.FormatFloat(float64(minor)/pow10(bl.MinorUnits), 'f', bl.MinorUnits, 64)
	}
	fmt.Fprintf(a.out, "\nThis month's storage in %s (all the team's buckets there): %.2f GB-months, %.2f above the free allowance", bl.RegionName, bl.GBMonths, bl.BillableGBMonths)
	if bl.PriceMinor != nil {
		fmt.Fprintf(a.out, ", %s so far at %s per GB-month", money(bl.ChargedMinor), money(*bl.PriceMinor))
	} else {
		fmt.Fprint(a.out, "; storage isn't charged here yet")
	}
	fmt.Fprintf(a.out, ". %s is %.0f%% of it.\n", b.Name, bl.Share*100)
	return nil
}

func signedBytes(n int64) string {
	if n >= 0 {
		return "+" + humanBytes(n)
	}
	return "-" + humanBytes(-n)
}

func pow10(n int) float64 {
	f := 1.0
	for range n {
		f *= 10
	}
	return f
}

type bucketImport struct {
	ID           string `json:"id"`
	Provider     string `json:"provider"`
	SourceBucket string `json:"sourceBucket"`
	SourcePrefix string `json:"sourcePrefix"`
	Status       string `json:"status"`
	ObjectsDone  int64  `json:"objectsDone"`
	BytesDone    int64  `json:"bytesDone"`
	ObjectsTotal *int64 `json:"objectsTotal"`
	BytesTotal   *int64 `json:"bytesTotal"`
	Error        string `json:"error"`
	CreatedAt    string `json:"createdAt"`
}

func (i bucketImport) progress() string {
	s := fmt.Sprintf("%d files, %s", i.ObjectsDone, humanBytes(i.BytesDone))
	if i.BytesTotal != nil && *i.BytesTotal > 0 && i.Status == "running" {
		s += fmt.Sprintf(" of %s", humanBytes(*i.BytesTotal))
	}
	return s
}

func (a *app) bucketImport(path string, b bucket, rest []string) error {
	fs := newFlags("import")
	from := fs.String("from", "", "aws, r2, spaces, minio or other")
	src := fs.String("bucket", "", "the source bucket")
	region := fs.String("region", "", "the source's region")
	endpoint := fs.String("endpoint", "", "the source's endpoint (needed for r2, minio and other)")
	prefix := fs.String("prefix", "", "only this folder of the source")
	into := fs.String("into", "", "put the files under this folder here")
	wait := fs.Bool("wait", false, "wait until it's done, showing progress")
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if *from == "" || *src == "" {
		return usageErr("usage: brctl bucket import NAME --from aws|r2|spaces|minio|other --bucket SRC [--region R] [--endpoint URL]")
	}
	keyID, secret := os.Getenv("SOURCE_ACCESS_KEY_ID"), os.Getenv("SOURCE_SECRET_ACCESS_KEY")
	if keyID == "" || secret == "" {
		return usageErr("set SOURCE_ACCESS_KEY_ID and SOURCE_SECRET_ACCESS_KEY to a key that can list and read the source bucket")
	}
	var out struct {
		bucketImport
		Sample []string `json:"sample"`
	}
	if err := a.c.do("POST", path+"/imports", map[string]any{
		"provider": *from, "bucket": *src, "region": *region, "endpoint": *endpoint, "prefix": *prefix, "destPrefix": *into,
		"accessKeyId": keyID, "secretAccessKey": secret,
	}, &out); err != nil {
		return err
	}
	if !*wait {
		return a.done(out, "Importing %s:%s into %s; the keys worked (it holds %s)\nFollow it with brctl bucket imports %s", *from, *src, b.Name, strings.Join(out.Sample, ", "), b.Name)
	}
	fmt.Fprintf(a.errw(), "Importing %s:%s into %s; the keys worked (it holds %s)\n", *from, *src, b.Name, strings.Join(out.Sample, ", "))
	for {
		time.Sleep(5 * time.Second)
		var list struct {
			Imports []bucketImport `json:"imports"`
		}
		if err := a.c.do("GET", path+"/imports", nil, &list); err != nil {
			return err
		}
		var cur *bucketImport
		for i := range list.Imports {
			if list.Imports[i].ID == out.ID {
				cur = &list.Imports[i]
			}
		}
		if cur == nil {
			return errors.New("the import disappeared")
		}
		fmt.Fprintf(a.errw(), "\r%s: %s   ", cur.Status, cur.progress())
		switch cur.Status {
		case "done":
			fmt.Fprintf(a.errw(), "\n")
			return a.done(cur, "Imported %s into %s", cur.progress(), b.Name)
		case "failed", "cancelled":
			fmt.Fprintf(a.errw(), "\n")
			return fmt.Errorf("the import %s: %s", cur.Status, or(cur.Error, "no reason given"))
		}
	}
}

func (a *app) bucketImports(path string) error {
	var list struct {
		Imports []bucketImport `json:"imports"`
	}
	if err := a.c.do("GET", path+"/imports", nil, &list); err != nil {
		return err
	}
	if a.json {
		return a.printJSON(list.Imports)
	}
	w := a.table("SOURCE", "STATUS", "PROGRESS", "STARTED", "ERROR")
	for _, i := range list.Imports {
		src := i.Provider + ":" + i.SourceBucket
		if i.SourcePrefix != "" {
			src += "/" + i.SourcePrefix
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", src, i.Status, i.progress(), strings.SplitN(i.CreatedAt, "T", 2)[0], i.Error)
	}
	return w.Flush()
}

func (a *app) bucketImportCancel(path string, b bucket, rest []string) error {
	var list struct {
		Imports []bucketImport `json:"imports"`
	}
	if err := a.c.do("GET", path+"/imports", nil, &list); err != nil {
		return err
	}
	for _, i := range list.Imports {
		if i.Status == "queued" || i.Status == "running" {
			if err := a.confirm(rest, "This stops the import into "+b.Name+" ("+i.progress()+" so far); files already copied stay", ""); err != nil {
				return err
			}
			if err := a.c.do("POST", path+"/imports/"+i.ID+"/cancel", nil, nil); err != nil {
				return err
			}
			return a.done(i, "Stopped the import into %s (%s copied)", b.Name, i.progress())
		}
	}
	return notFoundErr("brctl bucket imports "+b.Name+" lists its imports", "no import is running into %s", b.Name)
}

// ---- dumps of a database into a bucket ----

// dbDumps runs brctl db dumps, dump-to and dump-now; ok is false for others.
func (a *app) dbDumps(sub string, d database, id string, rest []string) (bool, error) {
	path := id + "/bucket-dumps"
	switch sub {
	case "dumps":
		var out struct {
			Schedule *struct {
				BucketName string `json:"bucketName"`
				Prefix     string `json:"prefix"`
				Hour       int    `json:"hour"`
				KeepDays   *int   `json:"keepDays"`
				NextRunAt  string `json:"nextRunAt"`
			} `json:"schedule"`
			Dumps []struct {
				Key       string `json:"key"`
				Status    string `json:"status"`
				SizeBytes *int64 `json:"sizeBytes"`
				Error     string `json:"error"`
				CreatedAt string `json:"createdAt"`
			} `json:"dumps"`
		}
		if err := a.c.do("GET", path, nil, &out); err != nil {
			return true, err
		}
		if a.json {
			return true, a.printJSON(out)
		}
		if s := out.Schedule; s != nil {
			keep := "kept until you delete them"
			if s.KeepDays != nil {
				keep = fmt.Sprintf("kept %d days", *s.KeepDays)
			}
			fmt.Fprintf(a.out, "Daily at %02d:00 UTC into %s/%s%s/ (%s); next %s\n\n", s.Hour, s.BucketName, s.Prefix, d.Name, keep, strings.Replace(strings.SplitN(s.NextRunAt, ".", 2)[0], "T", " ", 1))
		} else {
			fmt.Fprintf(a.out, "No daily exports to a bucket (brctl db dump-to %s BUCKET --hour 2)\n\n", d.Name)
		}
		w := a.table("WHEN", "STATUS", "SIZE", "FILE")
		for _, x := range out.Dumps {
			size := "-"
			if x.SizeBytes != nil {
				size = humanBytes(*x.SizeBytes)
			}
			file := x.Key
			if x.Error != "" {
				file += "  (" + x.Error + ")"
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", strings.Replace(strings.SplitN(x.CreatedAt, ".", 2)[0], "T", " ", 1), x.Status, size, file)
		}
		return true, w.Flush()
	case "dump-to":
		if len(rest) == 0 || strings.HasPrefix(rest[0], "-") {
			return true, usageErr("usage: brctl db dump-to NAME BUCKET --hour H [--prefix dumps/] [--keep DAYS], or brctl db dump-to NAME off")
		}
		if rest[0] == "off" {
			if err := a.c.do("DELETE", path, nil, nil); err != nil {
				return true, err
			}
			return true, a.done(map[string]any{"database": d.Name, "schedule": nil}, "Stopped the daily exports of %s; exports already made stay", d.Name)
		}
		b, err := a.findBucket(rest[0])
		if err != nil {
			return true, err
		}
		fs := newFlags("dump-to")
		hour := fs.Int("hour", -1, "each day at this hour, UTC (0-23)")
		prefix := fs.String("prefix", "dumps/", "the folder")
		keep := fs.Int("keep", 0, "delete dumps after this many days (0: keep them)")
		if err := fs.Parse(rest[1:]); err != nil {
			return true, err
		}
		if *hour < 0 || *hour > 23 {
			return true, usageErr("give --hour, 0-23 (UTC)")
		}
		body := map[string]any{"bucketId": b.ID, "hour": *hour, "prefix": *prefix}
		if *keep > 0 {
			body["keepDays"] = *keep
		}
		if err := a.c.do("PUT", path, body, nil); err != nil {
			return true, err
		}
		msg := fmt.Sprintf("%s is dumped into %s/%s%s/ daily at %02d:00 UTC", d.Name, b.Name, strings.TrimSuffix(*prefix, "/")+"/", d.Name, *hour)
		if *keep > 0 {
			msg += fmt.Sprintf("; each kept %d days (an expiry rule on the folder)", *keep)
		}
		return true, a.done(map[string]any{"database": d.Name, "bucket": b.Name, "prefix": *prefix, "hour": *hour, "keepDays": *keep}, "%s", msg)
	case "dump-now":
		body := map[string]any{}
		if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
			b, err := a.findBucket(rest[0])
			if err != nil {
				return true, err
			}
			body["bucketId"] = b.ID
		}
		var out struct {
			Key string `json:"key"`
		}
		if err := a.c.do("POST", path+"/run", body, &out); err != nil {
			return true, err
		}
		return true, a.done(out, "Dumping %s into %s; brctl db dumps %s shows when it's there", d.Name, out.Key, d.Name)
	}
	return false, nil
}
