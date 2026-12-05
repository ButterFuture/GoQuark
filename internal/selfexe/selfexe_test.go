package selfexe

import (
	"os"
	"path/filepath"
	"testing"
)

func TestHomebrewPrefix(t *testing.T) {
	for path, want := range map[string]string{
		"/opt/homebrew/Cellar/goquark/1.3.0/bin/goquark":              "/opt/homebrew",
		"/usr/local/Cellar/goquark/1.3.0_1/bin/goquark":               "/usr/local",
		"/home/linuxbrew/.linuxbrew/Cellar/goquark/1.3.0/bin/goquark": "/home/linuxbrew/.linuxbrew",
		"/Users/me/.local/bin/goquark":                                "",
		"/Cellar/goquark":                                             "",
		"/Users/me/projects/Cellarium/bin/goquark":                    "",
	} {
		got, ok := HomebrewPrefix(path)
		if ok != (want != "") || got != want {
			t.Errorf("HomebrewPrefix(%q) = %q, %v; want %q", path, got, ok, want)
		}
	}
}

// A Homebrew binary is launched through <prefix>/bin, which brew relinks on
// upgrade; the versioned Cellar path would break after the next upgrade.
func TestStableUsesHomebrewBinLink(t *testing.T) {
	root := t.TempDir()
	cellar := filepath.Join(root, "Cellar", "goquark", "1.3.0", "bin", "goquark")
	link := filepath.Join(root, "bin", "goquark")
	for _, p := range []string{cellar, link} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(cellar, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(cellar, link); err != nil {
		t.Fatal(err)
	}
	prev := executable
	executable = func() (string, error) { return link, nil }
	t.Cleanup(func() { executable = prev })

	if !Homebrew() {
		t.Fatal("binary under Cellar not detected as Homebrew")
	}
	got, err := Stable()
	if err != nil {
		t.Fatal(err)
	}
	wantLink, _ := filepath.EvalSymlinks(filepath.Dir(link))
	if filepath.Dir(got) != filepath.Dir(link) && filepath.Dir(got) != wantLink {
		t.Fatalf("Stable() = %q, want %q", got, link)
	}

	plain := filepath.Join(root, "plain", "goquark")
	os.MkdirAll(filepath.Dir(plain), 0o755)
	os.WriteFile(plain, []byte("x"), 0o755)
	executable = func() (string, error) { return plain, nil }
	if Homebrew() {
		t.Fatal("plain install detected as Homebrew")
	}
	if got, _ := Stable(); filepath.Base(filepath.Dir(got)) != "plain" {
		t.Fatalf("Stable() = %q for a plain install", got)
	}
}
