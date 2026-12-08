package auth

import (
	"github.com/ButterFuture/GoQuark/internal/device"
	"io"
	"net/http"
	"net/http/cookiejar"
	"strings"
	"testing"

	"github.com/ButterFuture/GoQuark/internal/config"
	"github.com/google/uuid"
)

type requestFunc func(*http.Request) (*http.Response, error)

func (f requestFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestUOPParamsAndSessionExchangeHaveSeparateScopes(t *testing.T) {
	cfg := &config.Config{Device: config.Device{
		Platform: "darwin", DeviceName: "Mac mini test", UCGUID: "local-guid",
		LoginUT: "encrypted-utdid", WSGUID: "encrypted-guid",
	}}
	seenIDs := map[string]bool{}
	jar, _ := cookiejar.New(nil)
	hc := &http.Client{Jar: jar, Transport: requestFunc(func(r *http.Request) (*http.Response, error) {
		q := r.URL.Query()
		for key, want := range map[string]string{"pr": "ucpro", "fr": "pc", "sys": "darwin"} {
			if q.Get(key) != want {
				t.Errorf("%s: %s=%q, want %q", r.URL.Path, key, q.Get(key), want)
			}
		}
		for key, want := range map[string]string{
			"User-Agent": device.SessionUA, "Origin": "https://pan.quark.cn", "Referer": "https://pan.quark.cn",
			"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "cors", "Sec-Fetch-Dest": "empty",
			"Accept-Language": "zh-CN,zh;q=0.9", "Accept-Encoding": "gzip, deflate, br",
			"Sec-CH-UA": `"Not:A-Brand";v="99", "Chromium";v="112"`, "Sec-CH-UA-Mobile": "?0", "Sec-CH-UA-Platform": `"macOS"`,
		} {
			if got := r.Header.Get(key); got != want {
				t.Errorf("%s: %s=%q, want %q", r.URL.Path, key, got, want)
			}
		}
		if q.Has("mi") || q.Has("ve") || q.Has("guid") {
			t.Error("login window request gained business-window parameters")
		}
		body := `{"status":2000000,"data":{"members":{"token":"test-token","service_ticket":"test-ticket"}}}`
		if r.URL.Path == "/desktop/account/login" {
			if len(q) != 4 || q.Get("st") != "test-ticket" {
				t.Error("session exchange must carry only st and base parameters")
			}
			if r.Header.Get("Content-Type") != "" {
				t.Error("session exchange gained the UOP form content type")
			}
			body = `{"success":true,"data":{"nickname":"test"}}`
		} else {
			if q.Get("ut") != cfg.Device.LoginUT || q.Get("uc_param_str") != "utprfr" || q.Get("client_id") != "386" || q.Get("v") != "1.2" {
				t.Error("UOP request lost its identity or instance parameters")
			}
			id, err := uuid.Parse(q.Get("request_id"))
			if err != nil || id.Version() != 4 || seenIDs[id.String()] {
				t.Error("each UOP request needs a fresh UUID v4 request_id")
			}
			seenIDs[id.String()] = true
			if r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
				t.Error("UOP request must use form content type")
			}
			if strings.HasSuffix(r.URL.Path, "/getServiceTicketByQrcodeToken") && q.Get("token") != "test-token" {
				t.Error("poll request lost the QR token")
			}
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	for range 2 {
		if token, err := getToken(hc, cfg); err != nil || token != "test-token" {
			t.Fatalf("getToken failed: %v", err)
		}
	}
	if ticket, _, _, err := pollTicket(hc, cfg, "test-token"); err != nil || ticket != "test-ticket" {
		t.Fatalf("poll failed: %v", err)
	}
	if _, _, err := panLogin(hc, cfg, "test-ticket"); err != nil {
		t.Fatal(err)
	}
	if len(seenIDs) != 3 {
		t.Fatal("missing UOP request coverage")
	}
}
