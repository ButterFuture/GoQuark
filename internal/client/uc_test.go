package client

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/ButterFuture/GoQuark/internal/config"
	"github.com/ButterFuture/GoQuark/internal/uc"
)

func TestUCUsesPCSession(t *testing.T) {
	cfg, _ := config.Load(t.TempDir() + "/config.json")
	cfg.SetSession(map[string]string{"__pus": "synthetic-cookie"}, "qr-ticket-not-sToken", nil, "app")
	c := New(cfg)
	seen := 0
	c.api.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		seen++
		if r.Header.Get("User-Agent") == "" || !strings.Contains(r.Header.Get("Cookie"), "__pus=synthetic-cookie") {
			t.Error("UC lost the PC session")
		}
		body := `{"status":200,"data":{"sToken":"synthetic-sToken"}}`
		if r.URL.Host == "access-open.quark.cn" {
			if r.Header.Get("Content-Type") != "text/plain" {
				t.Error("content type overwritten")
			}
			body, _ = uc.Encrypt(`{"status":20000,"data":{"nickname":"test"}}`)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Set-Cookie": {"rotated=test; Path=/"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	if _, err := c.UCProfile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if seen != 2 || !strings.Contains(cfg.CookieHeader(), "rotated=test") {
		t.Fatal("UC did not reuse cookie rotation")
	}
	if userSToken(map[string]any{"service_ticket": "qr"}, 0) != "" {
		t.Fatal("QR ticket used as sToken")
	}
}
