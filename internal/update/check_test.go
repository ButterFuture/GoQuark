package update

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// No test may read or write the real user cache.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "goquark-update-test-")
	if err != nil {
		panic(err)
	}
	cachePath = func() string { return filepath.Join(dir, "update-cache.json") }
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

const testRepo = "o/r"

type fakeGitHub struct {
	apiCalls    atomic.Int32
	apiStatus   int // 0 = serve the release
	etag        string
	tag         string
	webFails    bool
	missingSums bool
}

// setup serves a fake GitHub (API, web and raw hosts under one TLS server)
// and gives the test its own cache file and clock.
func (f *fakeGitHub) setup(t *testing.T) {
	t.Helper()
	mux := http.NewServeMux()
	srv := testServer(t, mux)
	mux.HandleFunc("/api/repos/o/r/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		f.apiCalls.Add(1)
		if f.apiStatus != 0 {
			http.Error(w, `{"message":"API rate limit exceeded"}`, f.apiStatus)
			return
		}
		if f.etag != "" && r.Header.Get("If-None-Match") == f.etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", f.etag)
		fmt.Fprintf(w, `{"tag_name":%q,"html_url":"https://github.com/o/r/releases/tag/%s","body":"api notes","assets":[]}`, f.tag, f.tag)
	})
	mux.HandleFunc("/web/o/r/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		if f.webFails {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		http.Redirect(w, r, srv.URL+"/web/o/r/releases/tag/"+f.tag, http.StatusFound)
	})
	mux.HandleFunc("/web/o/r/releases/download/", func(w http.ResponseWriter, r *http.Request) {
		name := r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]
		if r.Method != http.MethodHead || (name == SumsAssetName && f.missingSums) {
			http.NotFound(w, r)
			return
		}
		if name != SumsAssetName && name != ExpectedAssetName(f.tag) {
			http.NotFound(w, r)
			return
		}
	})
	mux.HandleFunc("/raw/o/r/", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "# Changelog\n\n## [Unreleased]\n- later\n\n## [%s] — 2026-11-11\n\n### Fixed\n- web notes\n\n## [1.0.0]\n- old\n", NormalizeVersion(f.tag))
	})

	prev := [3]string{apiBase, webBase, rawBase}
	apiBase, webBase, rawBase = srv.URL+"/api", srv.URL+"/web", srv.URL+"/raw"
	prevCache, prevNow := cachePath, now
	file := filepath.Join(t.TempDir(), "update-cache.json")
	cachePath = func() string { return file }
	t.Cleanup(func() {
		apiBase, webBase, rawBase = prev[0], prev[1], prev[2]
		cachePath, now = prevCache, prevNow
	})
}

func TestCheckReusesCacheAndRevalidatesWithETag(t *testing.T) {
	f := &fakeGitHub{tag: "v1.2.0", etag: `"abc"`}
	f.setup(t)
	ctx := context.Background()

	for i := 0; i < 3; i++ {
		res, err := Check(ctx, "1.2.0", testRepo)
		if err != nil {
			t.Fatal(err)
		}
		if res.Latest != "1.2.0" || res.UpdateAvailable {
			t.Fatalf("res = %+v", res)
		}
	}
	if n := f.apiCalls.Load(); n != 1 {
		t.Fatalf("passive checks made %d API calls, want 1", n)
	}

	res, err := CheckFresh(ctx, "1.2.0", testRepo)
	if err != nil {
		t.Fatal(err)
	}
	if n := f.apiCalls.Load(); n != 2 {
		t.Fatalf("CheckFresh made %d API calls in total, want 2", n)
	}
	if res.Latest != "1.2.0" || res.Notes != "api notes" {
		t.Fatalf("304 did not reuse the cached release: %+v", res)
	}

	// An hour later the cache is stale and a passive check asks again.
	now = func() time.Time { return time.Now().Add(2 * cacheTTL) }
	if _, err := Check(ctx, "1.2.0", testRepo); err != nil {
		t.Fatal(err)
	}
	if n := f.apiCalls.Load(); n != 3 {
		t.Fatalf("expired cache: %d API calls in total, want 3", n)
	}
}

func TestCheckFallsBackToWebWhenRateLimited(t *testing.T) {
	f := &fakeGitHub{tag: "v9.9.9", apiStatus: http.StatusForbidden}
	f.setup(t)

	res, err := Check(context.Background(), "1.2.0", testRepo)
	if err != nil {
		t.Fatal(err)
	}
	if !res.UpdateAvailable || !res.CanApply || res.Latest != "9.9.9" {
		t.Fatalf("res = %+v", res)
	}
	wantAsset := webBase + "/o/r/releases/download/v9.9.9/" + ExpectedAssetName("9.9.9")
	if res.AssetURL != wantAsset || !strings.HasSuffix(res.SumsURL, "/v9.9.9/SHA256SUMS") {
		t.Fatalf("asset=%q sums=%q", res.AssetURL, res.SumsURL)
	}
	if res.Notes != "### Fixed\n- web notes" {
		t.Fatalf("notes = %q", res.Notes)
	}
	if !strings.HasSuffix(res.ReleaseURL, "/o/r/releases/tag/v9.9.9") {
		t.Fatalf("release url = %q", res.ReleaseURL)
	}

	// The fallback result is cached like any other.
	calls := f.apiCalls.Load()
	if _, err := Check(context.Background(), "1.2.0", testRepo); err != nil {
		t.Fatal(err)
	}
	if f.apiCalls.Load() != calls {
		t.Fatal("cached fallback result not reused")
	}
}

func TestWebFallbackWithoutSumsCannotApply(t *testing.T) {
	f := &fakeGitHub{tag: "v9.9.9", apiStatus: http.StatusTooManyRequests, missingSums: true}
	f.setup(t)

	res, err := Check(context.Background(), "1.2.0", testRepo)
	if err != nil {
		t.Fatal(err)
	}
	if !res.UpdateAvailable || res.CanApply || res.SumsURL != "" {
		t.Fatalf("res = %+v", res)
	}
}

func TestStaleCacheServesPassiveCheckOnly(t *testing.T) {
	f := &fakeGitHub{tag: "v1.2.0"}
	f.setup(t)
	ctx := context.Background()
	if _, err := Check(ctx, "1.2.0", testRepo); err != nil {
		t.Fatal(err)
	}

	f.apiStatus, f.webFails = http.StatusForbidden, true
	now = func() time.Time { return time.Now().Add(2 * cacheTTL) }

	res, err := Check(ctx, "1.2.0", testRepo)
	if err != nil || res.Latest != "1.2.0" {
		t.Fatalf("passive check with stale cache: res=%+v err=%v", res, err)
	}
	if _, err := CheckFresh(ctx, "1.2.0", testRepo); err == nil ||
		!strings.Contains(err.Error(), "403") || !strings.Contains(err.Error(), "fallback") {
		t.Fatalf("CheckFresh err = %v, want API and fallback errors", err)
	}
}

func TestCacheIgnoresOtherRepo(t *testing.T) {
	f := &fakeGitHub{tag: "v1.2.0"}
	f.setup(t)
	saveCache(&releaseCache{Repo: "x/y", FetchedAt: time.Now(), Release: ghRelease{TagName: "v0.0.1"}})
	res, err := Check(context.Background(), "1.2.0", testRepo)
	if err != nil || res.Latest != "1.2.0" || f.apiCalls.Load() != 1 {
		t.Fatalf("res=%+v err=%v calls=%d", res, err, f.apiCalls.Load())
	}
}

func TestChangelogSection(t *testing.T) {
	src := "## [Unreleased]\n- x\n\n## [1.2.0] — 2026-10-28\n\n### Added\n- a\n\n## [1.1.0]\n- b\n"
	if got := changelogSection(strings.NewReader(src), "1.2.0"); got != "### Added\n- a" {
		t.Fatalf("got %q", got)
	}
	if got := changelogSection(strings.NewReader(src), "1.2"); got != "" {
		t.Fatalf("prefix version matched: %q", got)
	}
}
