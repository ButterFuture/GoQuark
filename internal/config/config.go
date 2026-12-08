package config

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ButterFuture/GoQuark/internal/demobuild"
)

// Device holds persistent device profile. Generated once, never regenerated.
type Device struct {
	MachineID  string `json:"machine_id"`         // local 24-char id, not an official UTDID
	UCGUID     string `json:"uc_guid,omitempty"`  // local UUID v4 for new identities; legacy values kept
	WSGUID     string `json:"wsguid,omitempty"`   // optional encrypted local GUID (QUARK_WSGUID), sent as guid
	LoginUT    string `json:"login_ut,omitempty"` // optional encrypted UTDID, used by business and UOP requests
	DeviceName string `json:"device_name"`        // e.g. MacBook Air chen
	Model      string `json:"model"`              // e.g. MacBookAir10,1
	OSVersion  string `json:"os_version"`         // e.g. 14.5
	Arch       string `json:"arch"`               // arm64 / x86_64
	Platform   string `json:"platform"`           // always darwin for Mac client sim
	CreatedAt  string `json:"created_at"`
}

// Session holds login state after QR scan.
type Session struct {
	Cookies       map[string]string `json:"cookies,omitempty"`
	ServiceTicket string            `json:"service_ticket,omitempty"`
	UserInfo      json.RawMessage   `json:"user_info,omitempty"`
	LoginWay      string            `json:"login_way,omitempty"`
	LoggedInAt    string            `json:"logged_in_at,omitempty"`
}

// Config is the on-disk config file.
type Config struct {
	Device  Device  `json:"device"`
	Session Session `json:"session"`
	// Download defaults.
	PartSize int `json:"part_size"` // bytes, default 4MiB
	// Concurrency is how many parts of one file download at once, 1-12, for
	// any account. 0 (or absent) follows the membership: 4 for an ordinary
	// account, 12 for a member.
	Concurrency int `json:"concurrency,omitempty"`
	// MaxDownloads is how many files download at once; the rest queue.
	// 0 → 3, at most 10.
	MaxDownloads int `json:"max_downloads,omitempty"`
	// DownloadRetries is how many times a failed download is tried again by
	// itself. 0 (or absent) → 3, negative → never, at most 10.
	DownloadRetries int `json:"download_retries,omitempty"`
	// DownloadDir is where files are saved. Empty → system Downloads/GoQuark.
	// Example: "/home/chen/Downloads/GoQuark"
	DownloadDir string `json:"download_dir,omitempty"`

	// Update: TUI startup auto-check. When true, skip automatic prompt
	// (manual check via key U / CLI / MCP still works).
	DisableUpdateAutoCheck bool `json:"disable_update_auto_check,omitempty"`

	// TUIQuitDownloads is what quitting the TUI does to running downloads:
	// "pause", or "background" to let the download service finish them.
	// Empty → ask on quit.
	TUIQuitDownloads string `json:"tui_quit_downloads,omitempty"`

	// LauncherPrompt records the answer to "add GoQuark.app?" (macOS), so
	// neither install.sh nor the TUI asks again: "added" or "declined".
	// Empty → not asked yet.
	LauncherPrompt string `json:"launcher_prompt,omitempty"`

	// ConfigVersion marks migrations already applied to this file.
	ConfigVersion int `json:"config_version,omitempty"`

	mu   sync.Mutex `json:"-"`
	path string     `json:"-"`
}

// CurrentConfigVersion: 2 = concurrency 0 means "by membership".
const CurrentConfigVersion = 2

// MaxConcurrency is the most parts of one file downloaded at once.
const MaxConcurrency = 12

// ClampConcurrency keeps a configured value within 0 (by membership) and
// MaxConcurrency.
func ClampConcurrency(n int) int {
	return max(0, min(n, MaxConcurrency))
}

func DefaultPath() string {
	if p := os.Getenv("GOQUARK_CONFIG"); p != "" {
		return p
	}
	home, _ := os.UserHomeDir()
	// Demo builds use a separate config dir so product sessions/devices never mix.
	if demobuild.Enabled {
		return filepath.Join(home, ".config", "goquark-demo", "config.json")
	}
	return filepath.Join(home, ".config", "goquark", "config.json")
}

// DefaultDownloadDir returns ~/Downloads/GoQuark (or XDG / Windows equivalents).
func DefaultDownloadDir() string {
	if p := os.Getenv("GOQUARK_DOWNLOAD_DIR"); p != "" {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		if demobuild.Enabled {
			return filepath.Join(".", "GoQuark-Demo")
		}
		return filepath.Join(".", "GoQuark")
	}
	// Linux XDG user-dirs may override Downloads
	if xdg := os.Getenv("XDG_DOWNLOAD_DIR"); xdg != "" {
		if demobuild.Enabled {
			return filepath.Join(xdg, "GoQuark-Demo")
		}
		return filepath.Join(xdg, "GoQuark")
	}
	// Common layouts
	for _, name := range []string{"Downloads", "downloads", "Download"} {
		p := filepath.Join(home, name)
		if st, err := os.Stat(p); err == nil && st.IsDir() {
			if demobuild.Enabled {
				return filepath.Join(p, "GoQuark-Demo")
			}
			return filepath.Join(p, "GoQuark")
		}
	}
	// Fallback even if Downloads doesn't exist yet
	if demobuild.Enabled {
		return filepath.Join(home, "Downloads", "GoQuark-Demo")
	}
	return filepath.Join(home, "Downloads", "GoQuark")
}

// EffectiveDownloadDir returns configured dir or the system default.
func (c *Config) EffectiveDownloadDir() string {
	if c != nil {
		if d := strings.TrimSpace(c.DownloadDir); d != "" {
			// expand ~
			if strings.HasPrefix(d, "~/") {
				if home, err := os.UserHomeDir(); err == nil {
					return filepath.Join(home, d[2:])
				}
			}
			return d
		}
	}
	return DefaultDownloadDir()
}

func Load(path string) (*Config, error) {
	if path == "" {
		path = DefaultPath()
	}
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			c := &Config{
				PartSize:      4 << 20,
				ConfigVersion: CurrentConfigVersion,
				path:          path,
			}
			return c, nil
		}
		return nil, err
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, err
	}
	c.path = path
	if c.PartSize <= 0 {
		c.PartSize = 4 << 20
	}
	if c.ConfigVersion < 2 {
		// Up to 1.2.0 every saved config carried the old default, 12, which
		// was then a cap rather than a choice. Read it as "by membership".
		if c.Concurrency == 12 {
			c.Concurrency = 0
		}
		c.ConfigVersion = CurrentConfigVersion
	}
	c.Concurrency = ClampConcurrency(c.Concurrency)
	if c.Session.Cookies == nil {
		c.Session.Cookies = map[string]string{}
	}
	return &c, nil
}

func (c *Config) Path() string { return c.path }

func (c *Config) Save() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.saveLocked()
}

// UpdateDevice persists one complete profile or restores it on failure. Device
// identity and cookie rotation use the same lock and config file.
func (c *Config) UpdateDevice(update func(*Device) error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	before := c.Device
	if err := update(&c.Device); err != nil {
		c.Device = before
		return err
	}
	if c.Device == before {
		return nil
	}
	if err := c.saveLocked(); err != nil {
		c.Device = before
		return err
	}
	return nil
}

func (c *Config) DeviceSnapshot() Device {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Device
}

func (c *Config) saveLocked() error {
	if c.path == "" {
		c.path = DefaultPath()
	}
	if err := os.MkdirAll(filepath.Dir(c.path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp := c.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, c.path)
}

func (c *Config) HasDevice() bool {
	return c.Device.MachineID != "" && c.Device.DeviceName != "" && c.Device.Model != ""
}

func (c *Config) CookieHeader() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.Session.Cookies) == 0 {
		return ""
	}
	parts := make([]string, 0, len(c.Session.Cookies))
	for k, v := range c.Session.Cookies {
		if k == "" || v == "" {
			continue
		}
		parts = append(parts, k+"="+v)
	}
	// stable-ish order not required for Cookie header
	out := ""
	for i, p := range parts {
		if i > 0 {
			out += "; "
		}
		out += p
	}
	return out
}

func (c *Config) SetSession(cookies map[string]string, st string, user json.RawMessage, way string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if cookies == nil {
		cookies = map[string]string{}
	}
	c.Session = Session{
		Cookies:       maps.Clone(cookies),
		ServiceTicket: st,
		UserInfo:      append(json.RawMessage(nil), user...),
		LoginWay:      way,
		LoggedInAt:    time.Now().Format(time.RFC3339),
	}
}

// ClearSession removes login cookies / tickets but keeps device binding.
func (c *Config) ClearSession() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.Session = Session{Cookies: map[string]string{}}
}

// UpsertCookie updates a single cookie value in the session map.
func (c *Config) UpsertCookie(name, value string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.Session.Cookies == nil {
		c.Session.Cookies = map[string]string{}
	}
	if name == "" {
		return
	}
	c.Session.Cookies[name] = value
}

// MergeCookies applies one response's cookie rotation and saves the result
// under the same lock. Parallel API calls and CDN cookie reads share this lock.
// An empty response value deletes the cookie, matching the previous behavior.
func (c *Config) MergeCookies(cookies map[string]string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	changed := false
	for name, value := range cookies {
		if name == "" {
			continue
		}
		old, exists := c.Session.Cookies[name]
		if value == "" {
			if exists {
				delete(c.Session.Cookies, name)
				changed = true
			}
		} else if !exists || old != value {
			if c.Session.Cookies == nil {
				c.Session.Cookies = make(map[string]string)
			}
			c.Session.Cookies[name] = value
			changed = true
		}
	}
	if changed {
		return c.saveLocked()
	}
	return nil
}

// HasSessionCookie reports whether a known auth cookie is present.
func (c *Config) HasSessionCookie() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	ck := c.Session.Cookies
	if len(ck) == 0 {
		return false
	}
	// Official PC session typically has __pus and/or __uid / __kps.
	for _, k := range []string{"__pus", "__puus", "__uid", "__kps", "__kp"} {
		if v := ck[k]; v != "" {
			return true
		}
	}
	// fallback: any cookie
	for _, v := range ck {
		if v != "" {
			return true
		}
	}
	return false
}

func (c *Config) RequireLogin() error {
	if !c.HasSessionCookie() {
		return errors.New("not logged in; run: goquark login")
	}
	return nil
}
