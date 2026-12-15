package launcher

import (
	"bytes"
	"debug/macho"
	"embed"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestMain(m *testing.M) {
	LSRegister = "" // keep test bundles out of LaunchServices
	if Supported() {
		if _, err := stub(); err != nil {
			// Built without scripts/build-launcher-stub.sh: build the stub
			// for this run, as that script would.
			b, err := buildStub()
			if err != nil {
				fmt.Fprintln(os.Stderr, "build launcher stub:", err)
				os.Exit(1)
			}
			StubOverride = b
		}
	}
	os.Exit(m.Run())
}

// buildStub builds ./stub for this GOARCH; `go test` puts its own go first
// on PATH.
func buildStub() ([]byte, error) {
	dir, err := os.MkdirTemp("", "goquark-stub-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	out := filepath.Join(dir, stubName)
	cmd := exec.Command("go", "build", "-trimpath", "-ldflags", "-s -w", "-o", out, "./stub")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=darwin", "GOARCH="+runtime.GOARCH)
	if b, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("%v: %s", err, b)
	}
	return os.ReadFile(out)
}

// machoCPU is the Mach-O CPU type of the running architecture.
func machoCPU() macho.Cpu {
	if runtime.GOARCH == "arm64" {
		return macho.CpuArm64
	}
	return macho.CpuAmd64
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
	// The executable must run natively: a Mach-O for this architecture, not
	// a script (which makes macOS ask for Rosetta on Apple Silicon).
	exe := filepath.Join(app, "Contents", "MacOS", "GoQuark")
	if st.Outdated {
		t.Fatal("fresh launcher reported as outdated")
	}
	mf, err := macho.Open(exe)
	if err != nil {
		t.Fatalf("executable is not Mach-O: %v", err)
	}
	if mf.Cpu != machoCPU() {
		t.Fatalf("executable CPU = %v, want %v", mf.Cpu, machoCPU())
	}
	mf.Close()
	if out, err := exec.Command("/usr/bin/codesign", "--verify", "--strict", app).CombinedOutput(); err != nil {
		t.Fatalf("signature does not verify: %v: %s", err, out)
	}

	// Launching it opens the bundle's .command file in Terminal.
	opened := filepath.Join(t.TempDir(), "args")
	fakeOpen := filepath.Join(t.TempDir(), "open")
	os.WriteFile(fakeOpen, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > '"+opened+"'\n"), 0o755)
	run := exec.Command(exe)
	run.Env = append(os.Environ(), "GOQUARK_LAUNCHER_OPEN="+fakeOpen)
	if out, err := run.CombinedOutput(); err != nil {
		t.Fatalf("launch: %v: %s", err, out)
	}
	realApp, _ := filepath.EvalSymlinks(app)
	want := "-a\nTerminal\n" + filepath.Join(realApp, "Contents", "Resources", "goquark-tui.command") + "\n"
	if got, _ := os.ReadFile(opened); string(got) != want {
		t.Fatalf("open got %q, want %q", got, want)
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

// Launchers from older builds — a shell-script executable, or an osacompile
// applet — are reported as outdated and rebuilt by Upgrade; a current one is
// left as it is.
func TestUpgradeLegacyLauncher(t *testing.T) {
	if !Supported() {
		t.Skip("macOS only")
	}
	t.Run("script", func(t *testing.T) {
		testUpgrade(t, map[string]string{
			"Contents/MacOS/GoQuark": "#!/bin/sh\nexec /usr/bin/open -a Terminal x\n",
		})
	})
	t.Run("applet", func(t *testing.T) {
		testUpgrade(t, map[string]string{
			"Contents/MacOS/applet": "\xca\xfe\xba\xbe not really",
		})
	})
}

func testUpgrade(t *testing.T, exe map[string]string) {
	dir := t.TempDir()
	app := filepath.Join(dir, AppName)
	legacy := map[string]string{
		"Contents/Info.plist":                    "<plist><string>" + BundleID + "</string><string>GoQuark</string></plist>",
		"Contents/Resources/goquark-tui.command": "#!/bin/sh\nclear\nexec /usr/local/bin/goquark tui\n",
	}
	for rel, body := range exe {
		legacy[rel] = body
	}
	for rel, body := range legacy {
		p := filepath.Join(app, filepath.FromSlash(rel))
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(body), 0o755)
	}
	if st := Inspect(dir); !st.Ours || !st.Outdated {
		t.Fatalf("legacy status = %+v", st)
	}
	done, err := Upgrade(dir)
	if err != nil || !done {
		t.Fatalf("Upgrade = %v, %v", done, err)
	}
	if st := Inspect(dir); !st.Ours || st.Outdated || st.Target == "" {
		t.Fatalf("after upgrade: %+v", st)
	}
	if !isMachO(filepath.Join(app, "Contents", "MacOS", "GoQuark")) {
		t.Fatal("executable is not Mach-O after upgrade")
	}
	if _, err := os.Stat(filepath.Join(app, "Contents", "MacOS", "applet")); err == nil {
		t.Fatal("old applet left in the bundle")
	}
	if done, err := Upgrade(dir); err != nil || done {
		t.Fatalf("second Upgrade = %v, %v", done, err)
	}
	if done, err := Upgrade(t.TempDir()); err != nil || done {
		t.Fatalf("Upgrade with no launcher = %v, %v", done, err)
	}
}

func TestNoStub(t *testing.T) {
	prevO, prevFS := StubOverride, stubFS
	StubOverride, stubFS = nil, embed.FS{}
	t.Cleanup(func() { StubOverride, stubFS = prevO, prevFS })
	if _, err := stub(); !errors.Is(err, ErrNoStub) {
		t.Fatalf("stub() without one: %v", err)
	}
	if Supported() {
		if _, err := Install(t.TempDir(), "/usr/local/bin/goquark"); !errors.Is(err, ErrNoStub) {
			t.Fatalf("Install without a stub: %v", err)
		}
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
