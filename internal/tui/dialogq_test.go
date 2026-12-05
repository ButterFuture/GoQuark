package tui

import (
	"context"
	"errors"
	"testing"

	"github.com/ButterFuture/GoQuark/internal/config"
	"github.com/ButterFuture/GoQuark/internal/update"
	tea "github.com/charmbracelet/bubbletea"
)

// Two background errors in a row: the second waits for the first, then
// shows; closing the last returns to the page the user was on.
func TestAsyncErrorsQueueInOrder(t *testing.T) {
	m := pageModel(modeProfile)
	m = step(m, dlDoneMsg{err: errors.New("first")})
	m = step(m, dlEnqueueMsg{err: errors.New("second")})
	if m.modalBody != "first" || queueLen(m) != 1 {
		t.Fatalf("first replaced: body=%q queue=%v", m.modalBody, queueLen(m))
	}
	m = pressKey(m, escKey)
	if m.mode != modeModal || m.modalBody != "second" {
		t.Fatalf("second not shown next: mode=%v body=%q", m.mode, m.modalBody)
	}
	assertOver(t, m, modeProfile)
	m = pressKey(m, escKey)
	if m.mode != modeProfile || queueLen(m) != 0 {
		t.Fatalf("after the last: mode=%v queue=%v", m.mode, queueLen(m))
	}
}

// The same message arriving again while it is on screen or waiting is
// shown once.
func TestQueueDropsDuplicates(t *testing.T) {
	m := pageModel(modeBrowse)
	for range 3 {
		m = step(m, dlDoneMsg{err: errors.New("same")})
	}
	if queueLen(m) != 0 {
		t.Fatalf("duplicate of the dialog on screen queued: %v", queueLen(m))
	}
	for range 3 {
		m = step(m, profileMsg{err: errors.New("other")})
	}
	if queueLen(m) != 1 {
		t.Fatalf("duplicates queued: %v", queueLen(m))
	}
}

// The update progress dialog is replaced by its own outcome at once, ahead
// of anything that queued while it ran; the queue follows.
func TestProgressOutcomeSkipsQueue(t *testing.T) {
	m := pageModel(modeProfile)
	m = step(m, updateCheckMsg{manual: true, res: &update.Result{
		Current: "1.2.0", Latest: "1.3.0", UpdateAvailable: true, CanApply: true, AssetName: "goquark"}})
	next, _ := m.activateConfirmBtn(1) // 立即更新: user flow, opens directly
	m = next.(model)
	if m.updateCancel != nil {
		defer m.updateCancel()
	}
	if m.modalKind != "progress" {
		t.Fatalf("no progress dialog: %q", m.modalKind)
	}
	m = step(m, dlDoneMsg{err: errors.New("download failed meanwhile")})
	if m.modalKind != "progress" || queueLen(m) != 1 {
		t.Fatalf("progress replaced by an unrelated error: kind=%q queue=%v", m.modalKind, queueLen(m))
	}
	m = step(m, updateApplyMsg{err: context.Canceled})
	if m.modalTitle != "已取消更新" || queueLen(m) != 1 {
		t.Fatalf("outcome did not replace progress: title=%q queue=%v", m.modalTitle, queueLen(m))
	}
	m = pressKey(m, escKey)
	if m.modalBody != "download failed meanwhile" {
		t.Fatalf("queued error not shown after the outcome: %q", m.modalBody)
	}
	if m = pressKey(m, escKey); m.mode != modeProfile {
		t.Fatalf("closed to %v", m.mode)
	}
}

// Answering a dialog continues the user's flow directly, even with others
// waiting: the follow-up is not put behind them.
func TestUserFlowOpensDirectly(t *testing.T) {
	m := pageModel(modeBrowse)
	cfg, err := config.Load(t.TempDir() + "/config.json")
	if err != nil {
		t.Fatal(err)
	}
	m.cfg = cfg
	m = step(m, updateCheckMsg{res: &update.Result{Current: "1.2.0", Latest: "1.3.0", UpdateAvailable: true, CanApply: true}})
	m = step(m, dlDoneMsg{err: errors.New("queued")})
	// 以后再说 on a startup prompt asks about the startup check next
	next, _ := m.activateConfirmBtn(2)
	m = next.(model)
	if m.confirmAction != "update_disable_auto" || queueLen(m) != 1 {
		t.Fatalf("follow-up question did not open directly: action=%q queue=%v", m.confirmAction, queueLen(m))
	}
}

// The resume question waits behind a dialog instead of being dropped.
func TestResumeQuestionQueues(t *testing.T) {
	m := pageModel(modeBrowse)
	m = m.showConfirm("退出登录", "确定？", "logout")
	m = step(m, resumeAskMsg{n: 2})
	if queueLen(m) != 1 || queuedAction(m, 0) != "resume_downloads" {
		t.Fatalf("resume question lost: %v", queueLen(m))
	}
	next, _ := m.activateConfirmBtn(2) // 取消 logout
	if m = step(next.(model), nil); m.confirmAction != "resume_downloads" {
		t.Fatalf("resume question not shown next: %q", m.confirmAction)
	}
}

// Ctrl+C and quitting drop whatever waits.
func TestQuitDropsQueue(t *testing.T) {
	m := pageModel(modeBrowse)
	m = step(m, dlDoneMsg{err: errors.New("a")})
	m = step(m, profileMsg{err: errors.New("b")})
	if queueLen(m) != 1 {
		t.Fatalf("setup: %v", queueLen(m))
	}
	if c := step(m, tea.KeyMsg{Type: tea.KeyCtrlC}); queueLen(c) != 0 {
		t.Fatalf("Ctrl+C kept the queue: %v", queueLen(c))
	}
	next, _ := m.chooseQuit(quitBackground)
	if q := next.(model); queueLen(q) != 0 {
		t.Fatalf("quit kept the queue: %v", queueLen(q))
	}
	next, _ = m.beginQuit()
	if q := next.(model); queueLen(q) != 0 {
		t.Fatalf("beginQuit kept the queue: %v", queueLen(q))
	}
}
