package tui

import (
	"os"
	"strings"
	"testing"

	"github.com/ButterFuture/GoQuark/internal/config"
	"github.com/ButterFuture/GoQuark/internal/launcher"
	tea "github.com/charmbracelet/bubbletea"
	xansi "github.com/charmbracelet/x/ansi"
)

func launcherModel(t *testing.T) (model, string) {
	t.Helper()
	if !launcher.Supported() {
		t.Skip("macOS only")
	}
	dir := t.TempDir()
	prevDir, prevReg := launcherDir, launcher.LSRegister
	launcherDir = func() string { return dir }
	launcher.LSRegister = ""
	t.Cleanup(func() { launcherDir, launcher.LSRegister = prevDir, prevReg })
	// A plain `go test` has no launcher stub embedded; any signed Mach-O
	// stands in, and this test binary is one.
	prevStub := launcher.StubOverride
	t.Cleanup(func() { launcher.StubOverride = prevStub })
	if exe, err := os.Executable(); err != nil {
		t.Fatal(err)
	} else if b, err := os.ReadFile(exe); err != nil {
		t.Fatal(err)
	} else {
		launcher.StubOverride = b
	}
	cfg, err := config.Load(t.TempDir() + "/config.json")
	if err != nil {
		t.Fatal(err)
	}
	return model{width: 100, height: 30, ready: true, mode: modeBrowse, cfg: cfg}, dir
}

func step(m model, msg tea.Msg) model {
	next, _ := m.Update(msg)
	return next.(model)
}

// The first-run question defaults to "not now"; Esc declines, records it,
// tells where to add it later, and is never asked again.
func TestLauncherAskDeclined(t *testing.T) {
	m, dir := launcherModel(t)
	if m.launcherAskCmd() == nil {
		t.Fatal("no question on a fresh macOS config")
	}
	m = step(m, launcherAskMsg{})
	if m.confirmAction != "launcher_ask" || m.confirmHighlight() != 2 {
		t.Fatalf("action %q highlight %d", m.confirmAction, m.confirmHighlight())
	}
	if ok, no := m.confirmLabels(); ok != "添加" || no != "暂不添加" {
		t.Errorf("buttons %q / %q", ok, no)
	}
	m = step(m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.mode != modeBrowse || m.cfg.LauncherPrompt != launcher.PromptDeclined {
		t.Fatalf("mode %v prompt %q", m.mode, m.cfg.LauncherPrompt)
	}
	if !strings.Contains(m.status, "i 信息页按 "+launcherKey) || !strings.Contains(m.status, "goquark app install") {
		t.Errorf("status %q", m.status)
	}
	if launcher.Installed(dir) {
		t.Fatal("declining added the launcher")
	}
	saved, _ := config.Load(m.cfg.Path())
	if saved.LauncherPrompt != launcher.PromptDeclined {
		t.Fatal("answer not saved")
	}
	if m.launcherAskCmd() != nil {
		t.Fatal("asked again after an answer")
	}
}

func TestLauncherAskAccepted(t *testing.T) {
	m, dir := launcherModel(t)
	m = step(m, launcherAskMsg{})
	m = step(m, tea.KeyMsg{Type: tea.KeyTab}) // to 添加
	m = step(m, tea.KeyMsg{Type: tea.KeyEnter})
	if !launcher.Installed(dir) || m.cfg.LauncherPrompt != launcher.PromptAdded {
		t.Fatalf("installed=%v prompt=%q status=%q", launcher.Installed(dir), m.cfg.LauncherPrompt, m.status)
	}
	if m.launcherAskCmd() != nil {
		t.Fatal("asked although the launcher exists")
	}
}

// While another dialog is up the question waits instead of replacing it.
func TestLauncherAskWaitsForOtherDialogs(t *testing.T) {
	m, _ := launcherModel(t)
	m = m.showModal("x", "y", "info", modeBrowse)
	next, cmd := m.Update(launcherAskMsg{})
	if next.(model).confirmAction == "launcher_ask" || cmd == nil {
		t.Fatal("question shown over another dialog, or not retried")
	}
}

// The 信息 page names the key, adds the launcher with it, then says 已添加.
func TestInfoPageLauncherKey(t *testing.T) {
	m, dir := launcherModel(t)
	m.mode = modeProfile
	m.profileText = "昵称: x"
	if v := m.View(); !strings.Contains(v, "按 "+launcherKey+" 添加") || !strings.HasPrefix(strings.TrimSpace(xansi.Strip(v)), "信息") {
		t.Fatalf("info page:\n%s", v)
	}
	m = step(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(launcherKey)})
	if !launcher.Installed(dir) || m.cfg.LauncherPrompt != launcher.PromptAdded {
		t.Fatalf("key did not add the launcher: %q", m.status)
	}
	if v := m.View(); !strings.Contains(v, "已添加") || strings.Contains(v, launcherKey+" 添加到启动台 ·") {
		t.Fatalf("after adding:\n%s", v)
	}
}

func TestShortcutsListLauncherKey(t *testing.T) {
	m, _ := launcherModel(t)
	m = m.showShortcuts()
	if !strings.Contains(m.modalBody, "添加/移除启动台") {
		t.Fatalf("? panel misses the launcher key:\n%s", m.modalBody)
	}
}

// x on the 信息 page asks first (cancel is the default), then removes the
// launcher, records the choice so the first-run question stays away, and
// offers a back to add it again.
func TestInfoPageRemoveLauncher(t *testing.T) {
	m, dir := launcherModel(t)
	m.mode = modeProfile
	m.profileText = "昵称: x"
	m = step(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(launcherKey)})
	if !launcher.Installed(dir) {
		t.Fatal("setup: launcher not added")
	}
	if v := m.View(); !strings.Contains(v, "按 "+launcherRemoveKey+" 移除") {
		t.Fatalf("info page does not offer removal:\n%s", v)
	}

	// Esc cancels.
	m = step(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(launcherRemoveKey)})
	if m.confirmAction != "launcher_remove" || m.btnFocus != 2 {
		t.Fatalf("no confirmation with cancel focused: action=%q focus=%d", m.confirmAction, m.btnFocus)
	}
	// The dialog sits over the 信息 page, not the file list.
	if v := xansi.Strip(m.View()); !strings.HasPrefix(strings.TrimSpace(v), "信息") || !strings.Contains(v, "移除启动台入口") {
		t.Fatalf("confirmation not drawn over the info page:\n%s", v)
	}
	m = step(m, tea.KeyMsg{Type: tea.KeyEsc})
	if !launcher.Installed(dir) || m.mode != modeProfile {
		t.Fatalf("Esc removed the launcher or left the page: mode=%v", m.mode)
	}

	// Confirming removes it.
	m = step(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(launcherRemoveKey)})
	next, _ := m.activateConfirmBtn(1)
	m = next.(model)
	if launcher.Installed(dir) || m.mode != modeProfile {
		t.Fatalf("not removed: status=%q mode=%v", m.status, m.mode)
	}
	if m.cfg.LauncherPrompt != launcher.PromptDeclined || m.needLauncherAsk() {
		t.Fatalf("removal not recorded: %q", m.cfg.LauncherPrompt)
	}
	if !strings.Contains(m.status, "按 "+launcherKey+" 重新添加") {
		t.Fatalf("status = %q", m.status)
	}
	if v := m.View(); !strings.Contains(v, "按 "+launcherKey+" 添加") {
		t.Fatalf("info page after removal:\n%s", v)
	}
}
