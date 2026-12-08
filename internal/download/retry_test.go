package download

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ButterFuture/GoQuark/internal/client"
)

// shrinkRetryTimings makes the auto-retry loop testable: short backoffs and a
// smaller retry budget.
func shrinkRetryTimings(t *testing.T) {
	t.Helper()
	oldSteps, oldMax := retryBackoffSteps, maxAutoRetries
	retryBackoffSteps = []time.Duration{30 * time.Millisecond, 30 * time.Millisecond, 30 * time.Millisecond}
	maxAutoRetries = 3
	t.Cleanup(func() { retryBackoffSteps, maxAutoRetries = oldSteps, oldMax })
}

// A transient failure (network blip, server hiccup) must not leave the task in
// the error list: the manager retries on its own with backoff and finishes.
func TestAutoRetryTransientFailure(t *testing.T) {
	shrinkRetryTimings(t)
	m := newTestManager(t)
	// Same URL every resolve, so the one-shot failure-retry below run() does
	// not fire (it only retries when the URL actually changed); every further
	// attempt goes through the auto-retry loop.
	m.ResolveURL = func(string) (string, int64, error) {
		return "https://cdn.example/stable", 100, nil
	}
	calls := 0
	m.fetch = func(_ context.Context, _ *client.Client, _ string, _ string, opt Options) error {
		calls++
		if calls <= 2 {
			opt.OnProgress(10, 100, 1<<20)
			return errors.New("read body: connection reset by peer")
		}
		opt.OnProgress(100, 100, 50<<20)
		return nil
	}

	task, err := m.EnqueueEx(EnqueueOpts{Name: "a.bin", Dest: filepath.Join(t.TempDir(), "a.bin"), FID: "x"})
	if err != nil {
		t.Fatal(err)
	}
	waitStatus(t, m, task.ID, "done")
	if st := statusOf(m, task.ID); st != "done" {
		t.Fatalf("status = %q, want done", st)
	}
	if calls != 3 {
		t.Fatalf("fetch calls = %d, want 3 (2 transient failures + 1 success)", calls)
	}
}

// A failure that stays transient through the whole budget must end in error,
// with a bounded number of attempts (1 initial + maxAutoRetries).
func TestAutoRetryExhausted(t *testing.T) {
	shrinkRetryTimings(t)
	m := newTestManager(t)
	m.ResolveURL = func(string) (string, int64, error) {
		return "https://cdn.example/stable", 100, nil
	}
	calls := 0
	m.fetch = func(_ context.Context, _ *client.Client, _ string, _ string, _ Options) error {
		calls++
		return errors.New("dial tcp: i/o timeout")
	}

	task, err := m.EnqueueEx(EnqueueOpts{Name: "a.bin", Dest: filepath.Join(t.TempDir(), "a.bin"), FID: "x"})
	if err != nil {
		t.Fatal(err)
	}
	waitStatus(t, m, task.ID, "error")
	if calls != maxAutoRetries+1 {
		t.Fatalf("fetch calls = %d, want %d", calls, maxAutoRetries+1)
	}
	snap := taskSnap(t, m, task.ID)
	if !strings.Contains(snap.Error, "自动重试") {
		t.Errorf("error = %q, want it to mention 自动重试", snap.Error)
	}
}

// Permanent failures (disk full, auth dead, file gone) must not be retried:
// one attempt, then error — the user has to act.
func TestAutoRetrySkipsPermanent(t *testing.T) {
	shrinkRetryTimings(t)
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"enospc", fmt.Errorf("write %w", syscall.ENOSPC)},
		{"auth", &client.AuthError{Code: "31001", Message: "请重新登录"}},
		{"notfound", errors.New("part 0-9 status 404 Not Found")},
		{"diskfull-str", errors.New("no space left on device")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newTestManager(t)
			m.ResolveURL = func(string) (string, int64, error) {
				return "https://cdn.example/stable", 100, nil
			}
			calls := 0
			m.fetch = func(_ context.Context, _ *client.Client, _ string, _ string, _ Options) error {
				calls++
				return tc.err
			}
			task, err := m.EnqueueEx(EnqueueOpts{Name: "a.bin", Dest: filepath.Join(t.TempDir(), "a.bin"), FID: "x"})
			if err != nil {
				t.Fatal(err)
			}
			waitStatus(t, m, task.ID, "error")
			if calls != 1 {
				t.Fatalf("fetch calls = %d, want 1 (permanent failure must not retry)", calls)
			}
		})
	}
}

// Pausing a task while it waits out the retry backoff must settle it as
// paused, keeping partial progress (pause-race guard included).
func TestAutoRetryPausesDuringBackoff(t *testing.T) {
	oldSteps, oldMax := retryBackoffSteps, maxAutoRetries
	retryBackoffSteps = []time.Duration{2 * time.Second, 2 * time.Second, 2 * time.Second}
	maxAutoRetries = 3
	t.Cleanup(func() { retryBackoffSteps, maxAutoRetries = oldSteps, oldMax })

	m := newTestManager(t)
	m.ResolveURL = func(string) (string, int64, error) {
		return "https://cdn.example/stable", 100, nil
	}
	m.fetch = func(_ context.Context, _ *client.Client, _ string, _ string, opt Options) error {
		opt.OnProgress(10, 100, 1<<20)
		return errors.New("read body: connection reset by peer")
	}

	task, err := m.EnqueueEx(EnqueueOpts{Name: "a.bin", Dest: filepath.Join(t.TempDir(), "a.bin"), FID: "x"})
	if err != nil {
		t.Fatal(err)
	}
	// Wait until the task is in the retry backoff, then pause it.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if statusOf(m, task.ID) == "retrying" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if st := statusOf(m, task.ID); st != "retrying" {
		t.Fatalf("status = %q, want retrying before pause", st)
	}
	if !m.PauseID(task.ID) {
		t.Fatal("PauseID refused a retrying task")
	}
	waitStatus(t, m, task.ID, "paused")
	settle(m)
	if done := taskSnap(t, m, task.ID).Done; done != 10 {
		t.Errorf("done = %d, want the 10 bytes downloaded before the failure", done)
	}
}

// retryableErr classification table.
func TestRetryableErrClassification(t *testing.T) {
	cases := []struct {
		err  error
		want bool
	}{
		{nil, false},
		{errors.New("read body: connection reset by peer"), true},
		{errors.New("dial tcp: lookup no such host"), true},
		{errors.New("part 0-9 status 503 Service Unavailable"), true},
		{errors.New("incomplete: 5/100"), true},
		{fmt.Errorf("write %w", syscall.ENOSPC), false},
		{fmt.Errorf("open %w", syscall.EACCES), false},
		{&client.AuthError{Code: "31001"}, false},
		{errors.New("status 404: gone"), false},
		{errors.New("no space left on device"), false},
	}
	for _, c := range cases {
		if got := retryableErr(c.err); got != c.want {
			t.Errorf("retryableErr(%v) = %v, want %v", c.err, got, c.want)
		}
	}
}

// A retrying task holds a live slot and its file: it must count as active
// (idle-exit, --watch, Info.Active), hold its dest against a re-enqueue, and
// be stopped by RemoveID instead of orphaning.
func TestRetryingCountsAsActive(t *testing.T) {
	oldSteps, oldMax := retryBackoffSteps, maxAutoRetries
	retryBackoffSteps = []time.Duration{5 * time.Second, 5 * time.Second, 5 * time.Second}
	maxAutoRetries = 3
	t.Cleanup(func() { retryBackoffSteps, maxAutoRetries = oldSteps, oldMax })

	m := newTestManager(t)
	dest := filepath.Join(t.TempDir(), "a.bin")
	m.ResolveURL = func(string) (string, int64, error) {
		return "https://cdn.example/stable", 100, nil
	}
	calls := 0
	m.fetch = func(_ context.Context, _ *client.Client, _ string, _ string, opt Options) error {
		calls++
		opt.OnProgress(10, 100, 1<<20)
		return errors.New("read body: connection reset by peer")
	}
	task, err := m.EnqueueEx(EnqueueOpts{Name: "a.bin", Dest: dest, FID: "x"})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && statusOf(m, task.ID) != "retrying" {
		time.Sleep(10 * time.Millisecond)
	}
	if st := statusOf(m, task.ID); st != "retrying" {
		t.Fatalf("status = %q, want retrying", st)
	}
	if n := m.ActiveCount(); n != 1 {
		t.Errorf("ActiveCount = %d, want 1 while retrying", n)
	}
	live, _, _ := m.LiveCount()
	if live != 1 {
		t.Errorf("LiveCount live = %d, want 1 while retrying", live)
	}
	// same dest must be refused while the retrying task owns it
	if _, err := m.EnqueueEx(EnqueueOpts{Name: "a.bin", Dest: dest, FID: "y"}); err == nil {
		t.Error("re-enqueue to the same dest was accepted while retrying")
	}
	// removal must cancel the orphan: no further attempts after the backoff
	// would have fired (backoff is 5 s; wait past it).
	m.RemoveID(task.ID)
	at := calls
	time.Sleep(6 * time.Second)
	if calls != at {
		t.Errorf("fetch calls grew %d -> %d after RemoveID: orphan kept retrying", at, calls)
	}
}

func waitStatus(t *testing.T, m *Manager, id, want string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		st := string(statusOf(m, id))
		if st == want || st == "done" || st == "error" || st == "cancelled" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func taskSnap(t *testing.T, m *Manager, id string) Snapshot {
	t.Helper()
	for _, s := range m.List() {
		if s.ID == id {
			return s
		}
	}
	t.Fatalf("task %s not found", id)
	return Snapshot{}
}