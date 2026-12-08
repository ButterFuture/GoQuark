package download

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ButterFuture/GoQuark/internal/client"
	"github.com/ButterFuture/GoQuark/internal/config"
)

// quickStalls shortens every wait of the refresh and stall logic.
func quickStalls(t *testing.T) {
	old := []time.Duration{retryDelay, stallIdle, stallHeader, stallTick, stallEpisode, forcedGap}
	retryDelay, stallIdle, stallHeader, stallTick = 5*time.Millisecond, 200*time.Millisecond, 400*time.Millisecond, 20*time.Millisecond
	stallEpisode, forcedGap = 0, 0
	t.Cleanup(func() {
		retryDelay, stallIdle, stallHeader, stallTick, stallEpisode, forcedGap = old[0], old[1], old[2], old[3], old[4], old[5]
	})
}

// cdn serves one object of size bytes under any path, with ranges. on, if
// set, sees every request first and returns true when it has answered it.
type cdn struct {
	*httptest.Server
	data []byte
	on   func(w http.ResponseWriter, r *http.Request, start, end int64) bool

	mu   sync.Mutex
	hits map[string]int // path -> requests for more than the first byte
}

func newCDN(t *testing.T, size int) *cdn {
	c := &cdn{data: make([]byte, size), hits: map[string]int{}}
	for i := range c.data {
		c.data[i] = byte(i / 1024)
	}
	c.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start, end := int64(0), int64(size-1)
		if rg := strings.TrimPrefix(r.Header.Get("Range"), "bytes="); rg != "" {
			a, b, _ := strings.Cut(rg, "-")
			start, _ = strconv.ParseInt(a, 10, 64)
			if b != "" {
				end, _ = strconv.ParseInt(b, 10, 64)
			}
		}
		if end > start {
			c.mu.Lock()
			c.hits[r.URL.Path]++
			c.mu.Unlock()
		}
		if c.on != nil && c.on(w, r, start, end) {
			return
		}
		c.serve(w, start, end)
	}))
	t.Cleanup(c.Close)
	return c
}

func (c *cdn) head(w http.ResponseWriter, start, end int64) {
	w.Header().Set("ETag", `"v1"`)
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(c.data)))
	w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
	w.WriteHeader(http.StatusPartialContent)
}

func (c *cdn) serve(w http.ResponseWriter, start, end int64) {
	c.head(w, start, end)
	_, _ = w.Write(c.data[start : end+1])
}

// hang sends the headers and then nothing, until the client goes away.
func (c *cdn) hang(w http.ResponseWriter, r *http.Request, start, end int64) {
	c.head(w, start, end)
	w.(http.Flusher).Flush()
	<-r.Context().Done()
}

func (c *cdn) count(path string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hits[path]
}

func (c *cdn) link(path string, expires time.Time) string {
	return fmt.Sprintf("%s%s?auth_key=%d-0-0-0123456789abcdef", c.URL, path, expires.Unix())
}

func (c *cdn) check(t *testing.T, dest string) {
	t.Helper()
	got, err := os.ReadFile(dest)
	if err != nil || !bytes.Equal(got, c.data) {
		t.Fatalf("downloaded file differs (len %d of %d): %v", len(got), len(c.data), err)
	}
}

// logs collects Options.Logf lines.
type logs struct {
	mu    sync.Mutex
	lines []string
}

func (l *logs) f(format string, a ...any) {
	l.mu.Lock()
	l.lines = append(l.lines, fmt.Sprintf(format, a...))
	l.mu.Unlock()
}

func (l *logs) has(sub string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range l.lines {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

const kib = 1 << 10

func TestLinkExpiry(t *testing.T) {
	for link, want := range map[string]int64{
		"https://h/p?auth_key=1796672828-123456-12345-0123456789abcdef0123456789abcdef&token=x": 1796672828,
		"https://h/p?Expires=1796672828&Signature=x":                                            1796672828,
		"https://h/p?auth_key=1796672828-0-0-x&Expires=1":                                       1796672828,
		"https://h/p?xauth_key=1796672828-0-0-x":                                                0,
		"https://h/p?auth_key=abc-0-0-x":                                                        0,
		"https://h/p":                                                                           0,
	} {
		got, ok := linkExpiry(link)
		if want == 0 && ok || want != 0 && got.Unix() != want {
			t.Errorf("%s: expiry %v %v, want %d", link, got, ok, want)
		}
	}
}

// A link that is already past its expiry is replaced before anything is asked
// of the CDN with it.
func TestExpiredLinkReplacedBeforeFirstRequest(t *testing.T) {
	quickStalls(t)
	srv := newCDN(t, 256*kib)
	var oldSeen, resolves atomic.Int32
	srv.on = func(w http.ResponseWriter, r *http.Request, _, _ int64) bool {
		if r.URL.Path == "/old" {
			oldSeen.Add(1)
			http.Error(w, "expired", http.StatusForbidden)
			return true
		}
		return false
	}
	dest := filepath.Join(t.TempDir(), "f")
	err := downloadMultipart(context.Background(), srv.Client(), srv.link("/old", time.Now().Add(-time.Minute)), "", dest, 256*kib, Options{
		PartSize: 64 * kib, Concurrency: 4,
		Resolve: func(context.Context) (string, error) {
			resolves.Add(1)
			return srv.link("/new", time.Now().Add(6*time.Hour)), nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if oldSeen.Load() != 0 || resolves.Load() != 1 {
		t.Fatalf("requests on the expired link = %d, resolves = %d; want 0 and 1", oldSeen.Load(), resolves.Load())
	}
	srv.check(t, dest)
}

// Twelve workers that meet the expiry together cost one resolve.
func TestExpiryCostsOneResolve(t *testing.T) {
	var resolves atomic.Int32
	fresh := fmt.Sprintf("https://h/new?auth_key=%d-0-0-x", time.Now().Add(6*time.Hour).Unix())
	s := newLinkSource(context.Background(), fmt.Sprintf("https://h/old?auth_key=%d-0-0-x", time.Now().Add(-time.Second).Unix()),
		func(context.Context) (string, error) {
			resolves.Add(1)
			time.Sleep(50 * time.Millisecond)
			return fresh, nil
		}, nil)
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got := s.get(context.Background()); got != fresh {
				t.Errorf("get = %s, want the new link", got)
			}
		}()
	}
	wg.Wait()
	if resolves.Load() != 1 {
		t.Fatalf("resolves = %d, want 1", resolves.Load())
	}
}

// Inside the margin the old link keeps being handed out while the new one is
// fetched; a resolve that fails is not repeated for every part.
func TestFailedRefreshBacksOff(t *testing.T) {
	var resolves atomic.Int32
	now := time.Now()
	old := fmt.Sprintf("https://h/old?auth_key=%d-0-0-x", now.Add(10*time.Minute).Unix())
	s := newLinkSource(context.Background(), old, func(context.Context) (string, error) {
		resolves.Add(1)
		return "", errors.New("api down")
	}, nil)
	var clock atomic.Int64
	s.now = func() time.Time { return now.Add(time.Duration(clock.Load())) }
	settle := func(want int32) {
		t.Helper()
		for range 200 {
			s.mu.Lock()
			idle := s.flight == nil
			s.mu.Unlock()
			if idle && resolves.Load() == want {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("resolves = %d, want %d", resolves.Load(), want)
	}
	for range 100 {
		if got := s.get(context.Background()); got != old {
			t.Fatalf("get = %s, want the old link", got)
		}
	}
	settle(1)
	for range 100 {
		s.get(context.Background())
	}
	settle(1)
	clock.Store(int64(linkBackoffMin + time.Second))
	s.get(context.Background())
	settle(2)
	clock.Store(int64(2*linkBackoffMin + 2*time.Second)) // the wait has doubled
	s.get(context.Background())
	settle(2)
}

// A freshly resolved link that looks expired means the clock here is wrong;
// it must not be resolved again for every part.
func TestSkewedClockDoesNotRefreshForEver(t *testing.T) {
	var resolves atomic.Int32
	stale := fmt.Sprintf("https://h/p?auth_key=%d-0-0-x", time.Now().Add(-time.Hour).Unix())
	s := newLinkSource(context.Background(), stale, func(context.Context) (string, error) {
		return fmt.Sprintf("%s&n=%d", stale, resolves.Add(1)), nil
	}, nil)
	for range 50 {
		s.get(context.Background())
	}
	if resolves.Load() != 1 {
		t.Fatalf("resolves = %d, want 1", resolves.Load())
	}
}

// Pausing while a refresh is under way does not wait for the API.
func TestPauseDuringRefreshReturnsAtOnce(t *testing.T) {
	base, stop := context.WithCancel(context.Background())
	defer stop()
	s := newLinkSource(base, fmt.Sprintf("https://h/p?auth_key=%d-0-0-x", time.Now().Add(-time.Second).Unix()),
		func(ctx context.Context) (string, error) { <-ctx.Done(); return "", ctx.Err() }, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	s.get(ctx)
	if d := time.Since(start); d > time.Second {
		t.Fatalf("get returned after %s", d)
	}
}

// A part whose response stops delivering is given up within the stall time
// and fetched again; the download completes.
func TestSilentPartIsRetried(t *testing.T) {
	quickStalls(t)
	srv := newCDN(t, 256*kib)
	var hung atomic.Bool
	srv.on = func(w http.ResponseWriter, r *http.Request, start, end int64) bool {
		if start == 64*kib && hung.CompareAndSwap(false, true) {
			srv.hang(w, r, start, end)
			return true
		}
		return false
	}
	var lg logs
	dest := filepath.Join(t.TempDir(), "f")
	began := time.Now()
	err := downloadMultipart(context.Background(), srv.Client(), srv.URL+"/f", "", dest, 256*kib, Options{
		PartSize: 64 * kib, Concurrency: 2, Logf: lg.f,
		Resolve: func(context.Context) (string, error) { return srv.URL + "/f2", nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Since(began); d > 3*time.Second {
		t.Fatalf("took %s; the silent part was not given up in time", d)
	}
	if !hung.Load() || !lg.has("stalled") {
		t.Fatalf("no stall seen (hung=%v, log=%v)", hung.Load(), lg.lines)
	}
	srv.check(t, dest)
}

// Three stalls in a row move the download to a new link on a new connection,
// once, and the part that stalled gets its attempts back.
func TestThreeStallsMoveToNewLink(t *testing.T) {
	quickStalls(t)
	srv := newCDN(t, 192*kib)
	srv.on = func(w http.ResponseWriter, r *http.Request, start, end int64) bool {
		if r.URL.Path == "/old" && end > start {
			srv.hang(w, r, start, end)
			return true
		}
		return false
	}
	var resolves, retired atomic.Int32
	dest := filepath.Join(t.TempDir(), "f")
	opt := Options{
		PartSize: 64 * kib, Concurrency: 1,
		Resolve: func(context.Context) (string, error) {
			resolves.Add(1)
			return srv.URL + "/new", nil
		},
	}
	tr := newTransfer(context.Background(), srv.Client(), srv.URL+"/old", "", opt)
	tr.retire = func() { retired.Add(1) }
	if err := tr.multipart(context.Background(), dest, 192*kib, opt); err != nil {
		t.Fatal(err)
	}
	if resolves.Load() != 1 || retired.Load() != 1 {
		t.Fatalf("resolves = %d, connections retired = %d; want 1 and 1", resolves.Load(), retired.Load())
	}
	if n := srv.count("/old"); n != stallsToRefresh {
		t.Fatalf("part requests on the old link = %d, want %d", n, stallsToRefresh)
	}
	srv.check(t, dest)
}

// Workers that stall together count as one stall, and all of them carry on
// with the new link instead of running out of attempts on the old one.
func TestWorkersStallingTogetherShareTheRefresh(t *testing.T) {
	quickStalls(t)
	stallEpisode = stallIdle / 2
	srv := newCDN(t, 512*kib)
	srv.on = func(w http.ResponseWriter, r *http.Request, start, end int64) bool {
		if r.URL.Path == "/old" && end > start {
			srv.hang(w, r, start, end)
			return true
		}
		return false
	}
	var resolves atomic.Int32
	dest := filepath.Join(t.TempDir(), "f")
	err := downloadMultipart(context.Background(), srv.Client(), srv.URL+"/old", "", dest, 512*kib, Options{
		PartSize: 64 * kib, Concurrency: 4,
		Resolve: func(context.Context) (string, error) {
			resolves.Add(1)
			return srv.URL + "/new", nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if resolves.Load() != 1 {
		t.Fatalf("resolves = %d, want 1", resolves.Load())
	}
	srv.check(t, dest)
}

// A link the CDN refuses is replaced, and the part goes out again.
func TestRefusedLinkIsReplaced(t *testing.T) {
	quickStalls(t)
	srv := newCDN(t, 256*kib)
	srv.on = func(w http.ResponseWriter, r *http.Request, start, end int64) bool {
		if r.URL.Path == "/old" && end > start {
			http.Error(w, "denied", http.StatusForbidden)
			return true
		}
		return false
	}
	var resolves atomic.Int32
	dest := filepath.Join(t.TempDir(), "f")
	err := downloadMultipart(context.Background(), srv.Client(), srv.URL+"/old", "", dest, 256*kib, Options{
		PartSize: 64 * kib, Concurrency: 1,
		Resolve: func(context.Context) (string, error) {
			resolves.Add(1)
			return srv.URL + "/new", nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if resolves.Load() != 1 || srv.count("/old") != 1 {
		t.Fatalf("resolves = %d, refused requests = %d; want 1 and 1", resolves.Load(), srv.count("/old"))
	}
	srv.check(t, dest)
}

// A task queued with a link the CDN no longer accepts gets a new one before
// its size is read; the error page's length is never taken for the file's.
func TestRefusedLinkAtStart(t *testing.T) {
	quickStalls(t)
	srv := newCDN(t, 64*kib)
	srv.on = func(w http.ResponseWriter, r *http.Request, _, _ int64) bool {
		if r.URL.Path == "/old" {
			http.Error(w, "denied", http.StatusForbidden)
			return true
		}
		return false
	}
	var resolves atomic.Int32
	dest := filepath.Join(t.TempDir(), "f")
	c := client.New(&config.Config{})
	defer c.DownloadHTTP().CloseIdleConnections()
	err := File(context.Background(), c, srv.URL+"/old", dest, Options{
		Resolve: func(context.Context) (string, error) {
			resolves.Add(1)
			return srv.URL + "/new", nil
		},
	})
	if err != nil || resolves.Load() != 1 {
		t.Fatalf("err = %v, resolves = %d; want nil and 1", err, resolves.Load())
	}
	srv.check(t, dest)
}

// A link that keeps being refused ends the download instead of resolving for
// ever.
func TestRefusalIsBounded(t *testing.T) {
	quickStalls(t)
	srv := newCDN(t, 128*kib)
	srv.on = func(w http.ResponseWriter, r *http.Request, start, end int64) bool {
		if end > start {
			http.Error(w, "denied", http.StatusForbidden)
			return true
		}
		return false
	}
	var resolves atomic.Int32
	err := downloadMultipart(context.Background(), srv.Client(), srv.URL+"/l0", "", filepath.Join(t.TempDir(), "f"), 128*kib, Options{
		PartSize: 64 * kib, Concurrency: 1,
		Resolve: func(context.Context) (string, error) {
			return fmt.Sprintf("%s/l%d", srv.URL, resolves.Add(1)), nil
		},
	})
	if !isStatus(err, http.StatusForbidden) {
		t.Fatalf("err = %v, want the 403", err)
	}
	if resolves.Load() != maxDenied {
		t.Fatalf("resolves = %d, want %d", resolves.Load(), maxDenied)
	}
}

// A slow part that keeps delivering is not a stall.
func TestSlowPartIsNotAStall(t *testing.T) {
	quickStalls(t)
	srv := newCDN(t, 128*kib)
	srv.on = func(w http.ResponseWriter, r *http.Request, start, end int64) bool {
		if end == start {
			return false
		}
		srv.head(w, start, end)
		for off := start; off <= end; off += 8 * kib {
			_, _ = w.Write(srv.data[off:min(int(off)+8*kib, int(end)+1)])
			w.(http.Flusher).Flush()
			time.Sleep(stallIdle / 3)
		}
		return true
	}
	var lg logs
	var resolves atomic.Int32
	dest := filepath.Join(t.TempDir(), "f")
	err := downloadMultipart(context.Background(), srv.Client(), srv.URL+"/f", "", dest, 128*kib, Options{
		PartSize: 64 * kib, Concurrency: 2, Logf: lg.f,
		Resolve: func(context.Context) (string, error) { resolves.Add(1); return srv.URL + "/f", nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if lg.has("stalled") || resolves.Load() != 0 || srv.count("/f") != 2 {
		t.Fatalf("slow part disturbed: log=%v resolves=%d requests=%d", lg.lines, resolves.Load(), srv.count("/f"))
	}
	srv.check(t, dest)
}

// Waiting for a transfer slot behind other files is not a stall: the clock
// starts only when the request holds its slot.
func TestQueueingIsNotAStall(t *testing.T) {
	quickStalls(t)
	tr := newTransfer(context.Background(), nil, "https://h/p", "", Options{
		Resolve: func(context.Context) (string, error) { return "", nil },
	})
	w := tr.watch(context.Background())
	time.Sleep(3 * stallHeader)
	if w.ctx.Err() != nil {
		t.Fatal("a request still waiting for its slot was given up")
	}
	w.touch() // what the transport calls once the slot is held
	time.Sleep(stallHeader + 10*stallTick)
	if w.ctx.Err() == nil || !w.end() {
		t.Fatal("a request holding a slot with no answer was not given up")
	}
}

// The download stops when the link starts serving another object.
func TestChangedObjectFails(t *testing.T) {
	quickStalls(t)
	for _, tc := range []struct {
		name string
		head func(http.Header)
	}{
		{"etag", func(h http.Header) { h.Set("ETag", `"v2"`) }},
		{"size", func(h http.Header) { h.Set("Content-Range", "bytes 65536-131071/999999") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newCDN(t, 192*kib)
			srv.on = func(w http.ResponseWriter, r *http.Request, start, end int64) bool {
				if start != 64*kib {
					return false
				}
				w.Header().Set("ETag", `"v1"`)
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(srv.data)))
				tc.head(w.Header())
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(srv.data[start : end+1])
				return true
			}
			opt := Options{PartSize: 64 * kib, Concurrency: 1,
				Resolve: func(context.Context) (string, error) { return srv.URL + "/f", nil }}
			tr := newTransfer(context.Background(), srv.Client(), srv.URL+"/f", "", opt)
			tr.objTotal, tr.etag = 192*kib, `"v1"`
			err := tr.multipart(context.Background(), filepath.Join(t.TempDir(), "f"), 192*kib, opt)
			if !errors.Is(err, errRemoteChanged) {
				t.Fatalf("err = %v, want %v", err, errRemoteChanged)
			}
			if n := srv.count("/f"); n != 2 {
				t.Fatalf("part requests = %d, want 2: a changed object is not retried", n)
			}
		})
	}
}

// Without Resolve a part gets the two immediate attempts it always had, and
// no request is given up for silence.
func TestWithoutResolveNothingChanges(t *testing.T) {
	quickStalls(t)
	srv := newCDN(t, 128*kib)
	srv.on = func(w http.ResponseWriter, r *http.Request, start, end int64) bool {
		if start == 64*kib {
			http.Error(w, "boom", http.StatusInternalServerError)
			return true
		}
		return false
	}
	err := downloadMultipart(context.Background(), srv.Client(), srv.URL+"/f", "", filepath.Join(t.TempDir(), "f"), 128*kib, Options{
		PartSize: 64 * kib, Concurrency: 1,
	})
	if err == nil || !strings.Contains(err.Error(), "status 500") {
		t.Fatalf("err = %v", err)
	}
	if n := srv.count("/f"); n != 3 { // part 0 once, part 1 twice
		t.Fatalf("part requests = %d, want 3", n)
	}

	slow := newCDN(t, 64*kib)
	slow.on = func(w http.ResponseWriter, r *http.Request, start, end int64) bool {
		slow.head(w, start, end)
		w.(http.Flusher).Flush()
		time.Sleep(3 * stallIdle)
		_, _ = w.Write(slow.data[start : end+1])
		return true
	}
	dest := filepath.Join(t.TempDir(), "g")
	if err := downloadSingle(context.Background(), slow.Client(), slow.URL+"/g", "", dest, 64*kib, Options{}); err != nil {
		t.Fatal(err)
	}
	slow.check(t, dest)
}

// The single-stream path gives a silent response up and starts again.
func TestSingleStreamStallIsRetried(t *testing.T) {
	quickStalls(t)
	srv := newCDN(t, 64*kib)
	var n atomic.Int32
	srv.on = func(w http.ResponseWriter, r *http.Request, start, end int64) bool {
		if n.Add(1) > 1 {
			return false
		}
		srv.head(w, start, end)
		_, _ = w.Write(srv.data[:8*kib])
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		return true
	}
	dest := filepath.Join(t.TempDir(), "f")
	err := downloadSingle(context.Background(), srv.Client(), srv.URL+"/f", "", dest, 64*kib, Options{
		Resolve: func(context.Context) (string, error) { return srv.URL + "/f", nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if n.Load() != 2 {
		t.Fatalf("requests = %d, want 2", n.Load())
	}
	srv.check(t, dest)
}

// The manager hands every download the means to get a new link for its file.
func TestManagerPassesResolve(t *testing.T) {
	m := newTestManager(t)
	m.ResolveURL = func(fid string) (string, int64, error) { return "https://cdn.example/" + fid, 100, nil }
	got := make(chan string, 1)
	m.fetch = func(ctx context.Context, _ *client.Client, _ string, _ string, opt Options) error {
		if opt.Resolve == nil {
			got <- "no Resolve"
			return nil
		}
		u, err := opt.Resolve(ctx)
		got <- fmt.Sprint(u, " ", err)
		opt.OnProgress(100, 100, 0)
		return nil
	}
	if _, err := m.EnqueueEx(EnqueueOpts{Name: "a.bin", Dest: filepath.Join(t.TempDir(), "a.bin"), FID: "fid1"}); err != nil {
		t.Fatal(err)
	}
	select {
	case s := <-got:
		if s != "https://cdn.example/fid1 <nil>" {
			t.Fatalf("Resolve gave %q", s)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("fetch was not called")
	}
}
