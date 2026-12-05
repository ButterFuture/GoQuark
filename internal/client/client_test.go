package client

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/ButterFuture/GoQuark/internal/config"
	"github.com/ButterFuture/GoQuark/internal/device"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestAPIIdentityAndQueryOverrides(t *testing.T) {
	cfg := &config.Config{Device: config.Device{
		UCGUID: "persistent-guid", LoginUT: "encrypted-utdid", WSGUID: "encrypted-guid", DeviceName: "Mac mini test",
	}}
	c := New(cfg)
	c.api.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		for k, want := range map[string]string{
			"User-Agent": device.SessionUA, "Accept-Language": "zh-CN,zh;q=0.9,en;q=0.8",
			"Sec-CH-UA-Platform": `"macOS"`, "Sec-CH-UA-Mobile": "?0",
			"Sec-Fetch-Mode": "cors", "Sec-Fetch-Dest": "empty",
			"Origin": PanDomain, "Referer": PanDomain,
		} {
			if got := r.Header.Get(k); got != want {
				t.Errorf("%s=%q, want %q", k, got, want)
			}
		}
		q := r.URL.Query()
		for k, want := range map[string]string{"ut": cfg.Device.LoginUT, "guid": cfg.Device.WSGUID, "ve": device.ClientVersion, "pr": "ucpro", "fr": "pc", "sys": "darwin"} {
			if got := q.Get(k); got != want {
				t.Errorf("%s=%q, want %q", k, got, want)
			}
		}
		if r.URL.Path == "/placeholder" {
			want := ""
			if r.URL.Hostname() == "drive-pc.quark.cn" {
				want = cfg.Device.DeviceName
			}
			if q.Get("mi") != want {
				t.Error("mi placeholder was filled outside the drive request scope")
			}
		} else if q.Has("mi") {
			t.Error("ordinary API request gained an unsolicited nickname")
		}
		wantSite := "same-site"
		if r.URL.Hostname() == "pan.quark.cn" {
			wantSite = "same-origin"
		}
		if got := r.Header.Get("Sec-Fetch-Site"); got != wantSite {
			t.Errorf("fetch site=%s", got)
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"code":0}`))}, nil
	})
	for _, host := range []string{PanDomain, DriveDomain} {
		if _, err := c.DoJSON("GET", host+"/default", nil, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := c.DoJSON("GET", host+"/override?ut=old", url.Values{"ut": {"custom-ut"}, "ve": {"custom-version"}, "guid": {"wrong-guid"}}, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := c.DoJSON("GET", host+"/default", url.Values{"pr": {""}, "fr": {""}, "sys": {""}, "ut": {""}, "ve": {""}}, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := c.DoJSON("GET", host+"/placeholder", url.Values{"mi": {""}}, nil); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAPIKeepsEncryptedUTDIDAndGUIDSeparate(t *testing.T) {
	c := New(&config.Config{Device: config.Device{UCGUID: "local-guid", WSGUID: "encrypted-local-guid", LoginUT: "encrypted-utdid"}})
	c.api.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Query().Get("ut") != "encrypted-utdid" || r.URL.Query().Get("guid") != "encrypted-local-guid" {
			t.Error("API interchanged encrypted UTDID and encrypted GUID")
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"code":0}`))}, nil
	})
	if _, err := c.DoJSON("GET", DriveDomain+"/1/clouddrive/member", nil, nil); err != nil {
		t.Fatal(err)
	}
}

func TestAPIQueryPreservesExplicitValuesAndDoesNotInventSecurityParams(t *testing.T) {
	c := New(&config.Config{Device: config.Device{UCGUID: "local-guid", LoginUT: "official-encrypted-login-id"}})
	c.api.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		q := r.URL.Query()
		for k, want := range map[string]string{"pr": "custom-pr", "fr": "custom-fr", "sys": "custom-sys", "ut": "official-encrypted-login-id"} {
			if q.Get(k) != want {
				t.Errorf("%s was overwritten", k)
			}
		}
		if got := strings.Join(q["filter"], ","); got != "a,b" {
			t.Errorf("multi-value query=%q", got)
		}
		for _, key := range []string{"mi", "guid", "sign", "client_info"} {
			if q.Has(key) {
				t.Errorf("invented %s parameter without an endpoint contract", key)
			}
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"code":0}`))}, nil
	})
	if _, err := c.DoJSON("GET", PanDomain+"/contract?pr=custom-pr", url.Values{"fr": {"custom-fr"}, "sys": {"custom-sys"}, "filter": {"a", "b"}}, nil); err != nil {
		t.Fatal(err)
	}
}

func TestMembershipConcurrency(t *testing.T) {
	for member, limit := range map[string]int{"NORMAL": 4, "VIP": 12, "Z_VIP": 12, "SUPER_VIP": 12, "": 4, "UNKNOWN": 4, "unavailable": 4} {
		t.Run(member, func(t *testing.T) {
			cfg := &config.Config{Session: config.Session{Cookies: map[string]string{"__pus": "test"}}}
			c := New(cfg)
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				if member == "unavailable" {
					http.Error(w, "unavailable", http.StatusServiceUnavailable)
					return
				}
				json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"member_type": member}})
			}))
			defer srv.Close()
			// Keep the real member endpoint path and redirect just its transport.
			c.api.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				u, _ := url.Parse(srv.URL)
				rr := r.Clone(r.Context())
				rr.URL = u
				return http.DefaultTransport.RoundTrip(rr)
			})
			var wg sync.WaitGroup
			for range 4 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					if got := c.DownloadConcurrency(context.Background(), 0); got != limit {
						t.Errorf("got %d want %d", got, limit)
					}
				}()
			}
			wg.Wait()
			if got := c.DownloadConcurrency(context.Background(), 2); got != 2 {
				t.Errorf("explicit lower limit = %d", got)
			}
			if got := c.DownloadConcurrency(context.Background(), 8); got != 8 {
				t.Errorf("explicit value above the tier = %d", got)
			}
			if got := c.DownloadConcurrency(context.Background(), 24); got != config.MaxConcurrency {
				t.Errorf("explicit value above the cap = %d", got)
			}
			if calls.Load() != 1 {
				t.Errorf("member fetched %d times", calls.Load())
			}
		})
	}
	// A configured value applies to any account, without asking for the
	// membership (no cookie here, so a lookup would fall back to 4).
	for _, n := range []int{1, 8, 12} {
		c := New(&config.Config{Concurrency: n})
		if got := c.DownloadConcurrency(context.Background(), 0); got != n {
			t.Errorf("configured %d: got %d", n, got)
		}
	}
}
