package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/ButterFuture/GoQuark/internal/config"
	"github.com/ButterFuture/GoQuark/internal/device"
)

const (
	PanDomain   = "https://pan.quark.cn"
	DriveDomain = "https://drive-pc.quark.cn"
)

// Shared across client rebinds too: a rotated cookie or changed config must
// not give still-running downloads and new tasks separate twelve-slot pools.
var downloadSlots = make(chan struct{}, 12)

// AuthError means the session is no longer accepted by the server.
// Official codes: 31001/31004 ("请重新登录"), pan NO_AUTH / AUTH_ERROR*.
// There is NO OAuth-style refresh_token in the PC client — re-scan QR is required.
type AuthError struct {
	Code    string
	Message string
	HTTP    int
	URL     string
}

func (e *AuthError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("auth expired (%s): %s — run goquark login", e.Code, e.Message)
	}
	return fmt.Sprintf("auth expired (http %d): %s — run goquark login", e.HTTP, e.Message)
}

func IsAuthError(err error) bool {
	var ae *AuthError
	return errors.As(err, &ae)
}

// Client is the Quark HTTP API client.
type Client struct {
	cfg         *config.Config
	api         *http.Client
	dl          *http.Client
	memberOnce  sync.Once
	memberLimit int
}

func New(cfg *config.Config) *Client {
	return &Client{
		cfg: cfg,
		api: NewSessionHTTP(60 * time.Second),
		dl: &http.Client{Transport: &limitedTransport{
			base: NewBrowserTransport(), slots: downloadSlots,
		}},
	}
}

func (c *Client) DownloadHTTP() *http.Client { return c.dl }

// RetireDownloadConns moves later CDN requests to new connections; see
// browserTransport.RetireConnections.
func (c *Client) RetireDownloadConns() {
	if r, ok := c.dl.Transport.(interface{ RetireConnections() }); ok {
		r.RetireConnections()
	}
}
func (c *Client) Config() *config.Config { return c.cfg }

func (c *Client) setCommon(req *http.Request) {
	device.SetBrowserHeaders(req)
	req.Header.Set("Accept", "application/json, text/plain, */*")
	if ck := c.cfg.CookieHeader(); ck != "" {
		req.Header.Set("Cookie", ck)
	}
}

// DoJSON performs API request and returns parsed JSON object.
// Side effects:
//   - merges Set-Cookie into config session (official Electron does this automatically)
//   - returns *AuthError on 31001/31004/NO_AUTH/AUTH_ERROR/HTTP 401/403
func (c *Client) DoJSON(method, rawURL string, query url.Values, body any) (map[string]any, error) {
	return c.DoJSONCtx(context.Background(), method, rawURL, query, body)
}

// DoJSONCtx is DoJSON bounded by ctx.
func (c *Client) DoJSONCtx(ctx context.Context, method, rawURL string, query url.Values, body any) (map[string]any, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	q := u.Query()
	for k, vs := range query {
		if len(vs) > 0 {
			q[k] = append([]string(nil), vs...)
		}
	}
	c.withCommonParams(q, u.Hostname())
	u.RawQuery = q.Encode()

	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rdr = strings.NewReader(string(b))
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), rdr)
	if err != nil {
		return nil, err
	}
	c.setCommon(req)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.api.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	// Persist any Set-Cookie (session rotation) — critical for long sessions.
	c.ingestCookies(resp)

	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	// HTTP-level auth failures
	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		return nil, &AuthError{
			HTTP:    resp.StatusCode,
			Message: truncate(string(b), 200),
			URL:     rawURL,
		}
	}

	// HTML body often means WAF / login page
	ct := resp.Header.Get("Content-Type")
	if strings.Contains(strings.ToLower(ct), "text/html") {
		return nil, &AuthError{
			HTTP:    resp.StatusCode,
			Code:    "EXCEPTION_BODY",
			Message: "server returned HTML (session likely invalid)",
			URL:     rawURL,
		}
	}

	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		// non-JSON 403-ish
		if resp.StatusCode >= 400 {
			return nil, &AuthError{HTTP: resp.StatusCode, Message: truncate(string(b), 200), URL: rawURL}
		}
		return nil, fmt.Errorf("json: %w body=%s", err, truncate(string(b), 200))
	}

	if ae := detectAuthPayload(out, resp.StatusCode, rawURL); ae != nil {
		return out, ae
	}
	return out, nil
}

// Base defaults are merged first. The renderer's session identity is merged
// last, so a request cannot accidentally replace ut/ve/guid with another device.
func (c *Client) withCommonParams(q url.Values, host string) {
	d := c.cfg.DeviceSnapshot()
	if q.Get("pr") == "" {
		q.Set("pr", "ucpro")
	}
	if q.Get("fr") == "" {
		q.Set("fr", "pc")
	}
	// Official Mac client also sends sys=darwin on drive/pan params.
	if q.Get("sys") == "" {
		sys := d.Platform
		if sys == "" {
			sys = "darwin"
		}
		q.Set("sys", sys)
	}
	if host == "drive-pc.quark.cn" && q.Has("mi") && q.Get("mi") == "" && d.DeviceName != "" {
		q.Set("mi", d.DeviceName)
	}
	q.Set("ve", device.ClientVersion)
	if ut := device.APIUT(d); ut != "" {
		q.Set("ut", ut)
	}
	if guid := device.APIGUID(d); guid != "" {
		q.Set("guid", guid)
	}
}

func (c *Client) ingestCookies(resp *http.Response) {
	if resp == nil {
		return
	}
	cookies := make(map[string]string)
	for _, ck := range resp.Cookies() {
		cookies[ck.Name] = ck.Value
	}
	_ = c.cfg.MergeCookies(cookies)
}

func detectAuthPayload(out map[string]any, httpStatus int, rawURL string) *AuthError {
	if out == nil {
		return nil
	}
	// Drive API: code is number; 31001/31004 = re-login
	if code, ok := asInt(out["code"]); ok {
		if code == 31001 || code == 31004 {
			msg, _ := out["message"].(string)
			if msg == "" {
				msg = "请重新登录"
			}
			return &AuthError{Code: fmt.Sprintf("%d", code), Message: msg, HTTP: httpStatus, URL: rawURL}
		}
		// some paths use status field
	}
	// string code
	if sc, ok := out["code"].(string); ok {
		if isAuthCode(sc) {
			msg, _ := out["message"].(string)
			if msg == "" {
				msg = sc
			}
			return &AuthError{Code: sc, Message: msg, HTTP: httpStatus, URL: rawURL}
		}
	}
	// pan API: success=false + code NO_AUTH / AUTH_ERROR*
	if success, ok := out["success"].(bool); ok && !success {
		if sc, ok := out["code"].(string); ok && isAuthCode(sc) {
			msg, _ := out["message"].(string)
			return &AuthError{Code: sc, Message: msg, HTTP: httpStatus, URL: rawURL}
		}
	}
	// message hints
	if msg, ok := out["message"].(string); ok {
		if strings.Contains(msg, "重新登录") || strings.Contains(strings.ToLower(msg), "not login") {
			code := fmt.Sprintf("%v", out["code"])
			return &AuthError{Code: code, Message: msg, HTTP: httpStatus, URL: rawURL}
		}
	}
	return nil
}

func isAuthCode(sc string) bool {
	switch sc {
	case "NO_AUTH", "AUTH_ERROR", "AUTH_ERROR:50051", "AUTH_ERROR:50052", "31001", "31004":
		return true
	default:
		return strings.HasPrefix(sc, "AUTH_ERROR")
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
	case json.Number:
		n, err := t.Int64()
		return int(n), err == nil
	case string:
		var n int
		_, err := fmt.Sscanf(t, "%d", &n)
		return n, err == nil
	default:
		return 0, false
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
