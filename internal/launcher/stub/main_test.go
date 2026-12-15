package main

import "testing"

func TestCommandFile(t *testing.T) {
	got := commandFile("/Users/a b/Applications/GoQuark.app/Contents/MacOS/GoQuark")
	if want := "/Users/a b/Applications/GoQuark.app/Contents/Resources/goquark-tui.command"; got != want {
		t.Fatalf("commandFile = %q, want %q", got, want)
	}
}

func TestOpenCmd(t *testing.T) {
	t.Setenv(openEnv, "")
	if got := openCmd(); got != "/usr/bin/open" {
		t.Fatalf("default open = %q", got)
	}
	t.Setenv(openEnv, "/tmp/fake-open")
	if got := openCmd(); got != "/tmp/fake-open" {
		t.Fatalf("override open = %q", got)
	}
}
