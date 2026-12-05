package tui

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ButterFuture/GoQuark/internal/update"
	tea "github.com/charmbracelet/bubbletea"
	xansi "github.com/charmbracelet/x/ansi"
)

func pageModel(p mode) model {
	return model{width: 100, height: 40, ready: true, mode: p, profileText: "昵称: x", loginStatus: "请扫码"}
}

// assertOver checks that a dialog is up and drawn over page p: the screen's
// top line, which a centred dialog never covers, is p's own.
func assertOver(t *testing.T, m model, p mode) {
	t.Helper()
	if m.mode != modeModal {
		t.Fatalf("no dialog up: mode=%v", m.mode)
	}
	if m.modalBack != p {
		t.Fatalf("dialog returns to %v, want %v", m.modalBack, p)
	}
	got := strings.SplitN(xansi.Strip(m.View()), "\n", 2)[0]
	want := strings.SplitN(xansi.Strip(m.viewPage(p)), "\n", 2)[0]
	if strings.TrimSpace(got) != strings.TrimSpace(want) {
		t.Fatalf("dialog drawn over the wrong page: top line %q, want %q", got, want)
	}
}

func pressKey(m model, key tea.KeyMsg) model {
	next, _ := m.Update(key)
	return next.(model)
}

var escKey = tea.KeyMsg{Type: tea.KeyEsc}

// A login failure is shown over the login screen, not the file list.
func TestLoginErrorOverLoginPage(t *testing.T) {
	m := pageModel(modeLogin)
	m = m.showModal("登录失败", "boom", "error", modeLogin)
	assertOver(t, m, modeLogin)
	if m = pressKey(m, escKey); m.mode != modeLogin {
		t.Fatalf("closed to %v", m.mode)
	}
}

// u on the 信息 page: every outcome of the check stays over, and returns to,
// that page.
func TestManualUpdateCheckFromInfoPage(t *testing.T) {
	for name, msg := range map[string]updateCheckMsg{
		"failed":     {manual: true, err: errors.New("offline")},
		"up to date": {manual: true, res: &update.Result{Current: "1.3.0", Latest: "1.3.0"}},
	} {
		t.Run(name, func(t *testing.T) {
			m := step(pageModel(modeProfile), msg)
			assertOver(t, m, modeProfile)
			if m = pressKey(m, escKey); m.mode != modeProfile {
				t.Fatalf("closed to %v", m.mode)
			}
		})
	}

	newer := updateCheckMsg{manual: true, res: &update.Result{Current: "1.2.0", Latest: "1.3.0", UpdateAvailable: true}}

	t.Run("later", func(t *testing.T) {
		m := step(pageModel(modeProfile), newer)
		assertOver(t, m, modeProfile)
		next, _ := m.activateConfirmBtn(2)
		if m = next.(model); m.mode != modeProfile {
			t.Fatalf("later went to %v", m.mode)
		}
	})

	t.Run("cannot apply", func(t *testing.T) {
		m := step(pageModel(modeProfile), newer)
		next, _ := m.activateConfirmBtn(1) // 知道了
		if m = next.(model); m.mode != modeProfile {
			t.Fatalf("知道了 went to %v", m.mode)
		}
	})

	t.Run("apply, then cancel", func(t *testing.T) {
		ok := newer
		ok.res = &update.Result{Current: "1.2.0", Latest: "1.3.0", UpdateAvailable: true, CanApply: true, AssetName: "goquark"}
		m := step(pageModel(modeProfile), ok)
		next, _ := m.activateConfirmBtn(1) // 立即更新
		m = next.(model)
		if m.updateCancel != nil {
			defer m.updateCancel()
		}
		if m.modalKind != "progress" {
			t.Fatalf("no progress dialog: kind=%q", m.modalKind)
		}
		assertOver(t, m, modeProfile)
		m = step(m, updateApplyMsg{err: context.Canceled})
		assertOver(t, m, modeProfile)
		if m = pressKey(m, escKey); m.mode != modeProfile {
			t.Fatalf("closed to %v", m.mode)
		}
	})
}

// A startup check that finds a release waits while another dialog is up,
// instead of replacing it.
func TestAutoUpdatePromptWaitsForOpenDialog(t *testing.T) {
	m := pageModel(modeBrowse)
	m = m.showConfirm("退出登录", "确定？", "logout")
	m = step(m, updateCheckMsg{res: &update.Result{Current: "1.2.0", Latest: "1.3.0", UpdateAvailable: true}})
	if m.confirmAction != "logout" || queueLen(m) != 1 || queuedAction(m, 0) != "update_available" {
		t.Fatalf("open dialog replaced or prompt lost: action=%q queue=%v", m.confirmAction, queueLen(m))
	}
}

// A download error that arrives while the download center is open is shown
// there and returns there.
func TestDownloadErrorStaysInDownloadCenter(t *testing.T) {
	m := step(pageModel(modeDownloads), dlEnqueueMsg{err: errors.New("no url")})
	assertOver(t, m, modeDownloads)
	if m = pressKey(m, escKey); m.mode != modeDownloads {
		t.Fatalf("closed to %v", m.mode)
	}
}

// A dialog opened over another keeps the page beneath both.
func TestDialogOverDialogKeepsPage(t *testing.T) {
	m := pageModel(modeProfile)
	m = m.showConfirm("移除启动台入口", "?", "launcher_remove")
	m = m.showModal("移除启动台入口失败", "denied", "error", m.page())
	assertOver(t, m, modeProfile)
	if m = pressKey(m, escKey); m.mode != modeProfile {
		t.Fatalf("closed to %v", m.mode)
	}
}
