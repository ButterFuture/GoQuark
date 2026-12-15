// Package launcher writes the optional macOS GoQuark.app: a small bundle in
// ~/Applications that opens `goquark tui` in Terminal, so the TUI can be
// started from Finder, Launchpad or the Dock. Its executable is a small native
// program embedded in goquark for its own architecture (./stub), so Apple
// Silicon runs it without Rosetta; it opens the bundle's .command file in
// Terminal. The bundle does not hold goquark itself — it runs the installed
// one — so updates never have to touch it, and since it is written locally
// rather than downloaded, Gatekeeper has nothing to block: an ad-hoc
// signature is all it needs.
package launcher

import (
	_ "embed"
	"errors"
	"fmt"
	"io"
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

// ErrNoStub means this goquark was built without the launcher stub.
var ErrNoStub = errors.New("this goquark build has no GoQuark.app launcher; build it with scripts/build.sh")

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
	// Outdated marks a launcher from an older goquark whose executable is
	// not a native program (a shell script, which makes macOS ask for
	// Rosetta on Apple Silicon); it is rebuilt.
	Outdated bool `json:"outdated,omitempty"`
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
	st.Outdated = !isMachO(filepath.Join(app, "Contents", "MacOS", exeName))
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

// isMachO reports whether path starts with a Mach-O (thin or universal) magic.
func isMachO(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var b [4]byte
	if _, err := io.ReadFull(f, b[:]); err != nil {
		return false
	}
	switch string(b[:]) {
	case "\xca\xfe\xba\xbe", "\xcf\xfa\xed\xfe", "\xce\xfa\xed\xfe":
		return true
	}
	return false
}

// shellQuote quotes s for /bin/sh.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// exeName is the bundle's executable, the stub.
const exeName = "GoQuark"

// stubName is the stub's file name inside stubbin/<goos>_<goarch>.
const stubName = "goquark-launcher-stub"

// StubOverride replaces the embedded stub. Tests set it, here and in
// packages that install launchers, when the build embedded none.
var StubOverride []byte

// stub returns the launcher program for this goquark's architecture.
func stub() ([]byte, error) {
	if StubOverride != nil {
		return StubOverride, nil
	}
	if stubDir == "" {
		return nil, ErrNoStub
	}
	b, err := stubFS.ReadFile(stubDir + "/" + stubName)
	if err != nil || len(b) == 0 {
		return nil, ErrNoStub
	}
	return b, nil
}

// codesign signs the bundle; it ships with macOS.
var codesign = "/usr/bin/codesign"

const infoPlist = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>CFBundleName</key><string>GoQuark</string>
  <key>CFBundleDisplayName</key><string>GoQuark</string>
  <key>CFBundleIdentifier</key><string>` + BundleID + `</string>
  <key>CFBundleExecutable</key><string>` + exeName + `</string>
  <key>CFBundleIconFile</key><string>goquark</string>
  <key>CFBundlePackageType</key><string>APPL</string>
  <key>CFBundleInfoDictionaryVersion</key><string>6.0</string>
  <key>CFBundleVersion</key><string>2</string>
  <key>CFBundleShortVersionString</key><string>2</string>
  <key>LSUIElement</key><true/>
</dict>
</plist>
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
	exe, err := stub()
	if err != nil {
		return "", err
	}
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
	stage := filepath.Join(tmp, AppName)
	files := []struct {
		rel  string
		data []byte
		mode os.FileMode
	}{
		{"Contents/Info.plist", []byte(infoPlist), 0o644},
		{"Contents/MacOS/" + exeName, exe, 0o755},
		{"Contents/Resources/goquark-tui.command", []byte("#!/bin/sh\nclear\nexec " + shellQuote(bin) + " tui\n"), 0o755},
		{"Contents/Resources/goquark.icns", icon, 0o644},
	}
	for _, f := range files {
		p := filepath.Join(stage, filepath.FromSlash(f.rel))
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
	// Apple Silicon runs only signed code; an ad-hoc signature over the whole
	// bundle is enough for one written locally.
	if out, err := exec.Command(codesign, "--force", "--sign", "-", stage).CombinedOutput(); err != nil {
		return "", fmt.Errorf("codesign: %v: %s", err, strings.TrimSpace(string(out)))
	}
	if out, err := exec.Command(codesign, "--verify", "--strict", stage).CombinedOutput(); err != nil {
		return "", fmt.Errorf("codesign --verify: %v: %s", err, strings.TrimSpace(string(out)))
	}
	if st.Exists {
		if err := os.RemoveAll(app); err != nil {
			return "", err
		}
	}
	if err := os.Rename(stage, app); err != nil {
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

// Upgrade rebuilds an outdated GoQuark launcher in dir for the running
// goquark; it does nothing when there is none or it is current. It reports
// whether it rebuilt one.
func Upgrade(dir string) (bool, error) {
	if !Supported() {
		return false, nil
	}
	if st := Inspect(dir); !st.Exists || !st.Ours || !st.Outdated {
		return false, nil
	}
	if _, err := InstallSelf(dir); err != nil {
		return false, err
	}
	return true, nil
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
