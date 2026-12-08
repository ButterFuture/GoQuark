package api

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/ButterFuture/GoQuark/internal/client"
	"github.com/ButterFuture/GoQuark/internal/output"
)

// UCProfile exposes account fields from the signed UC endpoint without tickets.
func UCProfile(ctx context.Context, c *client.Client) (map[string]any, error) {
	result, err := c.UCProfile(ctx)
	if err != nil {
		return nil, err
	}
	data, _ := result["data"].(map[string]any)
	return output.PublicUser(data), nil
}

// FileEntry is a simplified drive file row.
type FileEntry struct {
	FID     string `json:"fid"`
	Name    string `json:"file_name"`
	Size    int64  `json:"size"`
	Dir     bool   `json:"dir"`
	Updated int64  `json:"updated_at"`
	Path    string `json:"-"`
	Raw     map[string]any
}

// UserInfo merges pan account + member capacity when available.
func UserInfo(c *client.Client) (map[string]any, error) {
	if DemoMode {
		_ = c
		return demoUserInfo(), nil
	}
	// Prefer official desktop userinfo (used by PC client).
	acc, err := c.DoJSON("GET", client.PanDomain+"/desktop/account/userinfo", nil, nil)
	if err != nil {
		// fallback older path
		acc, err = c.DoJSON("GET", client.PanDomain+"/account/info", url.Values{
			"platform": {"pc"},
		}, nil)
		if err != nil {
			return nil, err
		}
	}
	data, _ := acc["data"].(map[string]any)
	if data == nil {
		// pan userinfo sometimes returns data at top-level fields
		if success, _ := acc["success"].(bool); success {
			data = acc
		} else {
			data = map[string]any{}
		}
	}
	// member
	mem, err := c.DoJSON("GET", client.DriveDomain+"/1/clouddrive/member", url.Values{
		"fetch_subscribe": {"true"},
		"fetch_identity":  {"true"},
		"_ch":             {"home"},
		"mi":              {""},
	}, nil)
	if err == nil {
		if md, ok := mem["data"].(map[string]any); ok {
			for _, k := range []string{"use_capacity", "total_capacity", "member_type", "super_vip_exp_at"} {
				if v, ok := md[k]; ok {
					data[k] = v
				}
			}
		}
	} else if client.IsAuthError(err) {
		return nil, err
	}
	// userinfo also carries the session's credentials; never pass them on.
	return output.PublicUser(data), nil
}

// ListDir lists one page of a directory. pdirFID empty/"0" means root.
func ListDir(c *client.Client, pdirFID string, page, size int) ([]FileEntry, error) {
	entries, _, err := ListDirPage(c, pdirFID, page, size)
	return entries, err
}

// ListDirPage is ListDir that also returns how many entries the directory
// holds in all (0 when the drive does not say).
func ListDirPage(c *client.Client, pdirFID string, page, size int) ([]FileEntry, int, error) {
	if DemoMode {
		// Screenshot / demo build only (-tags demo). No network list.
		_ = c
		_ = size
		if page > 1 {
			return nil, 0, nil
		}
		list := mockListDir(pdirFID)
		return list, len(list), nil
	}
	if pdirFID == "" {
		pdirFID = "0"
	}
	if page <= 0 {
		page = 1
	}
	if size <= 0 {
		size = 50
	}
	q := url.Values{}
	q.Set("mi", "")
	q.Set("pdir_fid", pdirFID)
	q.Set("_page", strconv.Itoa(page))
	q.Set("_size", strconv.Itoa(size))
	q.Set("_fetch_total", "1")
	q.Set("_fetch_sub_dirs", "0")
	q.Set("_sort", "file_type:asc,updated_at:desc")
	resp, err := c.DoJSON("GET", client.DriveDomain+"/1/clouddrive/file/sort", q, nil)
	if err != nil {
		return nil, 0, err
	}
	if ae := authFromBody(resp); ae != nil {
		return nil, 0, ae
	}
	if code, _ := asInt(resp["code"]); code != 0 && code != 200 {
		// non-zero business code without data
		if resp["data"] == nil {
			return nil, 0, fmt.Errorf("list: code=%v message=%v", resp["code"], resp["message"])
		}
	}
	data, _ := resp["data"].(map[string]any)
	if data == nil {
		return nil, 0, fmt.Errorf("list: no data: %v", resp["message"])
	}
	list, _ := data["list"].([]any)
	out := make([]FileEntry, 0, len(list))
	for _, it := range list {
		m, _ := it.(map[string]any)
		if m == nil {
			continue
		}
		out = append(out, entryFromRow(m))
	}
	meta, _ := resp["metadata"].(map[string]any)
	return out, int(i64(meta["_total"])), nil
}

// listPageSize is the page size ListAll and ResolveEntry ask for.
const listPageSize = 200

// maxListPages bounds a walk over one directory: two million entries.
const maxListPages = 10000

// pager returns one page of a directory and the directory's total.
type pager func(page int) ([]FileEntry, int, error)

// eachPage calls visit with every page of a directory until visit returns
// false, the total is reached, or a page brings nothing new. The page length
// is not a stop signal: the drive may hand out fewer entries than asked for.
func eachPage(list pager, visit func([]FileEntry) bool) error {
	seen := map[string]bool{}
	for page := 1; page <= maxListPages; page++ {
		entries, total, err := list(page)
		if err != nil {
			return err
		}
		fresh := 0
		for _, e := range entries {
			if !seen[e.FID] {
				seen[e.FID] = true
				fresh++
			}
		}
		if fresh == 0 {
			return nil
		}
		if !visit(entries) {
			return nil
		}
		if total > 0 && len(seen) >= total {
			return nil
		}
	}
	return nil
}

// ListAll lists a whole directory, page after page.
func ListAll(c *client.Client, pdirFID string) ([]FileEntry, error) {
	return collectAll(func(page int) ([]FileEntry, int, error) {
		return ListDirPage(c, pdirFID, page, listPageSize)
	})
}

func collectAll(list pager) ([]FileEntry, error) {
	var out []FileEntry
	have := map[string]bool{}
	err := eachPage(list, func(entries []FileEntry) bool {
		for _, e := range entries {
			if !have[e.FID] {
				have[e.FID] = true
				out = append(out, e)
			}
		}
		return true
	})
	return out, err
}

// findInDir looks for the entry called name, on whatever page it is.
func findInDir(list pager, name string) (FileEntry, bool, error) {
	var hit FileEntry
	found := false
	err := eachPage(list, func(entries []FileEntry) bool {
		for _, e := range entries {
			if e.Name == name {
				hit, found = e, true
				return false
			}
		}
		return true
	})
	return hit, found, err
}

// entryFromRow turns one row of a listing into a FileEntry. The drive gives
// updated_at in milliseconds; FileEntry carries Unix seconds.
func entryFromRow(m map[string]any) FileEntry {
	return FileEntry{
		FID:     str(m["fid"]),
		Name:    str(m["file_name"]),
		Size:    i64(m["size"]),
		Dir:     i64(m["dir"]) == 1 || i64(m["file_type"]) == 0,
		Updated: i64(m["updated_at"]) / 1000,
		Raw:     m,
	}
}

// ResolvePath walks path components from root and returns fid of final node.
func ResolvePath(c *client.Client, path string) (fid string, isDir bool, err error) {
	e, err := ResolveEntry(c, path)
	if err != nil {
		return "", false, err
	}
	return e.FID, e.Dir, nil
}

// ResolveEntry walks path from the root and returns the entry it names, with
// its size. The root itself is a directory with fid "0". A name is looked for
// on every page of its parent, not only the first.
func ResolveEntry(c *client.Client, path string) (FileEntry, error) {
	path = cleanPath(path)
	last := FileEntry{FID: "0", Dir: true, Path: "/"}
	for _, name := range splitPath(path) {
		parent := last.FID
		e, found, err := findInDir(func(page int) ([]FileEntry, int, error) {
			return ListDirPage(c, parent, page, listPageSize)
		}, name)
		if err != nil {
			return FileEntry{}, err
		}
		if !found {
			return FileEntry{}, fmt.Errorf("path not found: %s (missing %s)", path, name)
		}
		last = e
	}
	last.Path = path
	return last, nil
}

// GetDownloadURL requests CDN url for fid (PC download API).
func GetDownloadURL(c *client.Client, fid string) (downloadURL string, size int64, err error) {
	if DemoMode {
		_ = c
		_ = fid
		return "", 0, fmt.Errorf("demo mode: download is disabled (screenshot build)")
	}
	body := map[string]any{"fids": []string{fid}}
	resp, err := c.DoJSON("POST", client.DriveDomain+"/1/clouddrive/file/download", nil, body)
	if err != nil {
		return "", 0, err
	}
	return downloadAnswer(resp)
}

// downloadAnswer reads a download answer. A refusal (23018 and the like)
// comes with a code and no link and is returned as *CodeError; a link is
// used whatever the code says.
func downloadAnswer(resp map[string]any) (downloadURL string, size int64, err error) {
	downloadURL, size, err = downloadPayload(resp)
	if downloadURL == "" {
		if code := i64(resp["code"]); code != 0 && code != 200 {
			return "", 0, &CodeError{Code: int(code), Message: strings.TrimSpace(str(resp["message"]))}
		}
	}
	return downloadURL, size, err
}

// CodeError is the drive API declining a request: the answer carries a
// non-zero code and no data to use.
type CodeError struct {
	Code    int
	Message string
}

func (e *CodeError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("download refused (code %d)", e.Code)
	}
	return fmt.Sprintf("download refused (code %d): %s", e.Code, e.Message)
}

// downloadPayload reads the link and size out of a download answer.
func downloadPayload(resp map[string]any) (string, int64, error) {
	switch v := resp["data"].(type) {
	case []any:
		if len(v) == 0 {
			return "", 0, fmt.Errorf("empty download data: %v", resp)
		}
		m, _ := v[0].(map[string]any)
		return strings.TrimSpace(str(m["download_url"])), i64(m["size"]), nil
	case map[string]any:
		// sometimes map
		if list, ok := v["list"].([]any); ok && len(list) > 0 {
			m, _ := list[0].(map[string]any)
			return strings.TrimSpace(str(m["download_url"])), i64(m["size"]), nil
		}
		return strings.TrimSpace(str(v["download_url"])), i64(v["size"]), nil
	default:
		return "", 0, fmt.Errorf("unexpected download payload: %v", resp)
	}
}

func cleanPath(p string) string {
	if p == "" {
		return "/"
	}
	if p[0] != '/' {
		p = "/" + p
	}
	return p
}

func splitPath(p string) []string {
	p = cleanPath(p)
	var out []string
	cur := ""
	for _, r := range p {
		if r == '/' {
			if cur != "" {
				out = append(out, cur)
				cur = ""
			}
			continue
		}
		cur += string(r)
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}

func str(v any) string {
	if v == nil {
		return ""
	}
	switch t := v.(type) {
	case string:
		return t
	default:
		return fmt.Sprint(t)
	}
}

func i64(v any) int64 {
	switch t := v.(type) {
	case float64:
		return int64(t)
	case int64:
		return t
	case int:
		return int64(t)
	case string:
		n, _ := strconv.ParseInt(t, 10, 64)
		return n
	default:
		return 0
	}
}

func asInt(v any) (int, bool) {
	switch t := v.(type) {
	case float64:
		return int(t), true
	case int:
		return t, true
	case int64:
		return int(t), true
	case string:
		n, err := strconv.Atoi(t)
		return n, err == nil
	default:
		return 0, false
	}
}

func authFromBody(resp map[string]any) error {
	if resp == nil {
		return nil
	}
	if code, ok := asInt(resp["code"]); ok && (code == 31001 || code == 31004) {
		msg, _ := resp["message"].(string)
		if msg == "" {
			msg = "请重新登录"
		}
		return &client.AuthError{Code: fmt.Sprintf("%d", code), Message: msg}
	}
	if sc, ok := resp["code"].(string); ok {
		switch sc {
		case "NO_AUTH", "AUTH_ERROR", "AUTH_ERROR:50051", "AUTH_ERROR:50052", "31001", "31004":
			msg, _ := resp["message"].(string)
			return &client.AuthError{Code: sc, Message: msg}
		}
		if strings.HasPrefix(sc, "AUTH_ERROR") {
			msg, _ := resp["message"].(string)
			return &client.AuthError{Code: sc, Message: msg}
		}
	}
	return nil
}
