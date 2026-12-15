// Command stub is the executable inside GoQuark.app. It opens the bundle's
// Resources/goquark-tui.command in Terminal and exits; Terminal runs a
// .command file in a new window without asking for permission to be scripted.
//
// goquark embeds this program for its own GOARCH (see ../stubbin) and writes
// it into the bundle it builds. scripts/build-launcher-stub.sh builds it.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

// marker prefixes error output; release checks look for it in goquark to
// confirm a stub was embedded.
const marker = "goquark-launcher-stub/1"

// openEnv overrides /usr/bin/open, for tests that must not open Terminal.
const openEnv = "GOQUARK_LAUNCHER_OPEN"

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, marker+":", err)
		os.Exit(1)
	}
}

func run() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if p, err := filepath.EvalSymlinks(exe); err == nil {
		exe = p
	}
	return exec.Command(openCmd(), "-a", "Terminal", commandFile(exe)).Run()
}

// commandFile is Contents/Resources/goquark-tui.command for the executable
// at Contents/MacOS/<exe>.
func commandFile(exe string) string {
	return filepath.Join(filepath.Dir(filepath.Dir(exe)), "Resources", "goquark-tui.command")
}

func openCmd() string {
	if o := os.Getenv(openEnv); o != "" {
		return o
	}
	return "/usr/bin/open"
}
