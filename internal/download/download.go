package download

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ButterFuture/GoQuark/internal/client"
	"github.com/ButterFuture/GoQuark/internal/device"
)

// Options for multi-part download.
type Options struct {
	PartSize    int
	Concurrency int
	Limit       int64 // 0 = full file
	Resume      bool  // keep existing file + skip completed parts
	OnProgress  func(done, total int64, speed float64)
	// Resolve returns a new link to the same file. With it a download
	// replaces its link before the link expires, when the CDN refuses it and
	// when the transfer stalls, and gives up on a request that stops
	// delivering. nil leaves the download on the link it was given.
	Resolve func(ctx context.Context) (string, error)
	// Logf, if set, receives one line per link refresh and per stall.
	Logf func(format string, args ...any)
}

// Small-file threshold: below this, use single GET (no Range multipart).
// Official client: partition when size >= 8 MiB; we also use single stream for tiny CDN objects.
const partitionMin = 8 << 20 // 8 MiB, inclusive

// File downloads url into dest using official-like multipart strategy.
func File(ctx context.Context, c *client.Client, dlURL, dest string, opt Options) error {
	dlURL = strings.TrimSpace(dlURL)
	if dlURL == "" {
		return fmt.Errorf("empty download url")
	}
	cfg := c.Config()
	if opt.PartSize <= 0 {
		opt.PartSize = cfg.PartSize
		if opt.PartSize <= 0 {
			opt.PartSize = 4 << 20 // official default
		}
	}
	t := newTransfer(ctx, c.DownloadHTTP(), dlURL, cfg.CookieHeader(), opt)
	t.retire = c.RetireDownloadConns

	link := t.src.get(ctx)
	total, supportsRange, etag, err := probeSize(ctx, t.hc, link, t.cookie)
	if err != nil && ctx.Err() == nil && t.src.forceRefresh(ctx, link, false) {
		// The link the task was queued with may be dead; without a size the
		// whole file would go down one stream.
		total, supportsRange, etag, err = probeSize(ctx, t.hc, t.src.get(ctx), t.cookie)
	}
	if err != nil {
		return t.single(ctx, dest, 0, opt)
	}
	t.objTotal, t.etag = total, etag
	target := total
	if opt.Limit > 0 && opt.Limit < total {
		target = opt.Limit
	}
	if opt.Resume {
		if _, err := os.Stat(partMapPath(dest)); err == nil {
			// Older builds partitioned 4–8 MiB files too. Their full-size
			// sparse destination is not a completed single-stream download.
			if supportsRange && target > 0 {
				opt.Concurrency = c.DownloadConcurrency(ctx, opt.Concurrency)
				return t.multipart(ctx, dest, target, opt)
			}
			opt.Resume = false
		}
	}

	// Official SUPPORT_PARTITION at >= 8 MiB; keep single stream for smaller.
	if target > 0 && target < partitionMin {
		return t.single(ctx, dest, target, opt)
	}
	if !supportsRange || target <= 0 {
		return t.single(ctx, dest, target, opt)
	}

	opt.Concurrency = c.DownloadConcurrency(ctx, opt.Concurrency)
	return t.multipart(ctx, dest, target, opt)
}

func downloadSingle(ctx context.Context, hc *http.Client, dlURL, cookie, dest string, expected int64, opt Options) error {
	return newTransfer(ctx, hc, dlURL, cookie, opt).single(ctx, dest, expected, opt)
}

func (t *transfer) single(ctx context.Context, dest string, expected int64, opt Options) error {
	if opt.Resume && expected > 0 {
		if fi, err := os.Stat(dest); err == nil && fi.Size() == expected {
			if opt.OnProgress != nil {
				opt.OnProgress(expected, expected, 0)
			}
			return nil
		}
	}

	// Three attempts on a link; a new link starts the count again, within
	// singleAttemptCap in all.
	attempts, tried, last := 0, 0, ""
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		link := t.src.get(ctx)
		if link != last {
			attempts, last = 0, link
		}
		w := t.watch(ctx)
		err := t.singleOnce(w, link, dest, expected, opt)
		stalled := w.end()
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		tried++
		if stalled {
			err = kinded(errStalled, "download stalled: no data for %s", stallIdle)
			t.logf("download: single stream stalled, link age %s", t.src.age().Round(time.Second))
		}
		if !(isStatus(err, http.StatusForbidden) && t.takeDenied() && t.src.forceRefresh(ctx, link, false)) {
			attempts++
		}
		if attempts >= 3 || tried >= singleAttemptCap {
			return err
		}
		delay := retryDelay
		if !t.managed {
			delay = time.Duration(attempts) * 300 * time.Millisecond
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
}

func singleAttempt(ctx context.Context, hc *http.Client, dlURL, cookie, dest string, expected int64, opt Options) error {
	t := newTransfer(ctx, hc, dlURL, cookie, opt)
	w := t.watch(ctx)
	defer w.end()
	return t.singleOnce(w, dlURL, dest, expected, opt)
}

func (t *transfer) singleOnce(w *attemptWatch, dlURL, dest string, expected int64, opt Options) error {
	ctx, hc, cookie := w.ctx, t.hc, t.cookie
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, dlURL, nil)
	if err != nil {
		return err
	}
	setCDN(req, cookie)
	var resumeFrom int64
	if opt.Resume && expected > 0 {
		if fi, e := os.Stat(dest); e == nil && fi.Size() > 0 && fi.Size() < expected {
			resumeFrom = fi.Size()
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", resumeFrom))
		}
	}

	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("download: %w", err)
	}
	defer resp.Body.Close()
	w.headers()
	if resp.StatusCode != 200 && resp.StatusCode != 206 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		return &statusError{resp.StatusCode, fmt.Sprintf("status %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))}
	}
	if resumeFrom > 0 && resp.StatusCode == http.StatusOK {
		// A server may ignore Range. Restart instead of appending a full file.
		resumeFrom = 0
	}
	if resp.StatusCode == http.StatusPartialContent {
		start, _, ok := parseContentRange(resp.Header.Get("Content-Range"))
		if !ok || start != resumeFrom {
			return kinded(errMismatch, "unexpected Content-Range %q for offset %d", resp.Header.Get("Content-Range"), resumeFrom)
		}
	}

	flags := os.O_CREATE | os.O_RDWR
	if resumeFrom == 0 {
		flags |= os.O_TRUNC
	}
	f, err := os.OpenFile(dest, flags, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	if resumeFrom > 0 {
		if _, err := f.Seek(resumeFrom, io.SeekStart); err != nil {
			return err
		}
	}

	total := expected
	if total <= 0 {
		if cl := resp.ContentLength; cl > 0 {
			if resp.StatusCode == 206 && resumeFrom > 0 {
				total = resumeFrom + cl
			} else {
				total = cl
			}
		}
	}

	var done atomic.Int64
	done.Store(resumeFrom)
	prog := newSpeedReporter(opt.OnProgress, max64(total, 1), &done)
	defer prog.Stop()

	buf := make([]byte, 256<<10)
	var reader io.Reader = resp.Body
	if opt.Limit > 0 {
		reader = io.LimitReader(reader, max64(0, opt.Limit-resumeFrom))
	}
	start := time.Now()
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		n, rerr := reader.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				return werr
			}
			done.Add(int64(n))
			w.touch()
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return fmt.Errorf("read body: %w", rerr)
		}
	}

	got := done.Load()
	if total > 0 && got != total {
		if got == 0 {
			return fmt.Errorf("empty body")
		}
		if expected > 0 && got < expected {
			return kinded(errIncomplete, "incomplete: %d/%d in %s", got, expected, time.Since(start).Round(time.Millisecond))
		}
		if expected > 0 && got > expected {
			return kinded(errMismatch, "unexpected size: %d/%d", got, expected)
		}
	}
	if opt.OnProgress != nil {
		opt.OnProgress(got, max64(total, got), 0)
	}
	_ = os.Remove(partMapPath(dest))
	return nil
}

func downloadMultipart(ctx context.Context, hc *http.Client, dlURL, cookie, dest string, target int64, opt Options) error {
	return newTransfer(ctx, hc, dlURL, cookie, opt).multipart(ctx, dest, target, opt)
}

func (t *transfer) multipart(ctx context.Context, dest string, target int64, opt Options) error {
	hc, cookie := t.hc, t.cookie
	flags := os.O_CREATE | os.O_RDWR
	if !opt.Resume {
		flags |= os.O_TRUNC
	}
	f, err := os.OpenFile(dest, flags, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := f.Truncate(target); err != nil {
		return err
	}

	pmap := loadPartMap(dest, opt.PartSize, target)
	if !opt.Resume {
		pmap = newPartMap(opt.PartSize, target)
		_ = savePartMap(dest, pmap)
	}

	// Official-like connection warm: keep TLS pool hot before partition workers start.
	// unet uses disableSocketGroupLimits + connection reuse; warm reduces first-part gap.
	warmN := min(opt.Concurrency, 8)
	if target > 64<<20 {
		warmN = min(opt.Concurrency, 12)
	}
	warm(ctx, hc, t.src.get(ctx), cookie, warmN)

	type job struct{ start, end int64 }
	// Buffered job queue: fixed workers pull continuously → no idle gap between parts.
	// Queue depth > concurrency so a finishing worker always has the next part ready.
	jobs := make(chan job, opt.Concurrency*4)
	// The dispatcher parks on "jobs <-" once the queue is full. Any worker may
	// bail out on an error, and if the last one does, nothing drains the queue
	// again: without a second way out the dispatcher stays parked for the life
	// of the process. quit is closed on every exit path from this function.
	quit := make(chan struct{})
	defer close(quit)
	go func() {
		defer close(jobs)
		for off := int64(0); off < target; {
			end := off + int64(opt.PartSize) - 1
			if end >= target {
				end = target - 1
			}
			if !pmap.done(off) {
				select {
				case <-ctx.Done():
					return
				case <-quit:
					return
				case jobs <- job{off, end}:
				}
			}
			off = end + 1
		}
	}()

	var done atomic.Int64
	done.Store(pmap.completedBytes())
	prog := newSpeedReporter(opt.OnProgress, target, &done)
	defer prog.Stop()

	// Async partmap flush: workers only mark memory; disk write is debounced.
	// Syncing .gqparts on every part was a major inter-thread idle source.
	var pmu sync.Mutex
	dirty := false
	flushStop := make(chan struct{})
	var flushWG sync.WaitGroup
	flushWG.Add(1)
	go func() {
		defer flushWG.Done()
		t := time.NewTicker(400 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-flushStop:
				pmu.Lock()
				if dirty {
					_ = savePartMap(dest, pmap)
					dirty = false
				}
				pmu.Unlock()
				return
			case <-t.C:
				pmu.Lock()
				if dirty {
					_ = savePartMap(dest, pmap)
					dirty = false
				}
				pmu.Unlock()
			}
		}
	}()

	errCh := make(chan error, 1)
	var wg sync.WaitGroup
	workers := opt.Concurrency
	if workers < 1 {
		workers = 1
	}
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				if ctx.Err() != nil {
					return
				}
				// Official opt path: fully buffer part on network, release conn to pool,
				// then WriteAt — minimizes connection idle time between parts.
				err := t.part(ctx, f, j.start, j.end, &done)
				if err != nil {
					if ctx.Err() != nil {
						return
					}
					select {
					case errCh <- err:
					default:
					}
					return
				}
				pmu.Lock()
				pmap.mark(j.start)
				dirty = true
				pmu.Unlock()
			}
		}()
	}
	wg.Wait()

	// Workers also stop on pause, cancel or a failed part, and the manager
	// reads done >= total as finished (finalizing, and a paused task at 100%
	// is healed to done). So report 100% only when every part is in; any
	// other exit reports what the part map holds, which is what a resume keeps.
	var runErr error
	select {
	case runErr = <-errCh:
	default:
	}
	have := pmap.completedBytes()
	complete := runErr == nil && ctx.Err() == nil && have >= target
	if opt.OnProgress != nil {
		if complete {
			// Bytes are in; tell UI we are finalizing BEFORE waiting on partmap
			// flush / file close — those can stall for seconds on shared disks
			// (vmhgfs) after a multi-GB WriteAt burst.
			done.Store(target)
			opt.OnProgress(target, target, 0)
		} else {
			done.Store(have)
			opt.OnProgress(have, target, 0)
		}
	}

	close(flushStop)
	// don't block forever on flush; give it a short window then continue
	doneFlush := make(chan struct{})
	go func() {
		flushWG.Wait()
		close(doneFlush)
	}()
	select {
	case <-doneFlush:
	case <-time.After(2 * time.Second):
		// abandon waiting; final save may still finish in background
	}

	if ctx.Err() != nil {
		return ctx.Err()
	}
	if runErr != nil {
		return runErr
	}
	if !complete {
		return kinded(errIncomplete, "incomplete: %d/%d", have, target)
	}
	// partmap cleanup is best-effort; manager also removes async
	go func() { _ = os.Remove(partMapPath(dest)) }()
	// f.Close() via defer may still take time (page cache writeback) —
	// UI already shows finalizing spinner until File() returns.
	return nil
}

// --- speed reporter: sliding window + dual EMA (display-stable) ---

type speedSample struct {
	at    time.Time
	bytes int64
}

type speedReporter struct {
	stop chan struct{}
	wg   sync.WaitGroup
}

func newSpeedReporter(cb func(done, total int64, speed float64), total int64, done *atomic.Int64) *speedReporter {
	r := &speedReporter{stop: make(chan struct{})}
	if cb == nil {
		return r
	}
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		// Sample often; report a blend of:
		//  1) sliding-window average over ~2.5s (main, IDM-like smoothness)
		//  2) dual EMA (fast + slow) as secondary damping
		// This kills the 4/8/16/32 stair-step look from part-aligned bursts.
		t := time.NewTicker(100 * time.Millisecond)
		defer t.Stop()

		const window = 2500 * time.Millisecond
		const maxSamples = 40 // ~4s at 100ms
		samples := make([]speedSample, 0, maxSamples)
		var emaFast, emaSlow float64
		const aFast, aSlow = 0.28, 0.08
		var lastShown float64
		const maxStep = 0.18 // max relative change per sample (rate-limit UI jumps)

		push := func(now time.Time, b int64) {
			samples = append(samples, speedSample{at: now, bytes: b})
			// drop old
			cut := 0
			for cut < len(samples) && now.Sub(samples[cut].at) > window {
				cut++
			}
			if cut > 0 {
				samples = samples[cut:]
			}
			if len(samples) > maxSamples {
				samples = samples[len(samples)-maxSamples:]
			}
		}

		windowRate := func() float64 {
			if len(samples) < 2 {
				return 0
			}
			first, last := samples[0], samples[len(samples)-1]
			dt := last.at.Sub(first.at).Seconds()
			if dt < 0.15 {
				return 0
			}
			db := float64(last.bytes - first.bytes)
			if db < 0 {
				return 0
			}
			return db / dt
		}

		now := time.Now()
		b0 := done.Load()
		push(now, b0)
		cb(b0, total, 0)

		for {
			select {
			case <-r.stop:
				return
			case now := <-t.C:
				b := done.Load()
				push(now, b)
				win := windowRate()

				// dual EMA on window rate (more stable than pure inst)
				if win > 0 || emaFast > 0 {
					if emaFast <= 0 {
						emaFast, emaSlow = win, win
					} else {
						emaFast = aFast*win + (1-aFast)*emaFast
						emaSlow = aSlow*win + (1-aSlow)*emaSlow
					}
				}
				// blend: mostly slow EMA, some window for responsiveness
				shown := 0.65*emaSlow + 0.25*emaFast + 0.10*win
				if shown < 0 {
					shown = 0
				}
				// rate-limit displayed jumps so UI doesn't thrash
				if lastShown > 1 {
					hi := lastShown * (1 + maxStep)
					lo := lastShown * (1 - maxStep)
					if shown > hi {
						shown = hi
					} else if shown < lo && shown > 0 {
						shown = lo
					}
				}
				// if truly idle for whole window, decay toward 0
				if win == 0 && len(samples) >= 2 {
					first, last := samples[0], samples[len(samples)-1]
					if last.bytes == first.bytes && last.at.Sub(first.at) >= window {
						shown *= 0.5
						if shown < 1024 {
							shown = 0
						}
						emaFast *= 0.5
						emaSlow *= 0.5
					}
				}
				lastShown = shown
				cb(b, total, shown)
			}
		}
	}()
	return r
}

func (r *speedReporter) Stop() {
	if r == nil || r.stop == nil {
		return
	}
	select {
	case <-r.stop:
	default:
		close(r.stop)
	}
	r.wg.Wait()
}

// --- part map ---

// partMap records which parts of a multi-part download already reached disk.
// Done is written by the part workers while the dispatcher and the periodic
// flush read it, so every access goes through mu. A plain Mutex is enough at
// this traffic and it keeps the rule easy to hold: no method here calls
// another, so none can deadlock on a lock it already owns.
type partMap struct {
	PartSize int             `json:"part_size"`
	Total    int64           `json:"total"`
	Done     map[string]bool `json:"done"`

	mu sync.Mutex
}

func newPartMap(partSize int, total int64) *partMap {
	return &partMap{PartSize: partSize, Total: total, Done: map[string]bool{}}
}

func partMapPath(dest string) string {
	return dest + ".gqparts"
}

func loadPartMap(dest string, partSize int, total int64) *partMap {
	b, err := os.ReadFile(partMapPath(dest))
	if err != nil {
		return newPartMap(partSize, total)
	}
	var p partMap
	if json.Unmarshal(b, &p) != nil || p.Done == nil || p.Total != total || p.PartSize != partSize {
		return newPartMap(partSize, total)
	}
	return &p
}

func savePartMap(dest string, p *partMap) error {
	b, err := p.encode()
	if err != nil {
		return err
	}
	return os.WriteFile(partMapPath(dest), b, 0o600)
}

// encode marshals the map with mu held. Encoding in place, rather than from a
// copy, is what stops the encoder from ranging over Done while a worker marks
// a part: that is a hard runtime fault, not a stale read. wire carries the
// same JSON shape without the mutex.
func (p *partMap) encode() ([]byte, error) {
	type wire struct {
		PartSize int             `json:"part_size"`
		Total    int64           `json:"total"`
		Done     map[string]bool `json:"done"`
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return json.Marshal(wire{PartSize: p.PartSize, Total: p.Total, Done: p.Done})
}

// partKey names a part by its starting offset. Same text as before, so part
// files written by older builds still load.
func partKey(start int64) string {
	return strconv.FormatInt(start, 10)
}

func (p *partMap) done(start int64) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.Done[partKey(start)]
}

func (p *partMap) mark(start int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.Done[partKey(start)] = true
}

func (p *partMap) completedBytes() int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	var n int64
	for off := int64(0); off < p.Total; {
		end := off + int64(p.PartSize) - 1
		if end >= p.Total {
			end = p.Total - 1
		}
		if p.Done[partKey(off)] {
			n += end - off + 1
		}
		off = end + 1
	}
	return n
}

func warm(ctx context.Context, hc *http.Client, dlURL, cookie string, n int) {
	if n <= 0 {
		return
	}
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, dlURL, nil)
			setCDN(req, cookie)
			req.Header.Set("Range", "bytes=0-0")
			resp, err := hc.Do(req)
			if err == nil {
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 8))
				resp.Body.Close()
			}
		}()
	}
	wg.Wait()
}

// setCDN uses the session UA explicitly, including probes and retries.
func setCDN(req *http.Request, cookie string) {
	req.Header.Set("User-Agent", device.SessionUA)
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	// Keep CDN headers lean; Origin/Referer belong to the API requests.
	req.Header.Set("Cache-Control", "no-store, no-cache, must-revalidate, proxy-revalidate, max-age=0")
	req.Header.Set("Accept", "*/*")
	req.Header.Set("Accept-Encoding", "identity")
}

func parseContentRange(cr string) (start, total int64, ok bool) {
	var end int64
	if _, err := fmt.Sscanf(cr, "bytes %d-%d/%d", &start, &end, &total); err != nil {
		return 0, 0, false
	}
	return start, total, start >= 0 && end >= start && total > end
}

// probeSize reports the size, whether ranges work, and the object's ETag when
// the first answer carries one.
func probeSize(ctx context.Context, hc *http.Client, dlURL, cookie string) (int64, bool, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, dlURL, nil)
	if err != nil {
		return 0, false, "", err
	}
	setCDN(req, cookie)
	req.Header.Set("Range", "bytes=0-0")
	resp, err := hc.Do(req)
	if err != nil {
		return 0, false, "", fmt.Errorf("probe: %w", err)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64))
	resp.Body.Close()

	if resp.StatusCode == 206 {
		if n, ok := parseContentRangeTotal(resp.Header.Get("Content-Range")); ok {
			return n, true, resp.Header.Get("ETag"), nil
		}
	}
	if resp.StatusCode == 200 && resp.ContentLength > 0 {
		return resp.ContentLength, false, resp.Header.Get("ETag"), nil
	}
	if resp.StatusCode >= 400 {
		// The length of an error page is not the size of the file.
		return 0, false, "", &statusError{resp.StatusCode, fmt.Sprintf("probe: status %d", resp.StatusCode)}
	}

	req2, err := http.NewRequestWithContext(ctx, http.MethodHead, dlURL, nil)
	if err == nil {
		setCDN(req2, cookie)
		if resp2, err2 := hc.Do(req2); err2 == nil {
			cl := resp2.ContentLength
			resp2.Body.Close()
			if cl > 0 && resp2.StatusCode == http.StatusOK {
				return cl, false, "", nil
			}
		}
	}

	req3, err := http.NewRequestWithContext(ctx, http.MethodGet, dlURL, nil)
	if err != nil {
		return 0, false, "", err
	}
	setCDN(req3, cookie)
	resp3, err := hc.Do(req3)
	if err != nil {
		return 0, false, "", fmt.Errorf("probe get: %w", err)
	}
	cl := resp3.ContentLength
	_, _ = io.Copy(io.Discard, io.LimitReader(resp3.Body, 1))
	resp3.Body.Close()
	if cl > 0 && resp3.StatusCode == http.StatusOK {
		return cl, false, "", nil
	}
	return 0, false, "", fmt.Errorf("cannot determine size (status %d)", resp.StatusCode)
}

func parseContentRangeTotal(cr string) (int64, bool) {
	if cr == "" {
		return 0, false
	}
	i := strings.LastIndex(cr, "/")
	if i < 0 || i+1 >= len(cr) {
		return 0, false
	}
	n, err := strconv.ParseInt(strings.TrimSpace(cr[i+1:]), 10, 64)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// fetchPartBuffered matches the opt demo / official-like path:
//  1. ReadFull entire Range part into memory (conn returns to idle pool ASAP)
//  2. single WriteAt to disk
//
// Progress is reported as bytes arrive from the network so UI speed is continuous.
// The answer has to be the range that was asked for, of the object the
// download started on; anything else would put the wrong bytes in the file.
func (t *transfer) fetchPartBuffered(w *attemptWatch, dlURL string, f *os.File, start, end int64, onByte func(int64)) (int64, error) {
	ctx := w.ctx
	want := end - start + 1
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, dlURL, nil)
	if err != nil {
		return 0, err
	}
	setCDN(req, t.cookie)
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
	resp, err := t.hc.Do(req)
	if err != nil {
		return 0, fmt.Errorf("part %d-%d: %w", start, end, err)
	}
	defer resp.Body.Close()
	w.headers()
	if resp.StatusCode != 200 && resp.StatusCode != 206 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
		return 0, &statusError{resp.StatusCode, fmt.Sprintf("part %d-%d status %d %s", start, end, resp.StatusCode, string(b))}
	}
	if resp.StatusCode == http.StatusOK && start != 0 {
		return 0, fmt.Errorf("part %d-%d: server ignored the range", start, end)
	}
	if cr := resp.Header.Get("Content-Range"); resp.StatusCode == http.StatusPartialContent && cr != "" {
		if got, total, ok := parseContentRange(cr); ok {
			if got != start {
				return 0, kinded(errMismatch, "part %d-%d: unexpected Content-Range %q", start, end, cr)
			}
			if t.objTotal > 0 && total != t.objTotal {
				return 0, fmt.Errorf("%w: size %d, was %d", errRemoteChanged, total, t.objTotal)
			}
		}
	}
	if tag := resp.Header.Get("ETag"); tag != "" && t.etag != "" && tag != t.etag {
		return 0, fmt.Errorf("%w: ETag differs", errRemoteChanged)
	}

	buf := make([]byte, want)
	var got int64
	// chunked ReadFull so we can report progress mid-part
	for got < want {
		if ctx.Err() != nil {
			return got, ctx.Err()
		}
		chunk := 256 << 10
		if rem := int(want - got); rem < chunk {
			chunk = rem
		}
		n, rerr := resp.Body.Read(buf[got : got+int64(chunk)])
		if n > 0 {
			got += int64(n)
			w.touch()
			if onByte != nil {
				onByte(int64(n))
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return got, fmt.Errorf("part %d-%d read: %w", start, end, rerr)
		}
	}
	if got != want {
		return got, kinded(errShortRead, "part %d-%d short read %d/%d", start, end, got, want)
	}
	if _, err := f.WriteAt(buf, start); err != nil {
		return got, err
	}
	return got, nil
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
