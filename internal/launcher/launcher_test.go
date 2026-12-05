package launcher

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMain(m *testing.M) {
	LSRegister = "" // keep test bundles out of LaunchServices
	os.Exit(m.Run())
}

func TestInstallInspectRemove(t *testing.T) {
	if !Supported() {
		t.Skip("macOS only")
	}
	dir := t.TempDir()
	bin := "/opt/homebrew/bin/go quark's"

	if Installed(dir) {
		t.Fatal("empty dir reports a launcher")
	}
	app, err := Install(dir, bin)
	if err != nil {
		t.Fatal(err)
	}
	st := Inspect(dir)
	if !st.Exists || !st.Ours || st.Target != bin || !st.Missing {
		t.Fatalf("status = %+v", st)
	}
	plist, _ := os.ReadFile(filepath.Join(app, "Contents", "Info.plist"))
	if !strings.Contains(string(plist), "<key>CFBundleIconFile</key><string>goquark</string>") {
		t.Fatal("Info.plist names no icon")
	}
	got, _ := os.ReadFile(filepath.Join(app, "Contents", "Resources", "goquark.icns"))
	if !bytes.HasPrefix(got, []byte("icns")) || !bytes.Equal(got, icon) {
		t.Fatal("icon missing or not an icns file")
	}
	for _, rel := range []string{"Contents/MacOS/GoQuark", "Contents/Resources/goquark-tui.command"} {
		fi, err := os.Stat(filepath.Join(app, rel))
		if err != nil || fi.Mode().Perm()&0o111 == 0 {
			t.Fatalf("%s not executable: %v", rel, err)
		}
	}

	// Reinstalling replaces our own bundle with the new target.
	if _, err := Install(dir, "/usr/local/bin/goquark"); err != nil {
		t.Fatal(err)
	}
	if st := Inspect(dir); st.Target != "/usr/local/bin/goquark" {
		t.Fatalf("reinstall target = %q", st.Target)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Fatalf("staging left behind: %v", entries)
	}

	if _, err := Remove(dir); err != nil {
		t.Fatal(err)
	}
	if Inspect(dir).Exists {
		t.Fatal("launcher still there after Remove")
	}
	if _, err := Remove(dir); err != nil {
		t.Fatalf("removing nothing: %v", err)
	}
}

func TestForeignAppIsLeftAlone(t *testing.T) {
	if !Supported() {
		t.Skip("macOS only")
	}
	dir := t.TempDir()
	foreign := filepath.Join(dir, AppName, "Contents")
	os.MkdirAll(foreign, 0o755)
	os.WriteFile(filepath.Join(foreign, "Info.plist"), []byte("<plist>com.example.other</plist>"), 0o644)

	if _, err := Install(dir, "/usr/local/bin/goquark"); !errors.Is(err, ErrForeign) {
		t.Fatalf("Install over a foreign app: %v", err)
	}
	if _, err := Remove(dir); !errors.Is(err, ErrForeign) {
		t.Fatalf("Remove of a foreign app: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(foreign, "Info.plist")); !strings.Contains(string(b), "com.example.other") {
		t.Fatal("foreign app modified")
	}
	if Installed(dir) {
		t.Fatal("foreign app counted as ours")
	}
}

func TestRefusesOffMacOS(t *testing.T) {
	prev := goos
	goos = "linux"
	t.Cleanup(func() { goos = prev })
	if _, err := Install(t.TempDir(), "/usr/bin/goquark"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Install on linux: %v", err)
	}
	if _, err := Remove(t.TempDir()); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Remove on linux: %v", err)
	}
}

func TestCommandTarget(t *testing.T) {
	for _, bin := range []string{"/usr/local/bin/goquark", "/Users/a b/it's/goquark"} {
		if got := commandTarget("#!/bin/sh\nclear\nexec " + shellQuote(bin) + " tui\n"); got != bin {
			t.Errorf("round trip %q → %q", bin, got)
		}
	}
	// install.sh wrote printf %q, unquoted for ordinary paths
	if got := commandTarget("#!/bin/sh\nclear\nexec /Users/me/.local/bin/goquark tui\n"); got != "/Users/me/.local/bin/goquark" {
		t.Errorf("legacy script → %q", got)
	}
}
