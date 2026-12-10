package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// TestBucketUploadInParts: a large file goes up in the parts the API asks
// for, each to its own signed URL, and is joined with every part's ETag; a
// share link asks for the hours given.
func TestBucketUploadInParts(t *testing.T) {
	var mu sync.Mutex
	stored := map[int][]byte{}
	var completed map[string]any
	var shared map[string]any
	mux := http.NewServeMux()
	var srv *httptest.Server
	mux.HandleFunc("POST /api/v1/buckets/b1/uploads", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"key": "big.bin", "uploadId": "u1", "partSize": 4, "parts": 3})
	})
	mux.HandleFunc("POST /api/v1/buckets/b1/uploads/parts", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Parts []int `json:"parts"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		urls := map[string]string{}
		for _, n := range in.Parts {
			urls[fmt.Sprint(n)] = fmt.Sprintf("%s/s3/part?n=%d", srv.URL, n)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"urls": urls})
	})
	mux.HandleFunc("PUT /s3/part", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var n int
		_, _ = fmt.Sscan(r.URL.Query().Get("n"), &n)
		mu.Lock()
		stored[n] = b
		mu.Unlock()
		w.Header().Set("ETag", fmt.Sprintf(`"etag-%d"`, n))
	})
	mux.HandleFunc("POST /api/v1/buckets/b1/uploads/complete", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&completed)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /api/v1/buckets/b1/share", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&shared)
		_ = json.NewEncoder(w).Encode(map[string]any{"url": "https://s3.test/files/a?sig", "expiresAt": "2026-12-04T10:00:00Z"})
	})
	var unshared map[string]any
	var deletedLink string
	mux.HandleFunc("POST /api/v1/buckets/b1/share/revoke", func(w http.ResponseWriter, r *http.Request) {
		unshared = nil
		_ = json.NewDecoder(r.Body).Decode(&unshared)
		_ = json.NewEncoder(w).Encode(map[string]any{"revoked": 2})
	})
	mux.HandleFunc("DELETE /api/v1/buckets/b1/share/{link}", func(w http.ResponseWriter, r *http.Request) {
		deletedLink = r.PathValue("link")
		w.WriteHeader(http.StatusNoContent)
	})
	srv = httptest.NewServer(mux)
	defer srv.Close()

	file := filepath.Join(t.TempDir(), "big.bin")
	if err := os.WriteFile(file, []byte("aaaabbbbcc"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	a := &app{c: &client{cfg: config{API: srv.URL, Token: "t"}, http: srv.Client()}, out: &out}
	b := bucket{ID: "b1", Name: "files"}
	if ok, err := a.bucketMore("upload", b, []string{file}); !ok || err != nil {
		t.Fatalf("upload: %v %v", ok, err)
	}
	if string(stored[1]) != "aaaa" || string(stored[2]) != "bbbb" || string(stored[3]) != "cc" {
		t.Fatalf("parts: %v", stored)
	}
	parts, _ := json.Marshal(completed["parts"])
	if completed["uploadId"] != "u1" || string(parts) != `[{"etag":"etag-1","number":1},{"etag":"etag-2","number":2},{"etag":"etag-3","number":3}]` {
		t.Fatalf("complete: %v", completed)
	}
	if !strings.Contains(out.String(), "3 parts") {
		t.Fatalf("output: %s", out.String())
	}

	out.Reset()
	if _, err := a.bucketMore("share", b, []string{"a", "--for", "3d"}); err != nil {
		t.Fatal(err)
	}
	if shared["hours"] != float64(72) || shared["key"] != "a" || strings.TrimSpace(out.String()) != "https://s3.test/files/a?sig" {
		t.Fatalf("share: %v %q", shared, out.String())
	}
	if _, err := a.bucketMore("share", b, []string{"a", "--for", "8d"}); err == nil {
		t.Fatal("a link past 7 days was asked for")
	}

	// unshare: a link's id, a file, or everything.
	id := "0b6c3c1e-2f7a-4b9e-9d51-6b1f0a3c2d4e"
	if _, err := a.bucketMore("unshare", b, []string{id}); err != nil || deletedLink != id {
		t.Fatalf("unshare id: %v %q", err, deletedLink)
	}
	if _, err := a.bucketMore("unshare", b, []string{"docs/a.pdf"}); err != nil || unshared["key"] != "docs/a.pdf" {
		t.Fatalf("unshare key: %v %v", err, unshared)
	}
	if _, err := a.bucketMore("unshare", b, []string{"--all"}); err != nil || len(unshared) != 0 {
		t.Fatalf("unshare all: %v %v", err, unshared)
	}
	if _, err := a.bucketMore("unshare", b, nil); err == nil {
		t.Fatal("unshare with nothing to turn off")
	}
}
