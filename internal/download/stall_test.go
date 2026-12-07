package download

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ButterFuture/GoQuark/internal/client"
)

// A CDN link that went stale is throttled to a crawl by the edge. The manager
// must cancel the attempt once the speed stays under the threshold for the
// hold period, re-resolve a fresh link and resume from the part map — instead
// of crawling on the old link for hours.
func TestStaleLinkAutoRefresh(t *testing.T) {
	oldThr, oldHold, oldGrace := stallThreshold, stallHold, stallGrace
	stallThreshold = 3 << 20
	stallHold = 300 * time.Millisecond
	stallGrace = 50 * time.Millisecond
	t.Cleanup(func() { stallThreshold, stallHold, stallGrace = oldThr, oldHold, oldGrace })

	m := newTestManager(t)
	resolves := 0
	m.ResolveURL = func(string) (string, int64, error) {
		resolves++
		return fmt.Sprintf("https://cdn.example/link%d", resolves), 100, nil
	}
	var attempts []string
	m.fetch = func(ctx context.Context, _ *client.Client, url string, _ string, opt Options) error {
		attempts = append(attempts, url)
		if strings.HasSuffix(url, "link1") {
			// Stale link: crawl at 1 MiB/s until the attempt is cancelled.
			tick := time.NewTicker(40 * time.Millisecond)
			defer tick.Stop()
			for {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-tick.C:
					opt.OnProgress(10, 100, 1<<20)
				}
			}
		}
		// Fresh link: completes immediately.
		opt.OnProgress(100, 100, 50<<20)
		return nil
	}

	task, err := m.EnqueueEx(EnqueueOpts{Name: "a.bin", Dest: filepath.Join(t.TempDir(), "a.bin"), FID: "x"})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if st := statusOf(m, task.ID); st == "done" || st == "error" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if st := statusOf(m, task.ID); st != "done" {
		t.Fatalf("status = %q, want done", st)
	}
	if len(attempts) != 2 || !strings.HasSuffix(attempts[0], "link1") || !strings.HasSuffix(attempts[1], "link2") {
		t.Fatalf("attempts = %v, want [link1 link2]", attempts)
	}
	if resolves < 2 {
		t.Fatalf("resolves = %d, want >= 2", resolves)
	}
}

// A link that stays slow through every auto-refresh must surface a clear
// error instead of looping forever.
func TestStaleLinkRefreshIsBounded(t *testing.T) {
	oldThr, oldHold, oldGrace, oldMax := stallThreshold, stallHold, stallGrace, maxStallFixes
	stallThreshold = 3 << 20
	stallHold = 100 * time.Millisecond
	stallGrace = 20 * time.Millisecond
	maxStallFixes = 2
	t.Cleanup(func() { stallThreshold, stallHold, stallGrace, maxStallFixes = oldThr, oldHold, oldGrace, oldMax })

	m := newTestManager(t)
	n := 0
	m.ResolveURL = func(string) (string, int64, error) {
		n++
		return fmt.Sprintf("https://cdn.example/link%d", n), 100, nil
	}
	fetchCalls := 0
	m.fetch = func(ctx context.Context, _ *client.Client, _ string, _ string, opt Options) error {
		fetchCalls++
		tick := time.NewTicker(30 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-tick.C:
				opt.OnProgress(10, 100, 1<<20) // always slow
			}
		}
	}

	task, err := m.EnqueueEx(EnqueueOpts{Name: "a.bin", Dest: filepath.Join(t.TempDir(), "a.bin"), FID: "x"})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if st := statusOf(m, task.ID); st == "done" || st == "error" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if st := statusOf(m, task.ID); st != "error" {
		t.Fatalf("status = %q, want error", st)
	}
	// 1 initial attempt + maxStallFixes refreshes; the failure-retry is skipped
	// once the refreshes are exhausted.
	if fetchCalls != maxStallFixes+1 {
		t.Fatalf("fetch calls = %d, want %d", fetchCalls, maxStallFixes+1)
	}
}