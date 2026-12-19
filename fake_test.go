package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const testToken = "sb-test-token"

// fakeSpace is a SilverBullet server holding a few files, shaped as SilverBullet's /.fs API answers. It refuses requests without the test token.
type fakeSpace struct {
	mu       sync.Mutex
	files    map[string]string
	modified map[string]int64
	// puts records every write that reached it, by path.
	puts []string
	// requests counts every request, for tests that check nothing was sent.
	requests int
	// listing, when set, replaces the file list body.
	listing []byte
	// badHeaders records requests that lacked the sync or auth headers.
	badHeaders []string
	server     *httptest.Server
}

func newFakeSpace(t *testing.T, files map[string]string) *fakeSpace {
	t.Helper()
	f := &fakeSpace{files: files, modified: map[string]int64{}}
	for name := range files {
		f.modified[name] = 1766138645123 // 2025-12-19T10:04:05.123Z
	}
	f.server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.server.Close)
	return f
}

func etagOf(content string) string {
	sum := sha256.Sum256([]byte(content))
	return `"sha256:` + hex.EncodeToString(sum[:]) + `"`
}

func (f *fakeSpace) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests++
	if r.Header.Get("X-Sync-Mode") != "true" {
		f.badHeaders = append(f.badHeaders, r.Method+" "+r.URL.Path+" without X-Sync-Mode")
	}
	if r.Header.Get("Authorization") != "Bearer "+testToken {
		// SilverBullet sends an API request without a session to its sign-in page.
		http.Redirect(w, r, "/.auth", http.StatusFound)
		return
	}
	if r.URL.Path == "/.fs" || r.URL.Path == "/.fs/" {
		w.Header().Set("Content-Type", "application/json")
		if f.listing != nil {
			_, _ = w.Write(f.listing)
			return
		}
		var list []map[string]any
		for name, content := range f.files {
			list = append(list, map[string]any{
				"name": name, "created": int64(1766000000000), "lastModified": f.modified[name],
				"contentType": "text/markdown", "size": len(content), "perm": "rw",
			})
		}
		_ = json.NewEncoder(w).Encode(list)
		return
	}
	name, ok := strings.CutPrefix(r.URL.Path, "/.fs/")
	if !ok {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<html>SilverBullet</html>"))
		return
	}
	content, exists := f.files[name]
	switch r.Method {
	case http.MethodGet:
		if !exists {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("ETag", etagOf(content))
		w.Header().Set("X-Last-Modified", strconv.FormatInt(f.modified[name], 10))
		w.Header().Set("X-Permission", "rw")
		_, _ = w.Write([]byte(content))
	case http.MethodPut:
		if m := r.Header.Get("If-Match"); m != "" && (!exists || m != etagOf(content)) {
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		if r.Header.Get("If-None-Match") == "*" && exists {
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		body, _ := io.ReadAll(r.Body)
		f.files[name] = string(body)
		f.modified[name] += 1000
		f.puts = append(f.puts, name)
		w.Header().Set("ETag", etagOf(string(body)))
		w.WriteHeader(http.StatusOK)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (f *fakeSpace) content(name string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.files[name]
}

func (f *fakeSpace) set(name, content string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[name] = content
	f.modified[name] += 5000
}

func (f *fakeSpace) putCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.puts)
}
