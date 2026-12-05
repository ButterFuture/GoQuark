package update

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// GitHub endpoints. Vars only so tests can point them at a local server.
var (
	apiBase = "https://api.github.com"
	webBase = "https://github.com"
	rawBase = "https://raw.githubusercontent.com"
)

// cacheTTL is how long a passive Check reuses the last release it saw.
// Unauthenticated GitHub API calls are limited to 60 an hour per IP, shared by
// everyone behind it; without the cache every `goquark version`, TUI start and
// MCP status call spent one.
const cacheTTL = time.Hour

// cachePath is where the last release lookup is kept. A var so tests can
// redirect it; an empty path disables the cache.
var cachePath = func() string {
	d, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(d, "goquark", "update-cache.json")
}

var now = time.Now

type releaseCache struct {
	Repo      string    `json:"repo"`
	FetchedAt time.Time `json:"fetched_at"`
	ETag      string    `json:"etag,omitempty"`
	Release   ghRelease `json:"release"`
}

func loadCache(repo string) *releaseCache {
	p := cachePath()
	if p == "" {
		return nil
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	var c releaseCache
	if json.Unmarshal(b, &c) != nil || c.Repo != repo || c.Release.TagName == "" {
		return nil
	}
	return &c
}

// saveCache is best effort: a cache that cannot be written only means the
// next check asks GitHub again.
func saveCache(c *releaseCache) {
	p := cachePath()
	if p == "" {
		return
	}
	b, err := json.Marshal(c)
	if err != nil {
		return
	}
	if os.MkdirAll(filepath.Dir(p), 0o755) != nil {
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".update-cache-*")
	if err != nil {
		return
	}
	_, werr := tmp.Write(b)
	cerr := tmp.Close()
	if werr != nil || cerr != nil || os.Rename(tmp.Name(), p) != nil {
		os.Remove(tmp.Name())
	}
}

// latestRelease finds the latest release of repo, in this order:
//  1. the local cache, if it is under an hour old and force is false;
//  2. the GitHub API, conditionally on the cached ETag (a 304 is free);
//  3. the github.com web pages, which the API rate limit does not cover;
//  4. a stale cache entry, for a passive check only.
func latestRelease(ctx context.Context, repo string, force bool) (*ghRelease, error) {
	c := loadCache(repo)
	if c != nil && !force {
		age := now().Sub(c.FetchedAt)
		if age >= 0 && age < cacheTTL {
			return &c.Release, nil
		}
	}
	etag := ""
	if c != nil {
		etag = c.ETag
	}
	rel, newTag, notModified, apiErr := fetchLatestAPI(ctx, repo, etag)
	if apiErr == nil {
		if notModified {
			c.FetchedAt = now()
			saveCache(c)
			return &c.Release, nil
		}
		saveCache(&releaseCache{Repo: repo, FetchedAt: now(), ETag: newTag, Release: *rel})
		return rel, nil
	}
	if ctx.Err() != nil {
		return nil, apiErr
	}
	rel, webErr := fetchLatestWeb(ctx, repo)
	if webErr == nil {
		saveCache(&releaseCache{Repo: repo, FetchedAt: now(), Release: *rel})
		return rel, nil
	}
	if c != nil && !force {
		return &c.Release, nil
	}
	return nil, fmt.Errorf("%v (fallback via github.com: %v)", apiErr, webErr)
}

// fetchLatestAPI asks the releases API. With etag set it is a conditional
// request; notModified reports a 304, which GitHub does not count against the
// rate limit.
func fetchLatestAPI(ctx context.Context, repo, etag string) (rel *ghRelease, newTag string, notModified bool, err error) {
	u, err := requireGitHubURL(fmt.Sprintf("%s/repos/%s/releases/latest", apiBase, repo))
	if err != nil {
		return nil, "", false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, "", false, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", UserAgent)
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	setAuth(req)
	resp, err := newHTTPClient(30 * time.Second).Do(req)
	if err != nil {
		return nil, "", false, fmt.Errorf("github api: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode == http.StatusNotModified && etag != "" {
		return nil, "", true, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, "", false, fmt.Errorf("github api %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	var r ghRelease
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, "", false, err
	}
	if r.TagName == "" {
		return nil, "", false, fmt.Errorf("no releases found for %s", repo)
	}
	return &r, resp.Header.Get("ETag"), false, nil
}

var tagPattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// fetchLatestWeb rebuilds the release from github.com instead of the API:
// /releases/latest redirects to the latest tag, release files sit at fixed
// /releases/download/<tag>/<name> paths, and the release notes are the
// CHANGELOG section CI copies into the Release body.
func fetchLatestWeb(ctx context.Context, repo string) (*ghRelease, error) {
	u, err := requireGitHubURL(fmt.Sprintf("%s/%s/releases/latest", webBase, repo))
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", UserAgent)
	client := *newHTTPClient(30 * time.Second)
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	if resp.StatusCode/100 != 3 {
		return nil, fmt.Errorf("releases/latest: %s", resp.Status)
	}
	loc, err := resp.Location()
	if err != nil {
		return nil, fmt.Errorf("releases/latest: %w", err)
	}
	const marker = "/releases/tag/"
	i := strings.Index(loc.Path, marker)
	if i < 0 {
		return nil, fmt.Errorf("no releases found for %s", repo)
	}
	tag := loc.Path[i+len(marker):]
	if !tagPattern.MatchString(tag) {
		return nil, fmt.Errorf("unexpected release tag %q", tag)
	}
	rel := &ghRelease{
		TagName: tag,
		HTMLURL: fmt.Sprintf("%s/%s/releases/tag/%s", webBase, repo, url.PathEscape(tag)),
	}
	for _, name := range []string{ExpectedAssetName(tag), SumsAssetName} {
		au := fmt.Sprintf("%s/%s/releases/download/%s/%s", webBase, repo, url.PathEscape(tag), url.PathEscape(name))
		ok, err := assetExists(ctx, au)
		if err != nil {
			return nil, err
		}
		if ok {
			rel.Assets = append(rel.Assets, ghAsset{Name: name, BrowserDownloadURL: au})
		}
	}
	rel.Body = changelogNotes(ctx, repo, tag)
	return rel, nil
}

// assetExists reports whether a release file is published. A 404 is "no";
// anything else that is not a success is an error, so a flaky network does
// not turn into "this release has no binary for you".
func assetExists(ctx context.Context, raw string) (bool, error) {
	u, err := requireGitHubURL(raw)
	if err != nil {
		return false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, u.String(), nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("User-Agent", UserAgent)
	client := *newHTTPClient(30 * time.Second)
	client.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("too many redirects")
		}
		if r.URL.Scheme != "https" || !allowHost(r.URL.Hostname()) {
			return fmt.Errorf("release file redirected off GitHub: %s", r.URL.Host)
		}
		return nil
	}
	resp, err := client.Do(req)
	if err != nil {
		return false, err
	}
	resp.Body.Close()
	switch {
	case resp.StatusCode/100 == 2:
		return true, nil
	case resp.StatusCode == http.StatusNotFound:
		return false, nil
	}
	return false, fmt.Errorf("%s: %s", raw, resp.Status)
}

// changelogNotes returns the CHANGELOG section for tag, or "" if it cannot be
// read. Notes are a nicety; their absence never fails a check.
func changelogNotes(ctx context.Context, repo, tag string) string {
	u, err := requireGitHubURL(fmt.Sprintf("%s/%s/%s/docs/CHANGELOG.md", rawBase, repo, url.PathEscape(tag)))
	if err != nil {
		return ""
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return ""
	}
	req.Header.Set("User-Agent", UserAgent)
	resp, err := newHTTPClient(30 * time.Second).Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	return changelogSection(io.LimitReader(resp.Body, 1<<20), NormalizeVersion(tag))
}

// changelogSection extracts the body of "## [version] ..." up to the next
// "## [" heading.
func changelogSection(r io.Reader, version string) string {
	head := "## [" + version + "]"
	var b strings.Builder
	inside := false
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "## [") {
			if inside {
				break
			}
			inside = strings.HasPrefix(line, head)
			continue
		}
		if inside {
			b.WriteString(line)
			b.WriteByte('\n')
		}
	}
	return strings.TrimSpace(b.String())
}
