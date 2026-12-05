package tui

import (
	"time"

	"github.com/ButterFuture/GoQuark/internal/launcher"
	tea "github.com/charmbracelet/bubbletea"
)

// launcherKey adds GoQuark.app from the 信息 page; launcherRemoveKey
// removes it once it is there.
const (
	launcherKey       = "a"
	launcherRemoveKey = "x"
)

// launcherDeclinedHint tells where to add the launcher later.
const launcherDeclinedHint = "以后随时可以在 i 信息页按 " + launcherKey + "，或运行 goquark app install 添加到启动台"

// launcherDir is where the TUI looks for and writes GoQuark.app; a var so
// tests can use a temporary directory.
var launcherDir = launcher.DefaultDir

// launcherAskMsg asks, once, whether to add GoQuark.app.
type launcherAskMsg struct{}

// launcherInstalled reports whether GoQuark.app is in place.
func launcherInstalled() bool {
	return launcher.Supported() && launcher.Installed(launcherDir())
}

// needLauncherAsk: macOS, no launcher yet, and never answered.
func (m model) needLauncherAsk() bool {
	return m.cfg != nil && launcher.Supported() && m.cfg.LauncherPrompt == "" && !launcherInstalled()
}

// launcherAskCmd schedules the question shortly after the file list shows,
// so it does not race the first paint or other startup dialogs.
func (m model) launcherAskCmd() tea.Cmd {
	if !m.needLauncherAsk() {
		return nil
	}
	return tea.Tick(1500*time.Millisecond, func(time.Time) tea.Msg { return launcherAskMsg{} })
}

// handleLauncherAsk shows the question once the browser is idle; while
// another dialog or page is up it tries again a little later.
func (m model) handleLauncherAsk() (tea.Model, tea.Cmd) {
	if !m.needLauncherAsk() {
		return m, nil
	}
	if m.mode != modeBrowse {
		return m, tea.Tick(3*time.Second, func(time.Time) tea.Msg { return launcherAskMsg{} })
	}
	m = m.showConfirm(
		"添加到启动台",
		"要把 GoQuark 加到「应用程序」（启动台）吗？\n\n之后可以从访达、启动台或程序坞直接打开，\n它会在「终端」里运行 GoQuark。",
		"launcher_ask",
	)
	m.btnFocus = 2 // default: not now
	return m, nil
}

// answerLauncherAsk records the answer; yes also adds the launcher.
func (m model) answerLauncherAsk(yes bool) (tea.Model, tea.Cmd) {
	m.mode = modeBrowse
	m.confirmAction = ""
	if !yes {
		m.recordLauncher(launcher.PromptDeclined)
		m.status = launcherDeclinedHint
		return m, nil
	}
	return m.installLauncher()
}

// installLauncher writes GoQuark.app and records the answer.
func (m model) installLauncher() (tea.Model, tea.Cmd) {
	if !launcher.Supported() {
		m.status = "启动台入口只支持 macOS"
		return m, nil
	}
	if launcherInstalled() {
		m.status = "已添加到启动台"
		return m, nil
	}
	back := m.mode
	app, err := launcher.InstallSelf(launcherDir())
	if err != nil {
		return m.showModal("添加到启动台失败", err.Error(), "error", back), nil
	}
	m.recordLauncher(launcher.PromptAdded)
	m.status = "已添加 " + app + "，可从启动台或程序坞打开"
	return m, nil
}

// askRemoveLauncher confirms before removing GoQuark.app; "取消" is the
// default.
func (m model) askRemoveLauncher() (tea.Model, tea.Cmd) {
	if !launcherInstalled() {
		m.status = "启动台入口不存在"
		return m, nil
	}
	m = m.showConfirm(
		"移除启动台入口",
		"要从「应用程序」（启动台）移除 GoQuark 吗？\n\n只删除启动入口，GoQuark 本身和设置都不受影响，\n以后可在信息页按 "+launcherKey+" 重新添加。",
		"launcher_remove",
	)
	m.btnFocus = 2 // default: cancel
	return m, nil
}

// answerRemoveLauncher removes GoQuark.app on yes; either way it returns to
// the 信息 page.
func (m model) answerRemoveLauncher(yes bool) (tea.Model, tea.Cmd) {
	m.mode = modeProfile
	m.confirmAction = ""
	if !yes {
		return m, nil
	}
	app, err := launcher.Remove(launcherDir())
	if err != nil {
		return m.showModal("移除启动台入口失败", err.Error(), "error", modeProfile), nil
	}
	// Removed on purpose: the first-run question must not come back.
	m.recordLauncher(launcher.PromptDeclined)
	m.status = "已移除 " + app + "，以后可按 " + launcherKey + " 重新添加"
	return m, nil
}

func (m model) recordLauncher(answer string) {
	if m.cfg == nil || m.cfg.LauncherPrompt == answer {
		return
	}
	m.cfg.LauncherPrompt = answer
	_ = m.cfg.Save()
}

// launcherInfoLine is the 信息 page's launcher row, empty off macOS.
func launcherInfoLine() string {
	if !launcher.Supported() {
		return ""
	}
	if launcherInstalled() {
		return "启动台:   已添加（按 " + launcherRemoveKey + " 移除）"
	}
	return "启动台:   未添加（按 " + launcherKey + " 添加到「应用程序」/启动台）"
}
