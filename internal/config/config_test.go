package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestSetSessionOwnsItsData(t *testing.T) {
	cfg, err := Load(filepath.Join(t.TempDir(), "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	cookies := map[string]string{"__pus": "original"}
	info := json.RawMessage(`{"nickname":"test"}`)
	cfg.SetSession(cookies, "ticket", info, "scan")
	cookies["__pus"] = "changed"
	info[0] = '!'
	if cfg.CookieHeader() != "__pus=original" || !json.Valid(cfg.Session.UserInfo) {
		t.Fatal("the caller can mutate the stored session without its lock")
	}
}

func TestConcurrentCookieRotationAndPersistence(t *testing.T) {
	cfg, err := Load(filepath.Join(t.TempDir(), "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.SetSession(map[string]string{"__pus": "test-auth", "obsolete": "old"}, "test-ticket", nil, "scan")
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Go(func() {
			for j := range 10 {
				if err := cfg.MergeCookies(map[string]string{fmt.Sprintf("cookie%d", i): fmt.Sprint(j), "obsolete": ""}); err != nil {
					t.Error(err)
				}
				_ = cfg.CookieHeader()
				if !cfg.HasSessionCookie() {
					t.Error("lost session during cookie rotation")
				}
			}
		})
	}
	wg.Wait()
	fresh, err := Load(cfg.Path())
	if err != nil {
		t.Fatal(err)
	}
	for i := range 12 {
		if fresh.Session.Cookies[fmt.Sprintf("cookie%d", i)] != "9" {
			t.Fatal("concurrent rotation lost a cookie update")
		}
	}
	if _, exists := fresh.Session.Cookies["obsolete"]; exists {
		t.Fatal("empty cookie was not deleted")
	}
	if fresh.Session.ServiceTicket != "test-ticket" || fresh.Session.Cookies["__pus"] != "test-auth" {
		t.Fatal("cookie rotation replaced the login session")
	}
	st, err := os.Stat(cfg.Path())
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatal("session config must remain owner-only")
	}
}

func TestConcurrencyMigrationAndClamp(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		name, body string
		want       int
	}{
		{"legacy default 12 means by membership", `{"concurrency": 12}`, 0},
		{"legacy lower value is kept", `{"concurrency": 6}`, 6},
		{"absent means by membership", `{}`, 0},
		{"explicit 12 after migration is kept", `{"concurrency": 12, "config_version": 2}`, 12},
		{"too high is capped", `{"concurrency": 40, "config_version": 2}`, MaxConcurrency},
		{"negative means by membership", `{"concurrency": -3, "config_version": 2}`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(dir, strings.ReplaceAll(tc.name, " ", "_")+".json")
			if err := os.WriteFile(p, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			c, err := Load(p)
			if err != nil {
				t.Fatal(err)
			}
			if c.Concurrency != tc.want || c.ConfigVersion != CurrentConfigVersion {
				t.Fatalf("concurrency=%d version=%d, want %d/%d", c.Concurrency, c.ConfigVersion, tc.want, CurrentConfigVersion)
			}
		})
	}
	fresh, err := Load(filepath.Join(dir, "missing.json"))
	if err != nil || fresh.Concurrency != 0 || fresh.ConfigVersion != CurrentConfigVersion {
		t.Fatalf("new config: %+v %v", fresh, err)
	}
}
