package update

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeBrew installs a brew stand-in that logs its arguments and prints out.
func fakeBrew(t *testing.T, out string, exit int) (logPath string) {
	t.Helper()
	dir := t.TempDir()
	logPath = filepath.Join(dir, "brew.log")
	script := filepath.Join(dir, "brew")
	body := "#!/bin/sh\necho \"$@\" >> '" + logPath + "'\nprintf '%s\\n' '" + out + "'\nexit " + string(rune('0'+exit)) + "\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	prevVia, prevFind := installedVia, findBrew
	installedVia = func() string { return InstalledViaHomebrew }
	findBrew = func() (string, error) { return script, nil }
	t.Cleanup(func() { installedVia, findBrew = prevVia, prevFind })
	return logPath
}

func TestHomebrewCheckMarksInstallAndCanApply(t *testing.T) {
	fakeBrew(t, "", 0)
	// A release without SHA256SUMS still applies through brew.
	f := &fakeGitHub{tag: "v9.9.9", apiStatus: 403, missingSums: true}
	f.setup(t)
	res, err := Check(context.Background(), "1.2.0", testRepo)
	if err != nil {
		t.Fatal(err)
	}
	if res.InstalledVia != InstalledViaHomebrew || !res.UpdateAvailable || !res.CanApply {
		t.Fatalf("res = %+v", res)
	}
	up, err := Check(context.Background(), "9.9.9", testRepo)
	if err != nil || up.InstalledVia != InstalledViaHomebrew || up.UpdateAvailable {
		t.Fatalf("up-to-date res = %+v, %v", up, err)
	}
}

func TestHomebrewApplyRunsBrewUpgrade(t *testing.T) {
	log := fakeBrew(t, "==> Upgrading goquark", 0)
	res := &Result{UpdateAvailable: true, CanApply: true, Latest: "9.9.9", InstalledVia: InstalledViaHomebrew}
	if err := Apply(context.Background(), res); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(log)
	if strings.TrimSpace(string(b)) != "upgrade goquark" || !res.Applied {
		t.Fatalf("brew called with %q, applied=%v", b, res.Applied)
	}
}

func TestHomebrewApplyReportsFailures(t *testing.T) {
	res := &Result{UpdateAvailable: true, CanApply: true, Latest: "9.9.9", InstalledVia: InstalledViaHomebrew}

	fakeBrew(t, "Error: no network", 1)
	if err := Apply(context.Background(), res); err == nil || !strings.Contains(err.Error(), "no network") {
		t.Fatalf("failing brew: %v", err)
	}

	fakeBrew(t, "Warning: goquark 1.2.0 already installed", 0)
	if err := Apply(context.Background(), res); err == nil || !strings.Contains(err.Error(), "does not offer") {
		t.Fatalf("tap behind the release: %v", err)
	}

	prev := findBrew
	findBrew = func() (string, error) { return "", os.ErrNotExist }
	defer func() { findBrew = prev }()
	if err := Apply(context.Background(), res); err == nil || !strings.Contains(err.Error(), "brew upgrade goquark") {
		t.Fatalf("no brew: %v", err)
	}
	if res.Applied {
		t.Fatal("failed brew runs marked applied")
	}
}
