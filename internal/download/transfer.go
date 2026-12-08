package download

import (
	"context"
	"errors"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ButterFuture/GoQuark/internal/client"
)

// Retry and stall settings of a download that can get a new link
// (Options.Resolve). Variables so tests can shorten them.
var (
	// retryDelay is the pause between two attempts.
	retryDelay = 400 * time.Millisecond
	// stallIdle: an attempt that has delivered nothing for this long is
	// given up and made again. Speed is not judged, only silence: a slow
	// line that keeps delivering is left alone.
	stallIdle = 30 * time.Second
	// stallHeader is the same for the wait between sending the request and
	// the response headers.
	stallHeader = 60 * time.Second
	stallTick   = 5 * time.Second
	// Stalls closer together than stallEpisode count once: when a
	// connection dies, every worker on it stalls in the same moment.
	stallEpisode = 10 * time.Second
	// forcedGap is the least time between two refreshes that stalls ask for.
	forcedGap = 60 * time.Second
)

const (
	partAttempts     = 3  // per part on one link
	partAttemptCap   = 12 // per part in all, whatever the link does
	singleAttemptCap = 6
	stallsToRefresh  = 3 // stalls in a row, no part finished in between
	maxForced        = 3 // refreshes after stalls, per download
	maxDenied        = 5 // refreshes after a 403, per download
)

// errRemoteChanged: the link now serves another object than the one the
// download started on. Another attempt cannot help.
var errRemoteChanged = errors.New("remote file changed during download")

type statusError struct {
	code int
	msg  string
}

func (e *statusError) Error() string { return e.msg }

func isStatus(err error, code int) bool {
	var se *statusError
	return errors.As(err, &se) && se.code == code
}

// transfer is one File call: where its requests go and what it has been
// through so far.
type transfer struct {
	hc      *http.Client
	cookie  string
	src     *linkSource
	managed bool   // Options.Resolve is set
	retire  func() // moves later requests to a new connection; may be nil
	logf    func(string, ...any)

	objTotal int64  // size of the whole object, 0 if unknown
	etag     string // its ETag, "" if unknown

	// stallMu makes stalled workers take their turn: the one that sets a
	// refresh off finishes it before the others look at the link again.
	stallMu    sync.Mutex
	mu         sync.Mutex
	stalls     int // in a row
	lastStall  time.Time
	forced     int
	lastForced time.Time
	denied     int
}

func newTransfer(ctx context.Context, hc *http.Client, link, cookie string, opt Options) *transfer {
	logf := opt.Logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &transfer{
		hc: hc, cookie: cookie, logf: logf, managed: opt.Resolve != nil,
		src: newLinkSource(ctx, link, opt.Resolve, logf),
	}
}

// part fetches one part, retrying as the download's settings allow.
func (t *transfer) part(ctx context.Context, f *os.File, start, end int64, done *atomic.Int64) error {
	limit := 2 // without Resolve: the two immediate attempts there always were
	if t.managed {
		limit = partAttempts
	}
	onByte := func(n int64) { done.Add(n) }
	attempts, tried, last := 0, 0, ""
	for {
		link := t.src.get(ctx)
		if link != last {
			// A new link has not failed yet.
			attempts, last = 0, link
		}
		w := t.watch(ctx)
		n, err := t.fetchPartBuffered(w, link, f, start, end, onByte)
		stalled := w.end()
		if err == nil {
			t.partDone()
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		done.Add(-n)
		if errors.Is(err, errRemoteChanged) {
			return err
		}
		tried++
		relinked := false
		switch {
		case stalled:
			err = kinded(errStalled, "part %d-%d stalled: no data for %s", start, end, stallIdle)
			relinked = t.stalled(ctx, link)
		case isStatus(err, http.StatusForbidden) && t.takeDenied():
			// The link is refused, usually because it expired. A new one
			// does not cost this part an attempt.
			relinked = t.src.forceRefresh(ctx, link, false)
		}
		if !relinked {
			attempts++
		}
		if attempts >= limit || tried >= partAttemptCap {
			return err
		}
		if t.managed {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(retryDelay):
			}
		}
	}
}

func (t *transfer) partDone() {
	t.mu.Lock()
	t.stalls = 0
	t.mu.Unlock()
}

func (t *transfer) takeDenied() bool {
	if !t.managed {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.denied >= maxDenied {
		return false
	}
	t.denied++
	return true
}

// stalled records a stalled attempt. After stallsToRefresh of them in a row
// the download moves to a new link on a new connection, a bounded number of
// times; it reports whether the link changed. Past that bound a stall is an
// ordinary failed attempt.
func (t *transfer) stalled(ctx context.Context, link string) bool {
	t.stallMu.Lock()
	defer t.stallMu.Unlock()
	now := time.Now()
	t.mu.Lock()
	if !t.lastStall.IsZero() && now.Sub(t.lastStall) < stallEpisode {
		t.mu.Unlock()
		// The same stall, seen by another worker: it shares the outcome.
		return t.src.current() != link
	}
	t.lastStall = now
	t.stalls++
	n := t.stalls
	refresh := n >= stallsToRefresh && t.forced < maxForced &&
		(t.lastForced.IsZero() || now.Sub(t.lastForced) >= forcedGap)
	if refresh {
		t.stalls = 0
		t.forced++
		t.lastForced = now
	}
	t.mu.Unlock()
	t.logf("download: stalled, no data for %s (%d in a row), link age %s", stallIdle, n, t.src.age().Round(time.Second))
	if !refresh {
		return false
	}
	if t.retire != nil {
		t.retire()
	}
	return t.src.forceRefresh(ctx, link, false)
}

// attemptWatch gives up on one request that has stopped delivering. Its
// clock starts when the request holds a transfer slot (or, on a transport
// without slots, when the headers arrive), so queueing behind other files is
// not mistaken for a stall.
type attemptWatch struct {
	ctx     context.Context
	parent  context.Context
	cancel  context.CancelFunc
	last    atomic.Int64 // unix nanoseconds of the last sign of life; 0: not started
	header  atomic.Bool
	gaveUp  atomic.Bool
	stopped chan struct{}
}

func (t *transfer) watch(parent context.Context) *attemptWatch {
	w := &attemptWatch{ctx: parent, parent: parent}
	if !t.managed {
		return w
	}
	ctx, cancel := context.WithCancel(parent)
	w.ctx, w.cancel, w.stopped = client.WithSlotNotify(ctx, w.touch), cancel, make(chan struct{})
	tick, idle, header := time.NewTicker(stallTick), stallIdle, stallHeader
	go func() {
		defer tick.Stop()
		for {
			select {
			case <-w.stopped:
				return
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			last := w.last.Load()
			if last == 0 {
				continue
			}
			limit := header
			if w.header.Load() {
				limit = idle
			}
			if time.Since(time.Unix(0, last)) > limit {
				w.gaveUp.Store(true)
				cancel()
				return
			}
		}
	}()
	return w
}

func (w *attemptWatch) touch() {
	if w.cancel != nil {
		w.last.Store(time.Now().UnixNano())
	}
}

// headers marks the arrival of the response headers.
func (w *attemptWatch) headers() {
	w.header.Store(true)
	w.touch()
}

// end stops the watch and reports whether it gave the attempt up. A paused
// or cancelled download is not a stall.
func (w *attemptWatch) end() bool {
	if w.cancel == nil {
		return false
	}
	close(w.stopped)
	w.cancel()
	return w.gaveUp.Load() && w.parent.Err() == nil
}
