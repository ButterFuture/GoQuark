package download

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/ButterFuture/GoQuark/internal/api"
	"github.com/ButterFuture/GoQuark/internal/client"
)

// errBlip is a connection that broke mid-transfer, the way the transport
// reports it.
var errBlip = fmt.Errorf("read body: %w", &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET})

const stableLink = "https://cdn.example/stable"

// newRetryManager is a test manager with the default three retries and the
// given wait between them. A wait of a minute means "the test acts while the
// task waits"; whatever is still waiting when the test ends is cancelled.
func newRetryManager(t *testing.T, wait time.Duration) *Manager {
	t.Helper()
	old := retryBackoff
	retryBackoff = []time.Duration{wait}
	// Registered first, so it runs last: after the tasks that read it are gone.
	t.Cleanup(func() { retryBackoff = old })
	m := newTestManager(t)
	t.Cleanup(func() { m.CancelAll() })
	m.SetAutoRetries(0)
	// One link for every resolve: the fresh-link second fetch of the first
	// attempt only runs when the link changed, so each attempt is one fetch.
	m.ResolveURL = func(string) (string, int64, error) { return stableLink, 100, nil }
	return m
}

func addTask(t *testing.T, m *Manager, name string) *Task {
	t.Helper()
	task, err := m.EnqueueEx(EnqueueOpts{Name: name, FID: "fid-" + name, Dest: filepath.Join(t.TempDir(), name)})
	if err != nil {
		t.Fatalf("入队 %s：%v", name, err)
	}
	return task
}

func snapByID(t *testing.T, m *Manager, id string) Snapshot {
	t.Helper()
	for _, s := range m.List() {
		if s.ID == id {
			return s
		}
	}
	t.Fatalf("找不到任务 %s", id)
	return Snapshot{}
}

func waitStatus(t *testing.T, m *Manager, id string, want Status) Snapshot {
	t.Helper()
	waitFor(t, fmt.Sprintf("任务 %s 变成 %s", id, want), func() bool {
		for _, s := range m.List() {
			if s.ID == id {
				return s.Status == want
			}
		}
		return false
	})
	return snapByID(t, m, id)
}

// waitBackoff waits until the task sits in the queue between two attempts.
func waitBackoff(t *testing.T, m *Manager, id string) Snapshot {
	t.Helper()
	waitFor(t, "任务 "+id+" 等待重试", func() bool {
		for _, s := range m.List() {
			if s.ID == id {
				return s.Status == StatusQueued && !s.RetryAt.IsZero()
			}
		}
		return false
	})
	return snapByID(t, m, id)
}

// A network blip must not leave the task in the failed list: it is tried
// again and finishes. The second failure comes after the last byte, when the
// task shows as finalizing; that is retried too.
func TestAutoRetryTransientThenDone(t *testing.T) {
	m := newRetryManager(t, 5*time.Millisecond)
	var calls atomic.Int64
	var resumed atomic.Bool
	m.fetch = func(_ context.Context, _ *client.Client, _, _ string, opt Options) error {
		switch calls.Add(1) {
		case 1:
			opt.OnProgress(10, 100, 1<<20)
			return errBlip
		case 2:
			resumed.Store(opt.Resume)
			opt.OnProgress(100, 100, 0)
			return fmt.Errorf("part 0-99 read: %w", io.ErrUnexpectedEOF)
		}
		opt.OnProgress(100, 100, 0)
		return nil
	}
	task := addTask(t, m, "a.bin")
	s := waitStatus(t, m, task.ID, StatusDone)
	if got := calls.Load(); got != 3 {
		t.Errorf("fetch 调用 %d 次，想要 3 次（两次失败加一次成功）", got)
	}
	if !resumed.Load() {
		t.Error("重试没有带 Resume，已下的分片会被重下")
	}
	if s.Note != "" || !s.RetryAt.IsZero() || s.Error != "" {
		t.Errorf("完成后还留着 note=%q retry_at=%v error=%q", s.Note, s.RetryAt, s.Error)
	}
}

// A failure that outlasts the retries ends as failed, after a bounded number
// of attempts, and says how often it was retried.
func TestAutoRetryExhausted(t *testing.T) {
	m := newRetryManager(t, 5*time.Millisecond)
	var calls atomic.Int64
	m.fetch = func(context.Context, *client.Client, string, string, Options) error {
		calls.Add(1)
		return errBlip
	}
	task := addTask(t, m, "a.bin")
	s := waitStatus(t, m, task.ID, StatusError)
	if got := calls.Load(); got != defaultAutoRetries+1 {
		t.Errorf("fetch 调用 %d 次，想要 %d 次", got, defaultAutoRetries+1)
	}
	if want := "已自动重试 3 次: "; !strings.HasPrefix(s.Error, want) {
		t.Errorf("错误文字 %q，想要以 %q 开头", s.Error, want)
	}
	if !strings.Contains(s.Error, "connection reset") {
		t.Errorf("错误文字 %q 丢了原来的错误", s.Error)
	}
	if s.Note != "" || !s.RetryAt.IsZero() {
		t.Errorf("失败后还留着 note=%q retry_at=%v", s.Note, s.RetryAt)
	}
}

// Errors another attempt cannot cure end the task after one attempt.
func TestAutoRetrySkipsPermanent(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"登录失效", &client.AuthError{Code: "31001", Message: "请重新登录"}},
		{"CDN 404", &statusError{404, "part 0-9 status 404 Not Found"}},
		{"远端文件变了", fmt.Errorf("%w: ETag differs", errRemoteChanged)},
		{"磁盘满", &fs.PathError{Op: "write", Path: "a.bin", Err: syscall.ENOSPC}},
		{"改名失败", &os.LinkError{Op: "rename", Old: "a.part", New: "a.bin", Err: syscall.EACCES}},
		{"范围不符", kinded(errMismatch, "part 0-9: unexpected Content-Range %q", "bytes 5-9/10")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newRetryManager(t, 5*time.Millisecond)
			var calls atomic.Int64
			m.fetch = func(context.Context, *client.Client, string, string, Options) error {
				calls.Add(1)
				return tc.err
			}
			task := addTask(t, m, "a.bin")
			s := waitStatus(t, m, task.ID, StatusError)
			if got := calls.Load(); got != 1 {
				t.Errorf("fetch 调用 %d 次，想要 1 次", got)
			}
			if strings.Contains(s.Error, "自动重试") {
				t.Errorf("没有重试过，错误文字却是 %q", s.Error)
			}
		})
	}
}

// The drive refusing to hand out a link (23018 and the like) is permanent
// too, and it fails before anything is fetched.
func TestAutoRetrySkipsAPIRefusal(t *testing.T) {
	m := newRetryManager(t, 5*time.Millisecond)
	var resolves, calls atomic.Int64
	m.ResolveURL = func(string) (string, int64, error) {
		resolves.Add(1)
		return "", 0, &api.CodeError{Code: 23018, Message: "download file size limit"}
	}
	m.fetch = func(context.Context, *client.Client, string, string, Options) error {
		calls.Add(1)
		return nil
	}
	task := addTask(t, m, "a.bin")
	s := waitStatus(t, m, task.ID, StatusError)
	if resolves.Load() != 1 || calls.Load() != 0 {
		t.Errorf("取链接 %d 次、fetch %d 次，想要 1 次和 0 次", resolves.Load(), calls.Load())
	}
	if !strings.Contains(s.Error, "23018") {
		t.Errorf("错误文字 %q 没带接口的 code", s.Error)
	}
}

// A link that cannot be resolved when the task starts is retried like a
// failed transfer, not ended on the spot.
func TestAutoRetryResolveFailureAtStart(t *testing.T) {
	m := newRetryManager(t, 5*time.Millisecond)
	var resolves, calls atomic.Int64
	m.ResolveURL = func(string) (string, int64, error) {
		if resolves.Add(1) <= 2 {
			return "", 0, &net.DNSError{Err: "no such host", Name: "drive.example", IsNotFound: true}
		}
		return stableLink, 100, nil
	}
	m.fetch = func(_ context.Context, _ *client.Client, link, _ string, opt Options) error {
		calls.Add(1)
		if link != stableLink {
			return fmt.Errorf("fetch 拿到的链接是 %q", link)
		}
		opt.OnProgress(100, 100, 0)
		return nil
	}
	task := addTask(t, m, "a.bin")
	waitStatus(t, m, task.ID, StatusDone)
	if resolves.Load() != 3 || calls.Load() != 1 {
		t.Errorf("取链接 %d 次、fetch %d 次，想要 3 次和 1 次", resolves.Load(), calls.Load())
	}
}

// A task waiting for its next attempt holds no file slot: with one slot, the
// next file downloads meanwhile. The waiting task still counts as active and
// still owns its destination.
func TestAutoRetryFreesSlotWhileWaiting(t *testing.T) {
	m := newRetryManager(t, time.Minute)
	m.SetMaxLive(1)
	gate := make(chan struct{})
	var bRunning atomic.Bool
	m.fetch = func(_ context.Context, _ *client.Client, _, dest string, opt Options) error {
		if filepath.Base(dest) == "a.bin" {
			return errBlip
		}
		bRunning.Store(true)
		<-gate
		opt.OnProgress(100, 100, 0)
		return nil
	}
	a := addTask(t, m, "a.bin")
	sa := waitBackoff(t, m, a.ID)
	if !strings.HasPrefix(sa.Note, "第 1/3 次重试：") || !strings.Contains(sa.Note, "connection reset") {
		t.Errorf("等待重试时 note = %q", sa.Note)
	}
	if wait := time.Until(sa.RetryAt); wait <= 0 || wait > time.Minute {
		t.Errorf("retry_at 距现在 %s，想要一分钟以内的将来", wait)
	}
	if n := m.ActiveCount(); n != 1 {
		t.Errorf("等待重试时 ActiveCount = %d，想要 1", n)
	}
	if live, queued, _ := m.LiveCount(); live != 0 || queued != 1 {
		t.Errorf("等待重试时 LiveCount = %d 在下、%d 排队，想要 0 和 1", live, queued)
	}
	if _, err := m.EnqueueEx(EnqueueOpts{Name: "又一个", FID: "other", Dest: a.Dest}); err == nil {
		t.Error("等待重试的任务还占着目标路径，第二个任务应当被拒绝")
	}

	b := addTask(t, m, "b.bin")
	waitFor(t, "b 在 a 等待时开始下载", bRunning.Load)
	if st := snapByID(t, m, a.ID).Status; st != StatusQueued {
		t.Errorf("b 下载时 a 的状态是 %s，想要 queued", st)
	}
	close(gate)
	waitStatus(t, m, b.ID, StatusDone)
}

// A pause that lands while the task waits for its next attempt ends as
// paused, never as cancelled, and keeps the bytes already on disk.
func TestPauseWhileWaitingToRetry(t *testing.T) {
	m := newRetryManager(t, time.Minute)
	var calls atomic.Int64
	m.fetch = func(_ context.Context, _ *client.Client, _, _ string, opt Options) error {
		calls.Add(1)
		opt.OnProgress(10, 100, 1<<20)
		return errBlip
	}
	task := addTask(t, m, "a.bin")
	waitBackoff(t, m, task.ID)
	if !m.PauseID(task.ID) {
		t.Fatal("PauseID 没接受等待重试的任务")
	}
	s := waitStatus(t, m, task.ID, StatusPaused)
	settle(m)
	if s = snapByID(t, m, task.ID); s.Status != StatusPaused {
		t.Fatalf("收尾后状态是 %s，想要 paused", s.Status)
	}
	if s.Note != "" || !s.RetryAt.IsZero() {
		t.Errorf("暂停后还留着 note=%q retry_at=%v", s.Note, s.RetryAt)
	}
	if s.Done != 10 {
		t.Errorf("done = %d，想要失败前下好的 10 字节", s.Done)
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("暂停后 fetch 共调用 %d 次，想要 1 次", got)
	}
}

// The same while the retry is resolving its fresh link.
func TestPauseWhileRetryResolves(t *testing.T) {
	m := newRetryManager(t, 5*time.Millisecond)
	var resolves, calls atomic.Int64
	entered, gate := make(chan struct{}), make(chan struct{})
	m.ResolveURL = func(string) (string, int64, error) {
		// 1: the first attempt; 2: its look for a fresh link after the
		// failure; 3: the retry.
		if resolves.Add(1) == 3 {
			close(entered)
			<-gate
		}
		return stableLink, 100, nil
	}
	m.fetch = func(_ context.Context, _ *client.Client, _, _ string, opt Options) error {
		calls.Add(1)
		opt.OnProgress(10, 100, 1<<20)
		return errBlip
	}
	task := addTask(t, m, "a.bin")
	<-entered
	if !m.PauseID(task.ID) {
		t.Fatal("PauseID 没接受正在取链接的任务")
	}
	close(gate)
	waitStatus(t, m, task.ID, StatusPaused)
	settle(m)
	s := snapByID(t, m, task.ID)
	if s.Status != StatusPaused || s.Note != "" || s.Done != 10 {
		t.Errorf("状态 %s、note %q、done %d，想要 paused、空、10", s.Status, s.Note, s.Done)
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("fetch 共调用 %d 次，想要 1 次：暂停后不该再下载", got)
	}
}

// And while the retry is downloading.
func TestPauseWhileRetryFetches(t *testing.T) {
	m := newRetryManager(t, 5*time.Millisecond)
	var calls atomic.Int64
	entered := make(chan struct{})
	m.fetch = func(ctx context.Context, _ *client.Client, _, _ string, opt Options) error {
		if calls.Add(1) == 1 {
			opt.OnProgress(10, 100, 1<<20)
			return errBlip
		}
		opt.OnProgress(20, 100, 1<<20)
		close(entered)
		<-ctx.Done()
		return ctx.Err()
	}
	task := addTask(t, m, "a.bin")
	<-entered
	if s := snapByID(t, m, task.ID); s.Status != StatusRunning || s.Note != "第 1/3 次重试" {
		t.Errorf("重试下载中状态 %s、note %q，想要 running 和「第 1/3 次重试」", s.Status, s.Note)
	}
	if !m.PauseID(task.ID) {
		t.Fatal("PauseID 没接受重试下载中的任务")
	}
	waitStatus(t, m, task.ID, StatusPaused)
	settle(m)
	s := snapByID(t, m, task.ID)
	if s.Status != StatusPaused || s.Note != "" || s.Done != 20 {
		t.Errorf("状态 %s、note %q、done %d，想要 paused、空、20", s.Status, s.Note, s.Done)
	}
}

// waitGone fails the test unless the task's goroutine has returned.
func waitGone(t *testing.T, task *Task) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		task.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("任务的协程没有结束")
	}
}

// A task cancelled or removed while it waits ends its goroutine and never
// fetches again.
func TestCancelAndRemoveWhileWaitingToRetry(t *testing.T) {
	for _, tc := range []struct {
		name string
		stop func(m *Manager, id string) bool
		gone bool
	}{
		{"取消", (*Manager).CancelID, false},
		{"移除", (*Manager).RemoveID, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newRetryManager(t, 30*time.Millisecond)
			var calls atomic.Int64
			m.fetch = func(context.Context, *client.Client, string, string, Options) error {
				calls.Add(1)
				return errBlip
			}
			// The first wait is long enough to act in; a goroutine that
			// survived would fetch again 30 ms later.
			retryBackoff = []time.Duration{time.Minute, 30 * time.Millisecond}
			task := addTask(t, m, "a.bin")
			waitBackoff(t, m, task.ID)
			if !tc.stop(m, task.ID) {
				t.Fatalf("%s没有接受等待重试的任务", tc.name)
			}
			waitGone(t, task)
			if got := calls.Load(); got != 1 {
				t.Errorf("fetch 共调用 %d 次，想要 1 次", got)
			}
			if tc.gone {
				for _, s := range m.List() {
					if s.ID == task.ID {
						t.Error("移除后任务还在列表里")
					}
				}
				return
			}
			if s := snapByID(t, m, task.ID); s.Status != StatusCancel || s.Note != "" || !s.RetryAt.IsZero() {
				t.Errorf("状态 %s、note %q、retry_at %v，想要 cancelled、空、零值", s.Status, s.Note, s.RetryAt)
			}
		})
	}
}

// A manual resume of a task that ran out of retries starts a fresh count.
func TestResumeAfterRetriesStartsOver(t *testing.T) {
	m := newRetryManager(t, 5*time.Millisecond)
	var calls atomic.Int64
	var heal atomic.Bool
	m.fetch = func(_ context.Context, _ *client.Client, _, _ string, opt Options) error {
		calls.Add(1)
		if !heal.Load() {
			return errBlip
		}
		opt.OnProgress(100, 100, 0)
		return nil
	}
	task := addTask(t, m, "a.bin")
	waitStatus(t, m, task.ID, StatusError)
	settle(m)
	heal.Store(true)
	if !m.ResumeID(task.ID) {
		t.Fatal("ResumeID 没接受失败的任务")
	}
	s := waitStatus(t, m, task.ID, StatusDone)
	if s.Error != "" || s.Note != "" {
		t.Errorf("恢复并完成后 error=%q note=%q", s.Error, s.Note)
	}
	if got := calls.Load(); got != defaultAutoRetries+2 {
		t.Errorf("fetch 共调用 %d 次，想要 %d 次", got, defaultAutoRetries+2)
	}
}

// With retries off a failed task ends at once, as it did before there were any.
func TestAutoRetryOff(t *testing.T) {
	m := newRetryManager(t, 5*time.Millisecond)
	if got := m.SetAutoRetries(-1); got != 0 {
		t.Fatalf("SetAutoRetries(-1) = %d，想要 0", got)
	}
	var calls atomic.Int64
	m.fetch = func(context.Context, *client.Client, string, string, Options) error {
		calls.Add(1)
		return errBlip
	}
	task := addTask(t, m, "a.bin")
	s := waitStatus(t, m, task.ID, StatusError)
	if got := calls.Load(); got != 1 {
		t.Errorf("fetch 调用 %d 次，想要 1 次", got)
	}
	if strings.Contains(s.Error, "自动重试") || !strings.Contains(s.Error, "connection reset") {
		t.Errorf("错误文字 %q，想要原来的错误、不带重试次数", s.Error)
	}
}

func TestEffectiveRetries(t *testing.T) {
	for _, c := range []struct{ in, want int }{{0, 3}, {-1, 0}, {-7, 0}, {1, 1}, {10, 10}, {50, 10}} {
		if got := EffectiveRetries(c.in); got != c.want {
			t.Errorf("EffectiveRetries(%d) = %d，想要 %d", c.in, got, c.want)
		}
	}
	old := retryBackoff
	defer func() { retryBackoff = old }()
	retryBackoff = []time.Duration{10 * time.Second, 30 * time.Second, 90 * time.Second}
	for n, want := range map[int]time.Duration{1: 10 * time.Second, 2: 30 * time.Second, 3: 90 * time.Second, 7: 90 * time.Second} {
		if got := retryWait(n); got != want {
			t.Errorf("retryWait(%d) = %s，想要 %s", n, got, want)
		}
	}
}

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

// The classifier goes by the type of the error, built here the way the
// download code builds it, and never by its text.
func TestClassify(t *testing.T) {
	for _, c := range []struct {
		name string
		err  error
		want errClass
	}{
		{"登录失效", &client.AuthError{Code: "31001"}, errPermanent},
		{"登录失效（包了一层）", fmt.Errorf("resolve: %w", &client.AuthError{HTTP: 401}), errPermanent},
		{"接口拒绝 23018", &api.CodeError{Code: 23018, Message: "download file size limit"}, errPermanent},
		{"CDN 403", &statusError{403, "part 0-9 status 403"}, errPermanent},
		{"CDN 404", &statusError{404, "status 404: gone"}, errPermanent},
		{"探测 410", &statusError{410, "probe: status 410"}, errPermanent},
		{"远端文件变了", fmt.Errorf("%w: size 5, was 9", errRemoteChanged), errPermanent},
		{"Content-Range 不符", kinded(errMismatch, "unexpected Content-Range %q for offset %d", "bytes 0-9/10", 5), errPermanent},
		{"大小不符", kinded(errMismatch, "unexpected size: %d/%d", 12, 10), errPermanent},
		{"没有链接也取不到", errNoLink, errPermanent},
		{"磁盘满", &fs.PathError{Op: "write", Path: "a.bin", Err: syscall.ENOSPC}, errPermanent},
		{"无权限", &fs.PathError{Op: "open", Path: "a.bin", Err: syscall.EACCES}, errPermanent},
		{"改名失败", &os.LinkError{Op: "rename", Old: "a", New: "b", Err: syscall.EXDEV}, errPermanent},

		{"连接被重置", errBlip, errTransient},
		{"拨号失败", fmt.Errorf("download: %w", &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}), errTransient},
		{"域名解析失败", &net.DNSError{Err: "no such host", Name: "cdn.example", IsNotFound: true}, errTransient},
		{"超时", fmt.Errorf("probe: %w", timeoutErr{}), errTransient},
		{"连接中途断开", fmt.Errorf("part 0-9 read: %w", io.ErrUnexpectedEOF), errTransient},
		{"CDN 408", &statusError{408, "status 408"}, errTransient},
		{"CDN 429", &statusError{429, "status 429"}, errTransient},
		{"CDN 500", &statusError{500, "status 500"}, errTransient},
		{"CDN 503", &statusError{503, "part 0-9 status 503"}, errTransient},
		{"停滞", kinded(errStalled, "part 0-9 stalled: no data for %s", 30*time.Second), errTransient},
		{"短读", kinded(errShortRead, "part 0-9 short read %d/%d", 4, 10), errTransient},
		{"不完整", kinded(errIncomplete, "incomplete: %d/%d", 5, 100), errTransient},

		{"说不清的错误", errors.New("empty body"), errUnknown},
		{"文字像永久错误", errors.New("status 404: no space left on device"), errUnknown},
	} {
		if got := classify(c.err); got != c.want {
			t.Errorf("%s：classify(%v) = %d，想要 %d", c.name, c.err, got, c.want)
		}
	}
}

// The kinds keep the wording the errors had before they were typed.
func TestKindedKeepsMessage(t *testing.T) {
	err := kinded(errStalled, "part %d-%d stalled: no data for %s", 0, 9, 30*time.Second)
	if got, want := err.Error(), "part 0-9 stalled: no data for 30s"; got != want {
		t.Errorf("错误文字 %q，想要 %q", got, want)
	}
	if !errors.Is(err, errStalled) || errors.Is(err, errShortRead) {
		t.Error("kinded 的错误应当只匹配自己的种类")
	}
}
