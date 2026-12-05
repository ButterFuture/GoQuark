package update

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/ButterFuture/GoQuark/internal/selfexe"
)

// InstalledViaHomebrew is Result.InstalledVia for a binary in a Homebrew
// Cellar. Such a binary is never replaced in place — brew owns that file, and
// the next `brew upgrade` would fight over it — so applying an update runs
// `brew upgrade goquark` instead.
const InstalledViaHomebrew = "homebrew"

// BrewFormula is the formula `brew upgrade` is asked for.
const BrewFormula = "goquark"

// Seams for tests: how the install is detected and where brew lives.
var (
	installedVia = func() string {
		if selfexe.Homebrew() {
			return InstalledViaHomebrew
		}
		return ""
	}
	findBrew = defaultFindBrew
)

// defaultFindBrew looks on PATH, then next to the Homebrew prefix the binary
// lives under, then in the standard prefixes — a TUI started from the Dock
// may not have Homebrew on its PATH.
func defaultFindBrew() (string, error) {
	if p, err := exec.LookPath("brew"); err == nil {
		return p, nil
	}
	var candidates []string
	if exe, err := selfexe.Resolved(); err == nil {
		if prefix, ok := selfexe.HomebrewPrefix(exe); ok {
			candidates = append(candidates, filepath.Join(prefix, "bin", "brew"))
		}
	}
	candidates = append(candidates, "/opt/homebrew/bin/brew", "/usr/local/bin/brew", "/home/linuxbrew/.linuxbrew/bin/brew")
	for _, c := range candidates {
		if fi, err := os.Stat(c); err == nil && !fi.IsDir() {
			return c, nil
		}
	}
	return "", errors.New("brew not found")
}

// applyHomebrew runs `brew upgrade goquark`. brew refreshes its index first,
// which can take tens of seconds; callers show that.
func applyHomebrew(ctx context.Context, res *Result) error {
	brew, err := findBrew()
	if err != nil {
		return fmt.Errorf("GoQuark was installed with Homebrew, but brew was not found; update it with: brew upgrade %s", BrewFormula)
	}
	if !applyInFlight.CompareAndSwap(false, true) {
		return fmt.Errorf("%w: this process is already updating", ErrUpdateInProgress)
	}
	defer applyInFlight.Store(false)

	cmd := exec.CommandContext(ctx, brew, "upgrade", BrewFormula)
	cmd.Env = append(os.Environ(), "HOMEBREW_NO_ENV_HINTS=1")
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("brew upgrade %s: %v\n%s", BrewFormula, err, tail(out.String(), 2000))
	}
	// The tap can trail the GitHub release; brew then upgrades nothing and
	// still exits 0.
	if strings.Contains(strings.ToLower(out.String()), "already installed") {
		return fmt.Errorf("Homebrew does not offer %s %s yet; try again later with: brew upgrade %s", BrewFormula, res.Latest, BrewFormula)
	}
	if p, err := selfexe.Stable(); err == nil {
		res.BinaryPath = p
	}
	res.Applied = true
	return nil
}

func tail(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		s = "…" + s[len(s)-n:]
	}
	return s
}
