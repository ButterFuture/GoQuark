// Package launcher writes the optional macOS GoQuark.app: a small bundle in
// ~/Applications that opens `goquark tui` in Terminal, so the TUI can be
// started from Finder, Launchpad or the Dock. The bundle holds no binary — it
// runs the installed goquark — so updates never have to touch it, and since it
// is written locally rather than downloaded, Gatekeeper has nothing to block.
package launcher

import (
	_ "embed"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/ButterFuture/GoQuark/internal/selfexe"
)

//go:embed goquark.icns
var icon []byte

// BundleID marks bundles this package (or install.sh before it) wrote; any
// other GoQuark.app is left alone.
const BundleID = "io.github.butterfuture.goquark.launcher"

// AppName is the bundle's file name.
const AppName = "GoQuark.app"

// ErrUnsupported is returned off macOS.
var ErrUnsupported = errors.New("the GoQuark.app launcher is for macOS only")

// ErrForeign means a GoQuark.app exists that this package did not write.
var ErrForeign = errors.New("a GoQuark.app that GoQuark did not create is already there; move it away first")

// goos is runtime.GOOS; a var so tests can check the non-macOS refusal.
var goos = runtime.GOOS

// Supported reports whether launchers can be made on this system.
func Supported() bool { return goos == "darwin" }

// DefaultDir is $GOQUARK_APP_DIR, else ~/Applications.
func DefaultDir() string {
	if d := os.Getenv("GOQUARK_APP_DIR"); d != "" {
		return d
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Applications")
}

// Status describes the launcher in a directory.
type Status struct {
	Path    string `json:"path"`
	Exists  bool   `json:"exists"`
	Ours    bool   `json:"ours"`             // written by GoQuark
	Target  string `json:"target,omitempty"` // binary it starts
	Missing bool   `json:"target_missing,omitempty"`
}

// Installed reports whether dir has a GoQuark launcher.
func Installed(dir string) bool {
	st := Inspect(dir)
	return st.Exists && st.Ours
}

// Inspect reports what is at dir/GoQuark.app.
func Inspect(dir string) Status {
	app := filepath.Join(dir, AppName)
	st := Status{Path: app}
	if _, err := os.Stat(app); err != nil {
		return st
	}
	st.Exists = true
	plist, err := os.ReadFile(filepath.Join(app, "Contents", "Info.plist"))
	if err != nil || !strings.Contains(string(plist), BundleID) {
		return st
	}
	st.Ours = true
	cmd, err := os.ReadFile(filepath.Join(app, "Contents", "Resources", "goquark-tui.command"))
	if err == nil {
		st.Target = commandTarget(string(cmd))
		if st.Target != "" {
			if _, err := os.Stat(st.Target); err != nil {
				st.Missing = true
			}
		}
	}
	return st
}

// commandTarget pulls the binary path out of `exec '<bin>' tui`.
func commandTarget(script string) string {
	for _, line := range strings.Split(script, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "exec ") || !strings.HasSuffix(line, " tui") {
			continue
		}
		arg := strings.TrimSuffix(strings.TrimPrefix(line, "exec "), " tui")
		if strings.HasPrefix(arg, "'") && strings.HasSuffix(arg, "'") && len(arg) >= 2 {
			return strings.ReplaceAll(arg[1:len(arg)-1], `'\''`, `'`)
		}
		return arg
	}
	return ""
}

// shellQuote quotes s for /bin/sh.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

const infoPlist = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>CFBundleName</key><string>GoQuark</string>
  <key>CFBundleDisplayName</key><string>GoQuark</string>
  <key>CFBundleIdentifier</key><string>` + BundleID + `</string>
  <key>CFBundleExecutable</key><string>GoQuark</string>
  <key>CFBundleIconFile</key><string>goquark</string>
  <key>CFBundlePackageType</key><string>APPL</string>
  <key>CFBundleVersion</key><string>1</string>
  <key>CFBundleShortVersionString</key><string>1</string>
  <key>LSUIElement</key><true/>
</dict>
</plist>
`

// Terminal opens a .command file in a new window without asking for
// permission to be scripted.
const launchScript = `#!/bin/sh
exec /usr/bin/open -a Terminal "$(dirname "$0")/../Resources/goquark-tui.command"
`

// Install writes dir/GoQuark.app starting bin (an absolute path). An existing
// GoQuark launcher is replaced; a foreign GoQuark.app is refused.
func Install(dir, bin string) (string, error) {
	if !Supported() {
		return "", ErrUnsupported
	}
	if !filepath.IsAbs(bin) {
		return "", fmt.Errorf("launcher target must be an absolute path: %q", bin)
	}
	st := Inspect(dir)
	if st.Exists && !st.Ours {
		return "", fmt.Errorf("%w: %s", ErrForeign, st.Path)
	}
	app := st.Path
	// Build next to the destination, then swap, so a failure never leaves a
	// half-written bundle where the old one was.
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(dir, ".GoQuark.app-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	files := []struct {
		rel  string
		data []byte
		mode os.FileMode
	}{
		{"Contents/Info.plist", []byte(infoPlist), 0o644},
		{"Contents/MacOS/GoQuark", []byte(launchScript), 0o755},
		{"Contents/Resources/goquark-tui.command", []byte("#!/bin/sh\nclear\nexec " + shellQuote(bin) + " tui\n"), 0o755},
		{"Contents/Resources/goquark.icns", icon, 0o644},
	}
	for _, f := range files {
		p := filepath.Join(tmp, filepath.FromSlash(f.rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return "", err
		}
		if err := os.WriteFile(p, f.data, f.mode); err != nil {
			return "", err
		}
		if err := os.Chmod(p, f.mode); err != nil { // umask may have trimmed it
			return "", err
		}
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		return "", err
	}
	if st.Exists {
		if err := os.RemoveAll(app); err != nil {
			return "", err
		}
	}
	if err := os.Rename(tmp, app); err != nil {
		return "", err
	}
	refresh(app, false)
	return app, nil
}

// Answers recorded in config.Config.LauncherPrompt.
const (
	PromptAdded    = "added"
	PromptDeclined = "declined"
)

// InstallSelf installs a launcher in dir for the running goquark, through
// the path that survives updates (selfexe.Stable).
func InstallSelf(dir string) (string, error) {
	if !Supported() {
		return "", ErrUnsupported
	}
	bin, err := selfexe.Stable()
	if err != nil {
		return "", fmt.Errorf("locate goquark: %w", err)
	}
	return Install(dir, bin)
}

// Remove deletes a GoQuark launcher from dir. Nothing there is not an error;
// a foreign GoQuark.app is refused.
func Remove(dir string) (string, error) {
	if !Supported() {
		return "", ErrUnsupported
	}
	st := Inspect(dir)
	if !st.Exists {
		return st.Path, nil
	}
	if !st.Ours {
		return "", fmt.Errorf("%w: %s", ErrForeign, st.Path)
	}
	refresh(st.Path, true)
	return st.Path, os.RemoveAll(st.Path)
}

// LSRegister is LaunchServices' registration tool; tests set it to "" to
// keep their temporary bundles out of the system database.
var LSRegister = "/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister"

// refresh makes Finder and Launchpad notice the bundle: a new mtime drops the
// cached icon, and LaunchServices is told to (un)register it. Best effort.
func refresh(app string, unregister bool) {
	now := time.Now()
	_ = os.Chtimes(app, now, now)
	if LSRegister == "" {
		return
	}
	if _, err := os.Stat(LSRegister); err != nil {
		return
	}
	flag := "-f"
	if unregister {
		flag = "-u"
	}
	_ = exec.Command(LSRegister, flag, app).Run()
}
