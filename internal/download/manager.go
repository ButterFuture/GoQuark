package download

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/ButterFuture/GoQuark/internal/client"
)

// Status of a download task.
type Status string

const (
	StatusQueued     Status = "queued"
	StatusRunning    Status = "running"
	StatusFinalizing Status = "finalizing" // bytes complete; flushing/closing file
	StatusPausing    Status = "pausing"    // pause requested; waiting for workers (non-blocking UI)
	StatusPaused     Status = "paused"
	StatusRetrying   Status = "retrying" // transient failure; waiting out the backoff before another attempt
	StatusDone       Status = "done"
	StatusError      Status = "error"
	StatusCancel     Status = "cancelled"
)

// Task is a tracked download job.
type Task struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Dest      string    `json:"dest"`
	FID       string    `json:"fid,omitempty"`
	URL       string    `json:"-"`
	Total     int64     `json:"total"`
	Done      int64     `json:"done"`
	Speed     float64   `json:"speed"`
	Status    Status    `json:"status"`
	Error     string    `json:"error,omitempty"`
	PartSize  int       `json:"part_size,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	StartedAt time.Time `json:"started_at,omitempty"`
	EndedAt   time.Time `json:"ended_at,omitempty"`
	// ActiveElapsed is wall time spent actually downloading (excludes paused).
	ActiveElapsed time.Duration `json:"active_elapsed,omitempty"`
	// AutoPausedByQuit: set when pause is caused by app quit (not manual pause).
	// Only these tasks prompt "恢复下载" on next startup.
	AutoPausedByQuit bool `json:"auto_paused_by_quit,omitempty"`

	doneAt  atomic.Int64
	cancel  context.CancelFunc
	wg      sync.WaitGroup // set while run() is active
	running atomic.Bool
}

// Snapshot is a copy safe for UI/CLI.
type Snapshot struct {
	ID        string        `json:"id"`
	Name      string        `json:"name"`
	Dest      string        `json:"dest"`
	FID       string        `json:"fid,omitempty"`
	Total     int64         `json:"total"`
	Done      int64         `json:"done"`
	Speed     float64       `json:"speed"`
	Status    Status        `json:"status"`
	Error     string        `json:"error,omitempty"`
	CreatedAt time.Time     `json:"created_at"`
	StartedAt time.Time     `json:"started_at,omitempty"`
	EndedAt   time.Time     `json:"ended_at,omitempty"`
	Percent   float64       `json:"percent"`
	Elapsed   time.Duration `json:"elapsed"`             // time spent downloading so far
	ETA       time.Duration `json:"eta,omitempty"`       // estimated remaining (0 if unknown)
	HasETA    bool          `json:"has_eta"`             // true when ETA is meaningful
}

// PersistTask is disk form for download history (active + completed).
type PersistTask struct {
	ID               string    `json:"id"`
	Name             string    `json:"name"`
	Dest             string    `json:"dest"`
	FID              string    `json:"fid,omitempty"`
	Total            int64     `json:"total"`
	Done             int64     `json:"done"`
	PartSize         int       `json:"part_size,omitempty"`
	Status           Status    `json:"status"`
	Error            string    `json:"error,omitempty"`
	CreatedAt        time.Time `json:"created_at"`
	EndedAt          time.Time `json:"ended_at,omitempty"`
	ActiveElapsed    int64     `json:"active_elapsed_ns,omitempty"` // nanoseconds
	AutoPausedByQuit bool      `json:"auto_paused_by_quit,omitempty"`
}

// maxFinishedKeep caps the finished downloads kept on disk (active ones are
// always kept). It counts downloads the way the download center shows them: a
// folder download is one, however many files it holds. See trimHistory.
const maxFinishedKeep = 200

// How many files are fetched at once. A recursive folder download can queue
// hundreds, and each one opens its own set of range connections; without a cap
// the drive end starts refusing them and every task crawls. The cap is set by
// max_downloads in the config and bounded here. Per-file chunk concurrency is
// separate (concurrency in the config).
const (
	defaultMaxLive = 3
	maxLiveCap     = 10
)

// Auto-retry tuning for failed downloads (see run): a transient failure gets
// up to maxAutoRetries further attempts, waiting retryBackoffSteps[n-1]
// before attempt n. Variables so tests can shrink the timings.
var (
	maxAutoRetries    = 3
	retryBackoffSteps = []time.Duration{5 * time.Second, 15 * time.Second, 45 * time.Second}
)

// retryBackoff returns the wait before auto-retry n (1-based).
func retryBackoff(n int) time.Duration {
	if n < 1 {
		return 0
	}
	if n > len(retryBackoffSteps) {
		n = len(retryBackoffSteps)
	}
	return retryBackoffSteps[n-1]
}

// retryableErr classifies a download failure for the auto-retry loop. Auth
// problems, vanished files and disk trouble need the user and are permanent;
// network hiccups, rate limits and server errors are worth another attempt.
func retryableErr(err error) bool {
	if err == nil {
		return false
	}
	if client.IsAuthError(err) {
		return false
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		switch errno {
		case syscall.ENOSPC, syscall.EROFS, syscall.EACCES, syscall.EISDIR, syscall.ENOENT:
			return false
		}
		return true // ECONNRESET, ETIMEDOUT, EPIPE … transient
	}
	s := strings.ToLower(err.Error())
	for _, permanent := range []string{
		"no space left", "permission denied", "read-only file system",
		"status 404", "not found", "no such file",
	} {
		if strings.Contains(s, permanent) {
			return false
		}
	}
	return true
}

// Manager tracks concurrent downloads for TUI + CLI.
type Manager struct {
	mu        sync.RWMutex
	tasks     []*Task
	seq       int64
	client    *client.Client
	destDir   string
	statePath string
	loaded    bool
	// live hands out the file slots; a task parks on it until one is free.
	live *slots
	// saves counts the state writes still in flight. They run off the caller's
	// goroutine, so without it nothing can tell when the state file has
	// stopped changing.
	saves sync.WaitGroup
	// optional: re-resolve URL from fid on resume
	ResolveURL func(fid string) (url string, total int64, err error)
	// OnReloadSession, if set, rebinds the client from the saved login.
	OnReloadSession func()

	readOnly    bool        // never write the history (a viewer of it)
	store       Store       // the history on disk, opened on first use
	saveMu      sync.Mutex  // one Store.Save at a time
	savePending atomic.Bool // a coalesced save is scheduled
	// fetch fetches one file; nil means File. Tests swap in a stand-in so the
	// queue, pause and resume logic runs without the network.
	fetch func(ctx context.Context, c *client.Client, dlURL, dest string, opt Options) error
}

var (
	globalMu sync.Mutex
	global   *Manager
)

// Global returns the process-wide download manager (lazy).
func Global() *Manager {
	globalMu.Lock()
	defer globalMu.Unlock()
	if global == nil {
		global = NewManager(nil, "downloads")
	}
	return global
}

func NewManager(c *client.Client, destDir string) *Manager {
	if destDir == "" {
		destDir = "downloads"
	}
	m := &Manager{client: c, destDir: destDir, live: newSlots(defaultMaxLive)}
	m.statePath = defaultStatePath()
	return m
}

func defaultStatePath() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return filepath.Join(".", ".goquark-downloads.db")
	}
	return filepath.Join(home, ".config", "goquark", "downloads.db")
}

// storeLocked returns the history store, opening it on first use.
func (m *Manager) storeLocked() Store {
	if m.store == nil && m.statePath != "" {
		m.store = openStore(m.statePath, m.readOnly)
	}
	return m.store
}

// CloseStore flushes pending saves and closes the history store.
func (m *Manager) CloseStore() {
	m.WaitSaves()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.store != nil {
		_ = m.store.Close()
		m.store = nil
	}
}

// ensureLoaded reads history from disk once per process.
func (m *Manager) ensureLoaded() {
	m.mu.Lock()
	if m.loaded {
		m.mu.Unlock()
		return
	}
	m.mu.Unlock()
	_, _ = m.LoadPersisted()
	m.mu.Lock()
	m.loaded = true
	m.mu.Unlock()
}

func (m *Manager) BindClient(c *client.Client) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.client = c
}

func (m *Manager) SetDestDir(dir string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if dir != "" {
		m.destDir = dir
	}
}

func (m *Manager) DestDir() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.destDir
}

// SetMaxLive sets how many files download at once, for the queue already
// waiting too. 0 or less means the default (3); more than 10 is held at 10.
// It returns the limit now in force.
func (m *Manager) SetMaxLive(n int) int {
	switch {
	case n <= 0:
		n = defaultMaxLive
	case n > maxLiveCap:
		n = maxLiveCap
	}
	m.live.setLimit(n)
	return n
}

// SetReadOnly makes the manager a viewer of its state file: it loads it but
// never writes it, for a process that only shows the downloads.
func (m *Manager) SetReadOnly() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.readOnly = true
	m.resetStoreLocked()
}

// SetStatePath points the history at p: a *.json file, or a SQLite database
// for any other name (downloads.db).
func (m *Manager) SetStatePath(p string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if p != "" && p != m.statePath {
		m.statePath = p
		m.resetStoreLocked()
	}
}

func (m *Manager) resetStoreLocked() {
	if m.store != nil {
		_ = m.store.Close()
		m.store = nil
	}
}

// EnqueueOpts for new tasks.
type EnqueueOpts struct {
	Name string
	URL  string
	Dest string
	FID  string
	// Size is the file size the listing reported, 0 if unknown. It seeds the
	// task's total, so a folder in the download center can sum its files'
	// sizes before the queued ones have started.
	Size int64
}

// Enqueue starts a background download.
func (m *Manager) Enqueue(name, urlStr, dest string) (*Task, error) {
	return m.EnqueueEx(EnqueueOpts{Name: name, URL: urlStr, Dest: dest})
}

// EnqueueEx starts a background download with optional FID (for resume).
func (m *Manager) EnqueueEx(opt EnqueueOpts) (*Task, error) {
	m.ensureLoaded()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.client == nil {
		return nil, fmt.Errorf("download manager: no client bound")
	}
	if opt.URL == "" && opt.FID == "" {
		return nil, fmt.Errorf("download manager: need url or fid")
	}
	dest := opt.Dest
	if dest == "" {
		dest = filepath.Join(m.destDir, sanitize(opt.Name))
	}
	// Two tasks on one file would interleave their parts and share a single
	// .gqparts, and the loser would still report as complete. Different cloud
	// nodes can reach the same local path, so this is checked here rather than
	// trusted to the caller.
	if busy := m.busyAtLocked(dest); busy != nil {
		return nil, fmt.Errorf("目标路径已有下载任务：%s", dest)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return nil, fmt.Errorf("创建下载目录：%w", err)
	}
	m.seq++
	id := fmt.Sprintf("dl-%d-%d", time.Now().Unix()%100000, m.seq)
	t := &Task{
		ID:        id,
		Name:      opt.Name,
		Dest:      dest,
		FID:       opt.FID,
		URL:       opt.URL,
		Total:     max(opt.Size, 0),
		Status:    StatusQueued,
		CreatedAt: time.Now(),
	}
	m.tasks = append(m.tasks, t)
	m.launchLocked(m.client, t, false)
	_ = m.saveLocked()
	return t, nil
}

// launchLocked starts t's download goroutine. The wait-group counter has to be
// raised here, with m.mu still held, rather than inside run: a pause or a quit
// that reaches wg.Wait in between would otherwise see a zero counter and
// conclude the task had already stopped. Callers hold m.mu.
func (m *Manager) launchLocked(cl *client.Client, t *Task, resume bool) {
	t.wg.Add(1)
	t.running.Store(true)
	go m.run(cl, t, resume)
}

func (m *Manager) run(cl *client.Client, t *Task, resume bool) {
	defer func() {
		t.running.Store(false)
		t.wg.Done()
	}()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	m.mu.Lock()
	// Only abort if cancelled while waiting to start.
	// StatusPaused / StatusPausing here means a pause won the race after we were queued.
	if t.Status == StatusCancel {
		t.cancel = cancel
		cancel()
		m.mu.Unlock()
		return
	}
	if t.Status == StatusPaused || t.Status == StatusPausing {
		t.cancel = cancel
		cancel()
		m.mu.Unlock()
		return
	}
	t.cancel = cancel
	m.mu.Unlock()

	// Park until one of the file slots frees up. m.mu must be released first:
	// waiting with it held would freeze every other task, and the TUI with
	// them, for as long as the queue is busy.
	if !m.live.acquire(ctx) {
		return
	}
	defer m.live.release()

	m.mu.Lock()
	// Sitting in the queue is where a pause or a cancel is most likely to land,
	// so the status has to be read again now that the slot is ours.
	if ctx.Err() != nil || t.Status != StatusQueued {
		m.mu.Unlock()
		return
	}
	t.Status = StatusRunning
	// first start or resume: mark segment start for elapsed accumulation
	t.StartedAt = time.Now()
	t.Error = ""
	urlStr := t.URL
	fid := t.FID
	dest := t.Dest
	resolve := m.ResolveURL
	fetch := m.fetch
	m.mu.Unlock()
	if fetch == nil {
		fetch = File
	}

	// Resolve the link now, not at enqueue time: a CDN link handed out while
	// the task waited its turn may already have expired.
	var resolveErr error
	if (urlStr == "" || resume) && fid != "" && resolve != nil {
		u, _, err := resolve(fid)
		resolveErr = err
		if err == nil && u != "" {
			urlStr = u
			m.mu.Lock()
			t.URL = u
			m.mu.Unlock()
		}
	}
	if ctx.Err() != nil {
		// paused or cancelled while resolving; leave the status alone
		return
	}
	if urlStr == "" {
		if resolveErr != nil {
			m.finish(t, StatusError, resolveErr)
			return
		}
		m.finish(t, StatusError, fmt.Errorf("empty download url"))
		return
	}

	// try download; on failure refresh CDN URL once and retry (common for small files)
	err := fetch(ctx, cl, urlStr, dest, Options{
		Resume: resume,
		OnProgress: func(done, total int64, speed float64) {
			t.doneAt.Store(done)
			m.mu.Lock()
			t.Done = done
			t.Total = total
			t.Speed = speed
			// When bytes hit 100% but File() has not returned, we are flushing/closing.
			// Surface that so TUI can show spinner instead of stuck "下载中 100%".
			if t.Status == StatusRunning && total > 0 && done >= total {
				t.Status = StatusFinalizing
				t.Speed = 0
			}
			m.mu.Unlock()
		},
	})
	if err != nil && ctx.Err() == nil && retryableErr(err) && fid != "" && resolve != nil {
		if u, _, rerr := resolve(fid); rerr == nil && u != "" && u != urlStr {
			urlStr = u
			m.mu.Lock()
			t.URL = u
			m.mu.Unlock()
			err = fetch(ctx, cl, urlStr, dest, Options{
				Resume: true,
				OnProgress: func(done, total int64, speed float64) {
					t.doneAt.Store(done)
					m.mu.Lock()
					t.Done = done
					t.Total = total
					t.Speed = speed
					if t.Status == StatusRunning && total > 0 && done >= total {
						t.Status = StatusFinalizing
						t.Speed = 0
					}
					m.mu.Unlock()
				},
			})
		}
	}

	// Auto-retry transient failures with backoff. A download can die on a
	// network blip, a rate limit or a server hiccup; instead of leaving the
	// task in the error list for a manual retry, give it a few more attempts
	// on a freshly resolved link. Permanent errors (auth, file gone, disk
	// full) and user pauses/cancels fail as before. The task shows as
	// "retrying" while it waits; every attempt resumes from the part map, so
	// no bytes are lost between tries.
	autoRetries := 0
	for err != nil && ctx.Err() == nil && autoRetries < maxAutoRetries && retryableErr(err) {
		wait := retryBackoff(autoRetries + 1)
		m.mu.Lock()
		if ctx.Err() != nil {
			// A pause/cancel raced into this iteration (it may have landed
			// between the loop-condition check and here): do not overwrite
			// the status — pauseMany and the handlers below own it.
			m.mu.Unlock()
			break
		}
		autoRetries++
		t.Status = StatusRetrying
		t.Speed = 0
		t.Error = fmt.Sprintf("下载失败，自动重试 %d/%d，%s 后继续", autoRetries, maxAutoRetries, wait)
		m.mu.Unlock()
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
		if ctx.Err() != nil {
			// Paused or cancelled while waiting: leave the status to the
			// handlers below (pauseMany already marked it Pausing).
			break
		}
		// Fresh link for every retry: the old one may be what failed.
		if fid != "" && resolve != nil {
			if u, _, rerr := resolve(fid); rerr == nil && u != "" {
				urlStr = u
				m.mu.Lock()
				t.URL = u
				m.mu.Unlock()
			}
		}
		m.mu.Lock()
		if ctx.Err() != nil {
			// Same race as above, after the resolve round-trip.
			m.mu.Unlock()
			break
		}
		t.Status = StatusRunning
		t.Error = ""
		m.mu.Unlock()
		err = fetch(ctx, cl, urlStr, dest, Options{
			Resume: true,
			OnProgress: func(done, total int64, speed float64) {
				t.doneAt.Store(done)
				m.mu.Lock()
				t.Done = done
				t.Total = total
				t.Speed = speed
				if t.Status == StatusRunning && total > 0 && done >= total {
					t.Status = StatusFinalizing
					t.Speed = 0
				}
				m.mu.Unlock()
			},
		})
	}
	if err != nil && autoRetries > 0 && ctx.Err() == nil {
		// Surface that the task already tried on its own, so the error is
		// not mistaken for a first-attempt failure needing manual action.
		err = fmt.Errorf("自动重试 %d 次后仍失败: %w", autoRetries, err)
	}

	// accumulate this run's active time before status finalization
	m.mu.Lock()
	if !t.StartedAt.IsZero() {
		t.ActiveElapsed += time.Since(t.StartedAt)
		t.StartedAt = time.Time{} // close segment so snap() won't double-count
	}
	m.mu.Unlock()

	if err != nil {
		if ctx.Err() != nil {
			// paused/cancelled — keep partial progress; NEVER disk-I/O under lock
			// (save would block List() and freeze the TUI).
			m.mu.Lock()
			t.EndedAt = time.Now()
			t.Done = t.doneAt.Load()
			t.Speed = 0
			// pauseMany sets Pausing first; settle to Paused here
			if t.Status == StatusPausing || t.Status == StatusPaused {
				t.Status = StatusPaused
			} else if t.Status != StatusPaused {
				t.Status = StatusCancel
				// keep a more informative message (e.g. cancelMany's
				// "cancelled by user") if one was already set
				if t.Error == "" {
					t.Error = "cancelled"
				}
			}
			m.mu.Unlock()
			// async persist so UI keeps spinning
			m.saves.Add(1)
			go func() {
				defer m.saves.Done()
				m.saveAsync()
			}()
			return
		}
		// shorten huge URL noise in UI: keep first line / host error only
		m.finish(t, StatusError, shortErr(err))
		return
	}
	m.finish(t, StatusDone, nil)
}

func shortErr(err error) error {
	if err == nil {
		return nil
	}
	s := err.Error()
	// strip long query strings from URLs in errors
	if i := strings.Index(s, "https://"); i >= 0 {
		rest := s[i:]
		// cut at ? or space
		end := len(rest)
		if j := strings.IndexAny(rest, "? 	\n"); j >= 0 {
			end = j
		}
		// keep host path only
		host := rest[:end]
		if len(host) > 80 {
			host = host[:80] + "…"
		}
		prefix := strings.TrimSpace(s[:i])
		if prefix == "" || prefix == "Get" || prefix == "download:" {
			return fmt.Errorf("下载失败: %s", host)
		}
		return fmt.Errorf("%s %s", prefix, host)
	}
	if len(s) > 160 {
		return fmt.Errorf("%s…", s[:160])
	}
	return err
}

func (m *Manager) finish(t *Task, st Status, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t.EndedAt = time.Now()
	t.Done = t.doneAt.Load()
	t.Speed = 0
	t.Status = st
	if err != nil {
		t.Error = err.Error()
	}
	if st == StatusDone {
		if t.Total == 0 {
			if fi, e := os.Stat(t.Dest); e == nil {
				t.Total = fi.Size()
				t.Done = fi.Size()
			}
		} else if t.Done < t.Total {
			t.Done = t.Total
		}
		// part map removal is best-effort and non-critical for UI
		go func(path string) { _ = os.Remove(partMapPath(path)) }(t.Dest)
	}
	_ = m.saveLocked()
}

// PauseAll signals pause on all running/queued/finalizing tasks and returns immediately.
// Worker teardown + state save happen in a background goroutine so the TUI
// never blocks. Prefer this for interactive pause.
func (m *Manager) PauseAll() int {
	return m.pauseMany(nil, false)
}

// PauseAllWait is like PauseAll but waits until in-flight parts finish.
// Call only from a tea.Cmd / background worker — never from the UI event loop.
func (m *Manager) PauseAllWait() int {
	return m.pauseMany(nil, true)
}

// PauseID signals pause on one task and returns immediately (non-blocking).
func (m *Manager) PauseID(id string) bool {
	if id == "" {
		return false
	}
	return m.pauseMany(map[string]bool{id: true}, false) > 0
}

// PauseIDs signals pause on every listed task, e.g. all files of one folder,
// and returns how many were pausable. Non-blocking, like PauseID.
func (m *Manager) PauseIDs(ids []string) int {
	if len(ids) == 0 {
		return 0
	}
	return m.pauseMany(idSet(ids), false)
}

func idSet(ids []string) map[string]bool {
	set := make(map[string]bool, len(ids))
	for _, id := range ids {
		set[id] = true
	}
	return set
}

// pauseMany marks matching tasks as Pausing and cancels them.
// UI shows spinner on StatusPausing; background settles to StatusPaused.
// wait=true blocks until workers finish (quit path only) and marks AutoPausedByQuit.
func (m *Manager) pauseMany(ids map[string]bool, wait bool) int {
	m.mu.Lock()
	var active []*Task
	for _, t := range m.tasks {
		switch t.Status {
		case StatusRunning, StatusQueued, StatusFinalizing, StatusRetrying:
			// ok to pause
		default:
			continue
		}
		if ids != nil && !ids[t.ID] {
			continue
		}
		// Intermediate state: UI shows "暂停中" + spinner; TUI never waits.
		t.Status = StatusPausing
		t.Speed = 0
		// wait=true is only used by quit → these should auto-resume next launch
		if wait {
			t.AutoPausedByQuit = true
		} else {
			// manual pause: never auto-prompt on next start
			t.AutoPausedByQuit = false
		}
		if t.cancel != nil {
			t.cancel()
		}
		active = append(active, t)
	}
	m.mu.Unlock()
	if len(active) == 0 {
		return 0
	}
	finish := func() {
		for _, t := range active {
			t.wg.Wait()
		}
		m.mu.Lock()
		for _, t := range active {
			// run() may already have set Paused; ensure settled
			if t.Status == StatusPausing || t.Status == StatusPaused {
				t.Status = StatusPaused
				t.Done = t.doneAt.Load()
				t.EndedAt = time.Now()
				t.Speed = 0
			}
		}
		m.mu.Unlock()
		// disk I/O outside lock — critical for non-blocking TUI
		m.saveAsync()
	}
	if wait {
		finish()
	} else {
		go finish()
	}
	return len(active)
}

// CancelID cancels one task without blocking the caller.
func (m *Manager) CancelID(id string) bool {
	if id == "" {
		return false
	}
	return m.cancelMany(map[string]bool{id: true}, false) > 0
}

// CancelIDs cancels every listed task that is still incomplete and returns
// how many it cancelled. Non-blocking, like CancelID.
func (m *Manager) CancelIDs(ids []string) int {
	if len(ids) == 0 {
		return 0
	}
	return m.cancelMany(idSet(ids), false)
}

// CancelAll cancels all incomplete tasks without blocking the caller.
func (m *Manager) CancelAll() int {
	return m.cancelMany(nil, false)
}

// cancelMany marks tasks cancelled. ids nil = all incomplete.
func (m *Manager) cancelMany(ids map[string]bool, wait bool) int {
	m.mu.Lock()
	var active []*Task
	n := 0
	for _, t := range m.tasks {
		switch t.Status {
		case StatusRunning, StatusQueued, StatusFinalizing, StatusRetrying, StatusPaused, StatusError:
			if ids != nil && !ids[t.ID] {
				continue
			}
			if t.Status == StatusRunning || t.Status == StatusQueued || t.Status == StatusFinalizing || t.Status == StatusRetrying || t.Status == StatusPausing {
				if t.cancel != nil {
					t.cancel()
				}
				active = append(active, t)
			}
			t.Status = StatusCancel
			t.Error = "cancelled by user"
			t.Speed = 0
			t.EndedAt = time.Now()
			n++
		}
	}
	m.mu.Unlock()
	finish := func() {
		for _, t := range active {
			t.wg.Wait()
		}
		m.mu.Lock()
		_ = m.saveLocked()
		m.mu.Unlock()
	}
	if len(active) > 0 {
		if wait {
			finish()
		} else {
			go finish()
		}
	} else {
		m.mu.Lock()
		_ = m.saveLocked()
		m.mu.Unlock()
	}
	return n
}

// ResumeID resumes one paused/error task.
func (m *Manager) ResumeID(id string) bool {
	return m.ResumeIDs([]string{id}) > 0
}

// ResumeIDs resumes every listed paused/error/cancelled task, e.g. all files
// of one folder, and returns how many it restarted. They queue for the file
// slots like any other task.
func (m *Manager) ResumeIDs(ids []string) int {
	want := idSet(ids)
	m.mu.Lock()
	defer m.mu.Unlock()
	cl := m.client
	if cl == nil {
		return 0
	}
	n := 0
	for _, t := range m.tasks {
		// allow retry on any error, and resume paused/incomplete
		if !want[t.ID] {
			continue
		}
		switch t.Status {
		case StatusPaused, StatusError, StatusCancel:
			// ok
		default:
			continue
		}
		if t.running.Load() {
			continue
		}
		// CRITICAL: must leave StatusPaused before go run().
		// run() aborts immediately if it still sees StatusPaused (pause-race guard).
		t.Status = StatusQueued
		t.Error = ""
		t.Speed = 0
		t.AutoPausedByQuit = false
		m.launchLocked(cl, t, true)
		n++
	}
	return n
}


// AtDisplay returns snapshot for display index (active first, then finished), or nil.
func (m *Manager) AtDisplay(i int) *Snapshot {
	list := m.List()
	if i < 0 || i >= len(list) {
		return nil
	}
	s := list[i]
	return &s
}

// LiveCount reports how many files are downloading right now (holding a
// slot), how many wait for one, and the limit.
func (m *Manager) LiveCount() (live, queued, limit int) {
	m.mu.RLock()
	for _, t := range m.tasks {
		switch t.Status {
		case StatusRunning, StatusFinalizing, StatusRetrying:
			live++
		case StatusQueued:
			queued++
		}
	}
	m.mu.RUnlock()
	m.live.mu.Lock()
	limit = m.live.limit
	m.live.mu.Unlock()
	return live, queued, limit
}

// ActiveCount returns running+queued+finalizing.
func (m *Manager) ActiveCount() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	n := 0
	for _, t := range m.tasks {
		if t.Status == StatusRunning || t.Status == StatusQueued || t.Status == StatusFinalizing || t.Status == StatusPausing || t.Status == StatusRetrying {
			n++
		}
	}
	return n
}

// healCompletePaused: if a task is paused/error but already has all bytes, mark done.
// Happens when user paused during finalizing or quit at 100%.
func (m *Manager) healCompletePaused() {
	m.mu.Lock()
	changed := false
	for _, t := range m.tasks {
		if t.Status != StatusPaused && t.Status != StatusPausing && t.Status != StatusError {
			continue
		}
		done := t.doneAt.Load()
		if done == 0 {
			done = t.Done
		}
		if t.Total > 0 && done >= t.Total {
			t.Status = StatusDone
			t.Done = t.Total
			t.doneAt.Store(t.Total)
			t.Speed = 0
			t.Error = ""
			t.AutoPausedByQuit = false
			if t.EndedAt.IsZero() {
				t.EndedAt = time.Now()
			}
			changed = true
		}
	}
	m.mu.Unlock()
	if changed {
		m.saveAsync()
	}
}

// IncompleteCount returns incomplete tasks that should prompt resume-on-start.
// Manual pause / user cancel do NOT count — only quit-induced pause (or legacy
// crash-recovered running tasks without the flag yet treated carefully).
func (m *Manager) IncompleteCount() int {
	return m.QuitPausedCount()
}

// QuitPausedCount is tasks paused because the app exited while they were downloading.
func (m *Manager) QuitPausedCount() int {
	m.ensureLoaded()
	m.mu.RLock()
	defer m.mu.RUnlock()
	n := 0
	for _, t := range m.tasks {
		if t.Status == StatusPaused && t.AutoPausedByQuit {
			n++
		}
	}
	return n
}

// ClearQuitResumeFlags drops auto-resume markers after user declines startup prompt.
// Tasks stay paused; they won't re-prompt until next quit-pause.
func (m *Manager) ClearQuitResumeFlags() {
	m.mu.Lock()
	changed := false
	for _, t := range m.tasks {
		if t.AutoPausedByQuit {
			t.AutoPausedByQuit = false
			changed = true
		}
	}
	m.mu.Unlock()
	if changed {
		m.saveAsync()
	}
}

// isActiveGroup: still "in progress" section (top of download center).
func isActiveGroup(s Status) bool {
	switch s {
	case StatusRunning, StatusQueued, StatusFinalizing, StatusPausing, StatusRetrying, StatusPaused, StatusError:
		return true
	default:
		return false
	}
}

// List returns snapshots in display order:
//  1. active group (running/queued/paused/error) — newest first
//  2. finished group (done/cancelled) — newest first
// Completed tasks are kept (not auto-removed).
// Within each group: later downloads on top, earlier ones below.
func (m *Manager) List() []Snapshot {
	m.ensureLoaded()
	m.healCompletePaused()
	m.mu.RLock()
	defer m.mu.RUnlock()
	var active, finished []Snapshot
	for _, t := range m.tasks {
		s := snap(t)
		// live progress for running tasks
		if t.Status == StatusRunning || t.Status == StatusQueued || t.Status == StatusFinalizing || t.Status == StatusPausing || t.Status == StatusRetrying {
			s.Done = t.doneAt.Load()
			if s.Total > 0 {
				s.Percent = float64(s.Done) * 100 / float64(s.Total)
			}
		}
		if isActiveGroup(t.Status) {
			active = append(active, s)
		} else {
			finished = append(finished, s)
		}
	}
	// 组内：后下载的在上面（新 → 旧）
	sort.SliceStable(active, func(i, j int) bool {
		return active[i].CreatedAt.After(active[j].CreatedAt)
	})
	sort.SliceStable(finished, func(i, j int) bool {
		// prefer end time when available so completion order is stable
		ai, aj := finished[i].EndedAt, finished[j].EndedAt
		if !ai.IsZero() && !aj.IsZero() && !ai.Equal(aj) {
			return ai.After(aj)
		}
		return finished[i].CreatedAt.After(finished[j].CreatedAt)
	})
	out := make([]Snapshot, 0, len(active)+len(finished))
	out = append(out, active...)
	out = append(out, finished...)
	return out
}

// ClearFinished removes done/error/cancelled (not paused/running).
// Explicit user action only — completed items stay until cleared.
func (m *Manager) ClearFinished() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	kept := m.tasks[:0]
	removed := 0
	for _, t := range m.tasks {
		if t.Status == StatusDone || t.Status == StatusError || t.Status == StatusCancel {
			removed++
			continue
		}
		kept = append(kept, t)
	}
	m.tasks = kept
	_ = m.saveLocked()
	return removed
}

// LoadPersisted loads tasks from disk (does not auto-start).
// Completed tasks are restored so the download center keeps history.
func (m *Manager) LoadPersisted() ([]PersistTask, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.storeLocked()
	if st == nil {
		return nil, nil
	}
	items, err := st.Load()
	if err != nil {
		return nil, err
	}
	type key struct{ dest, name, fid string }
	haveID := make(map[string]bool, len(m.tasks))
	have := make(map[key]bool, len(m.tasks))
	for _, t := range m.tasks {
		haveID[t.ID] = true
		have[key{t.Dest, t.Name, t.FID}] = true
	}
	for _, it := range items {
		// skip if already present
		if haveID[it.ID] || have[key{it.Dest, it.Name, it.FID}] {
			continue
		}
		haveID[it.ID] = true
		have[key{it.Dest, it.Name, it.FID}] = true
		st := it.Status
		if st == "" {
			st = StatusPaused
		}
		// incomplete that was running at crash → treat as quit-pause (offer resume)
		autoQuit := it.AutoPausedByQuit
		switch st {
		case StatusRunning, StatusQueued, StatusFinalizing, StatusPausing, StatusRetrying:
			st = StatusPaused
			autoQuit = true // abrupt exit / old build without flag
		case StatusDone, StatusCancel, StatusPaused, StatusError:
			// keep as-is; AutoPausedByQuit from disk decides resume prompt
		default:
			st = StatusPaused
		}
		t := &Task{
			ID:               it.ID,
			Name:             it.Name,
			Dest:             it.Dest,
			FID:              it.FID,
			Total:            it.Total,
			Done:             it.Done,
			PartSize:         it.PartSize,
			Status:           st,
			Error:            it.Error,
			CreatedAt:        it.CreatedAt,
			EndedAt:          it.EndedAt,
			ActiveElapsed:    time.Duration(it.ActiveElapsed),
			AutoPausedByQuit: autoQuit,
		}
		if t.ID == "" {
			m.seq++
			t.ID = fmt.Sprintf("dl-resume-%d", m.seq)
		}
		if t.Status == StatusDone && t.Done == 0 && t.Total > 0 {
			t.Done = t.Total
		}
		t.doneAt.Store(t.Done)
		m.tasks = append(m.tasks, t)
	}
	return items, nil
}

// FindByFIDInDir returns the newest task with same FID whose dest is under destDir.
// destDir compared via filepath.Clean. Empty fid returns nil.
func (m *Manager) FindByFIDInDir(fid, destDir string) *Snapshot {
	if fid == "" {
		return nil
	}
	destDir = filepath.Clean(destDir)
	m.mu.RLock()
	defer m.mu.RUnlock()
	return snapOf(m.findLocked(func(t *Task) bool {
		return t.FID == fid && filepath.Clean(filepath.Dir(t.Dest)) == destDir
	}))
}

// FindAtDest returns the task for fid at exactly dest. A recursive download can
// place one cloud file at more than one path, so matching on the directory
// alone the way FindByFIDInDir does would fold those into a single task and
// skip all but the first.
func (m *Manager) FindAtDest(fid, dest string) *Snapshot {
	if fid == "" {
		return nil
	}
	dest = filepath.Clean(dest)
	m.mu.RLock()
	defer m.mu.RUnlock()
	return snapOf(m.findLocked(func(t *Task) bool {
		return t.FID == fid && filepath.Clean(t.Dest) == dest
	}))
}

// BusyAtDest returns the task that currently holds dest, or nil. The TUI asks
// before it unlinks a file to download it again.
func (m *Manager) BusyAtDest(dest string) *Snapshot {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return snapOf(m.busyAtLocked(dest))
}

// findLocked returns the best task satisfying match: an active one in
// preference to a finished one, and the later of two equals. Callers hold m.mu.
func (m *Manager) findLocked(match func(*Task) bool) *Task {
	var best *Task
	for _, t := range m.tasks {
		if !match(t) {
			continue
		}
		if best == nil || rankStatus(t.Status) >= rankStatus(best.Status) {
			best = t
		}
	}
	return best
}

// busyAtLocked returns a task that still owns the file at dest. Callers hold
// m.mu.
func (m *Manager) busyAtLocked(dest string) *Task {
	dest = filepath.Clean(dest)
	return m.findLocked(func(t *Task) bool {
		return holdsDest(t.Status) && filepath.Clean(t.Dest) == dest
	})
}

// holdsDest is true while a task is still writing its file or is about to.
// StatusPaused is deliberately absent: a paused task keeps its part file so it
// can resume, but the user is allowed to replace it. StatusRetrying counts:
// the task holds a live slot and its next attempt writes the same file.
func holdsDest(s Status) bool {
	switch s {
	case StatusRunning, StatusQueued, StatusFinalizing, StatusPausing, StatusRetrying:
		return true
	default:
		return false
	}
}

func snapOf(t *Task) *Snapshot {
	if t == nil {
		return nil
	}
	s := snap(t)
	return &s
}

func rankStatus(s Status) int {
	switch s {
	case StatusRunning, StatusRetrying:
		return 5
	case StatusFinalizing:
		return 5
	case StatusPausing:
		return 4
	case StatusQueued:
		return 4
	case StatusPaused:
		return 3
	case StatusError:
		return 2
	case StatusDone:
		return 1
	default:
		return 0
	}
}

// DisplayIndex returns display-order index of task id, or -1.
func (m *Manager) DisplayIndex(id string) int {
	list := m.List()
	for i := range list {
		if list[i].ID == id {
			return i
		}
	}
	return -1
}


// ResumePaused starts all paused tasks that were auto-paused by quit.
// Manual pauses stay paused unless the user resumes them individually / with r after selecting.
// For the bulk "r" key and startup confirm, we only resume AutoPausedByQuit.
// Pass all=true to resume every paused/error task (download-center "r").
func (m *Manager) ResumePaused() int {
	return m.resumePaused(true)
}

// ResumeQuitPaused resumes only quit-induced pauses (startup prompt).
func (m *Manager) ResumeQuitPaused() int {
	return m.resumePaused(false)
}

func (m *Manager) resumePaused(all bool) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	cl := m.client
	if cl == nil {
		return 0
	}
	n := 0
	for _, t := range m.tasks {
		switch t.Status {
		case StatusPaused:
			if !all && !t.AutoPausedByQuit {
				continue
			}
		case StatusError, StatusCancel:
			if !all {
				continue // startup only cares about quit-paused
			}
		default:
			continue
		}
		if t.running.Load() {
			continue
		}
		// leave paused before run() — see ResumeID comment
		t.Status = StatusQueued
		t.Error = ""
		t.Speed = 0
		t.AutoPausedByQuit = false // clear once we resume
		// Same slot limit applies, so a bulk resume queues rather than
		// starting everything at once.
		m.launchLocked(cl, t, true)
		n++
	}
	return n
}

// RemoveID drops a task from the list (and from disk state). Returns true if found.
// Does not delete the local file.
func (m *Manager) RemoveID(id string) bool {
	if id == "" {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	kept := m.tasks[:0]
	found := false
	for _, t := range m.tasks {
		if t.ID == id {
			found = true
			// stop if still running or waiting out a retry backoff —
			// otherwise the orphan keeps writing the file invisibly
			if t.cancel != nil && (t.Status == StatusRunning || t.Status == StatusQueued || t.Status == StatusRetrying) {
				t.cancel()
			}
			continue
		}
		kept = append(kept, t)
	}
	if found {
		m.tasks = kept
		_ = m.saveLocked()
	}
	return found
}

// ClearStaleDone removes done tasks whose Dest file no longer exists.
// Returns number of records removed.
func (m *Manager) ClearStaleDone() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	kept := m.tasks[:0]
	n := 0
	for _, t := range m.tasks {
		if t.Status == StatusDone {
			if _, err := os.Stat(t.Dest); err != nil {
				n++
				continue
			}
		}
		kept = append(kept, t)
	}
	if n > 0 {
		m.tasks = kept
		_ = m.saveLocked()
	}
	return n
}

// UniqueDest returns path with " (2)", " (3)" … before extension if path exists.
func UniqueDest(path string) string {
	if _, err := os.Stat(path); err != nil {
		return path
	}
	dir := filepath.Dir(path)
	base := filepath.Base(path)
	ext := filepath.Ext(base)
	name := strings.TrimSuffix(base, ext)
	for i := 2; i < 1000; i++ {
		cand := filepath.Join(dir, fmt.Sprintf("%s (%d)%s", name, i, ext))
		if _, err := os.Stat(cand); err != nil {
			return cand
		}
	}
	return filepath.Join(dir, fmt.Sprintf("%s (%d)%s", name, time.Now().Unix()%1000, ext))
}

// HasPersistedIncomplete reports whether state file has incomplete jobs.
func HasPersistedIncomplete() (int, error) {
	path := defaultStatePath()
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	var items []PersistTask
	if err := json.Unmarshal(b, &items); err != nil {
		return 0, err
	}
	n := 0
	for _, it := range items {
		if it.Status == StatusDone || it.Status == StatusCancel {
			continue
		}
		if it.Total > 0 && it.Done >= it.Total && it.Status != StatusError {
			continue
		}
		n++
	}
	return n, nil
}

// saveDelay coalesces the saves of a burst — a folder of thousands of files
// queueing or finishing — into one write of what changed.
var saveDelay = 300 * time.Millisecond

// saveLocked schedules a save of the history; callers hold m.mu, so the
// snapshot and the disk I/O happen later, off the lock.
func (m *Manager) saveLocked() error {
	m.scheduleSave()
	return nil
}

// saveAsync is saveLocked for callers that do not hold m.mu.
func (m *Manager) saveAsync() { m.scheduleSave() }

func (m *Manager) scheduleSave() {
	if !m.savePending.CompareAndSwap(false, true) {
		return // the scheduled save will see this change too
	}
	m.saves.Add(1)
	go func() {
		defer m.saves.Done()
		time.Sleep(saveDelay)
		// Cleared before the snapshot: a change after this point schedules
		// the next save rather than being lost.
		m.savePending.Store(false)
		m.flush()
	}()
}

// flush writes the current history now.
func (m *Manager) flush() {
	m.saveMu.Lock()
	defer m.saveMu.Unlock()
	m.mu.Lock()
	if m.readOnly {
		m.mu.Unlock()
		return
	}
	st := m.storeLocked()
	var items []PersistTask
	if st != nil {
		items = m.snapshotLocked()
	}
	m.mu.Unlock()
	if st == nil {
		return
	}
	if err := st.Save(items); err != nil {
		log.Printf("download history: save: %v", err)
	}
}

// snapshotLocked is the history as it should be on disk.
func (m *Manager) snapshotLocked() []PersistTask {
	var active, finished []PersistTask
	for _, t := range m.tasks {
		// skip pure empty errors that never started
		if t.Status == StatusError && t.Done == 0 && t.Total == 0 {
			continue
		}
		item := PersistTask{
			ID:            t.ID,
			Name:          t.Name,
			Dest:          t.Dest,
			FID:           t.FID,
			Total:         t.Total,
			Done:          t.doneAt.Load(),
			PartSize:      t.PartSize,
			Status:        t.Status,
			Error:         t.Error,
			CreatedAt:     t.CreatedAt,
			EndedAt:       t.EndedAt,
			ActiveElapsed:    t.ActiveElapsed.Nanoseconds(),
			AutoPausedByQuit: t.AutoPausedByQuit,
		}
		if item.Done == 0 && t.Done > 0 {
			item.Done = t.Done
		}
		if isActiveGroup(t.Status) {
			// running/queued/pausing/finalizing persist as paused so restart is safe
			switch item.Status {
			case StatusRunning, StatusQueued, StatusFinalizing, StatusPausing:
				item.Status = StatusPaused
			}
			active = append(active, item)
		} else {
			finished = append(finished, item)
		}
	}
	finished = trimHistory(active, finished)
	items := make([]PersistTask, 0, len(active)+len(finished))
	items = append(items, active...)
	items = append(items, finished...)
	return items
}

// historyGroup names the download a task belongs to: the top folder of a
// folder download, or the task itself for a single file. The name is the
// file's path under the download root, so the top folder is its destination
// with all but the first component taken off.
func historyGroup(it PersistTask) string {
	parts := strings.FieldsFunc(it.Name, func(r rune) bool { return r == '/' || r == '\\' })
	if len(parts) <= 1 || it.Dest == "" {
		return "task:" + it.ID
	}
	dir := it.Dest
	for range len(parts) - 1 {
		dir = filepath.Dir(dir)
	}
	return "dir:" + dir
}

// trimHistory keeps the newest maxFinishedKeep finished downloads and drops
// older ones whole: a folder is never cut down to part of its files. A folder
// that still has an active file is always kept in full, or its finished files
// would vanish from under it.
func trimHistory(active, finished []PersistTask) []PersistTask {
	live := map[string]bool{}
	for _, it := range active {
		live[historyGroup(it)] = true
	}
	newest := map[string]time.Time{}
	for _, it := range finished {
		g := historyGroup(it)
		if t, ok := newest[g]; !ok || it.CreatedAt.After(t) {
			newest[g] = it.CreatedAt
		}
	}
	var groups []string
	for g := range newest {
		if !live[g] {
			groups = append(groups, g)
		}
	}
	if len(groups) <= maxFinishedKeep {
		return finished
	}
	sort.Slice(groups, func(i, j int) bool {
		if ti, tj := newest[groups[i]], newest[groups[j]]; !ti.Equal(tj) {
			return ti.After(tj)
		}
		return groups[i] < groups[j]
	})
	keep := map[string]bool{}
	for _, g := range groups[:maxFinishedKeep] {
		keep[g] = true
	}
	out := make([]PersistTask, 0, len(finished))
	for _, it := range finished {
		if g := historyGroup(it); keep[g] || live[g] {
			out = append(out, it)
		}
	}
	return out
}

func snap(t *Task) Snapshot {
	s := Snapshot{
		ID:        t.ID,
		Name:      t.Name,
		Dest:      t.Dest,
		FID:       t.FID,
		Total:     t.Total,
		Done:      t.Done,
		Speed:     t.Speed,
		Status:    t.Status,
		Error:     t.Error,
		CreatedAt: t.CreatedAt,
		StartedAt: t.StartedAt,
		EndedAt:   t.EndedAt,
	}
	if t.Total > 0 {
		s.Percent = float64(t.Done) * 100 / float64(t.Total)
	}
	// elapsed: accumulated active time + current running segment
	elapsed := t.ActiveElapsed
	if t.Status == StatusRunning && !t.StartedAt.IsZero() {
		elapsed += time.Since(t.StartedAt)
	}
	// fallbacks when ActiveElapsed was never recorded (older builds / crash)
	if elapsed <= 0 {
		switch {
		case !t.StartedAt.IsZero() && !t.EndedAt.IsZero():
			elapsed = t.EndedAt.Sub(t.StartedAt)
		case !t.CreatedAt.IsZero() && !t.EndedAt.IsZero() &&
			(t.Status == StatusDone || t.Status == StatusPaused || t.Status == StatusError || t.Status == StatusCancel):
			// rough: created→ended (includes idle, but better than blank for history)
			elapsed = t.EndedAt.Sub(t.CreatedAt)
		}
		if elapsed < 0 {
			elapsed = 0
		}
	}
	s.Elapsed = elapsed

	// ETA from current speed (preferred) or average speed from elapsed
	// Finalizing = bytes done; no remaining ETA.
	if t.Status == StatusRunning || t.Status == StatusQueued || t.Status == StatusRetrying {
		remain := t.Total - t.Done
		if remain < 0 {
			remain = 0
		}
		spd := t.Speed
		if spd <= 0 && elapsed > time.Second && t.Done > 0 {
			spd = float64(t.Done) / elapsed.Seconds()
		}
		if spd > 1 && t.Total > 0 && remain > 0 {
			s.ETA = time.Duration(float64(remain)/spd*float64(time.Second)) + time.Second/2
			// clamp insane ETAs
			if s.ETA > 99*time.Hour {
				s.ETA = 99 * time.Hour
			}
			s.HasETA = true
		}
	}
	return s
}

// FormatDuration formats d as human short string: 3s / 1m20s / 1h05m / 2d03h
func FormatDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	d = d.Round(time.Second)
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	if d < time.Hour {
		m := int(d.Minutes())
		s := int(d.Seconds()) % 60
		return fmt.Sprintf("%dm%02ds", m, s)
	}
	if d < 24*time.Hour {
		h := int(d.Hours())
		m := int(d.Minutes()) % 60
		return fmt.Sprintf("%dh%02dm", h, m)
	}
	days := int(d.Hours()) / 24
	h := int(d.Hours()) % 24
	return fmt.Sprintf("%dd%02dh", days, h)
}

// SanitizeFilename makes a server-supplied file name safe to join onto a
// destination directory on any OS. Both separators are stripped (Windows
// treats "\\" as one, so replacing only "/" would leave "..\\..\\x" able to
// escape the download dir), along with the drive-letter colon, control
// characters, and the trailing dots/spaces Windows silently drops. A name that
// reduces to "." or ".." would resolve to a directory rather than a file.
func SanitizeFilename(name string) string {
	out := make([]rune, 0, len(name))
	for _, r := range name {
		switch {
		case r == '/', r == '\\', r == ':', r == '*', r == '?', r == '"', r == '<', r == '>', r == '|':
			out = append(out, '_')
		case r < 0x20 || r == 0x7f: // control chars, incl. NUL
			continue
		default:
			out = append(out, r)
		}
	}
	s := strings.TrimRight(strings.Trim(string(out), " "), ". ")
	if s == "" || s == "." || s == ".." {
		return "download.bin"
	}
	return s
}

func sanitize(name string) string { return SanitizeFilename(name) }
