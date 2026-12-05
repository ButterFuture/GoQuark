// Package selfexe locates the running goquark binary and tells how it was
// installed, for the updater and the macOS launcher.
package selfexe

import (
	"os"
	"path/filepath"
	"strings"
)

// executable is os.Executable; a var so tests can pretend to run from
// elsewhere.
var executable = os.Executable

// Resolved is the running binary's absolute path with symlinks resolved.
func Resolved() (string, error) {
	exe, err := executable()
	if err != nil {
		return "", err
	}
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		exe = r
	}
	return filepath.Abs(exe)
}

// HomebrewPrefix reports whether path (already resolved) sits in a Homebrew
// Cellar, e.g. /opt/homebrew/Cellar/goquark/1.3.0/bin/goquark, and returns
// the prefix before /Cellar/ (/opt/homebrew).
func HomebrewPrefix(path string) (string, bool) {
	path = filepath.ToSlash(path)
	i := strings.Index(path, "/Cellar/")
	if i <= 0 {
		return "", false
	}
	return filepath.FromSlash(path[:i]), true
}

// Homebrew reports whether the running binary was installed by Homebrew.
func Homebrew() bool {
	exe, err := Resolved()
	if err != nil {
		return false
	}
	_, ok := HomebrewPrefix(exe)
	return ok
}

// Stable is the path to launch goquark by that survives updates. For a
// Homebrew install that is <prefix>/bin/goquark — the Cellar path carries the
// version and disappears with the next `brew upgrade`. Otherwise it is the
// resolved binary itself, which the self-updater replaces in place.
func Stable() (string, error) {
	exe, err := Resolved()
	if err != nil {
		return "", err
	}
	if prefix, ok := HomebrewPrefix(exe); ok {
		link := filepath.Join(prefix, "bin", filepath.Base(exe))
		if _, err := os.Stat(link); err == nil {
			return link, nil
		}
	}
	return exe, nil
}
