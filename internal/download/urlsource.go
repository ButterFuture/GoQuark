package download

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A CDN link is signed and dies at a fixed time (six hours after it is handed
// out, at the time of writing). linkSource is where a running download gets
// its link from, so a long one moves to a new link instead of failing on the
// old one.
var (
	// linkMargin is how long before its expiry a link is replaced.
	linkMargin = 30 * time.Minute
	// linkMinGap is the least time between two resolves a 403 did not ask for.
	linkMinGap = 60 * time.Second
	// A failed resolve is not repeated before linkBackoffMin, doubling up to
	// linkBackoffMax: the old link usually still works meanwhile.
	linkBackoffMin = 30 * time.Second
	linkBackoffMax = 5 * time.Minute
)

type linkSource struct {
	resolve func(context.Context) (string, error) // nil: the link never changes
	base    context.Context                       // the download's; a refresh ends with it
	logf    func(string, ...any)
	now     func() time.Time

	mu        sync.Mutex
	url       string
	gotAt     time.Time
	dueAt     time.Time // replace from here on; zero: never on our own
	expireAt  time.Time
	flight    *linkFlight
	notBefore time.Time // earliest resolve that nothing forces
	backoff   time.Duration
}

// linkFlight is one resolve under way; everybody who needs its result waits
// on done, so twelve workers meeting an expired link cost one API call.
type linkFlight struct{ done chan struct{} }

func newLinkSource(base context.Context, link string, resolve func(context.Context) (string, error), logf func(string, ...any)) *linkSource {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	s := &linkSource{resolve: resolve, base: base, logf: logf, now: time.Now}
	s.setLocked(link, true)
	return s
}

// linkExpiry reads the time a link stops working: the leading field of
// auth_key (timestamp-rand-uid-hash), else Expires. No such value means the
// link is taken to live for ever.
func linkExpiry(link string) (time.Time, bool) {
	u, err := url.Parse(link)
	if err != nil {
		return time.Time{}, false
	}
	q := u.Query()
	stamp, _, _ := strings.Cut(q.Get("auth_key"), "-")
	for _, v := range []string{stamp, q.Get("Expires")} {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 1e9 && n < 1e11 {
			return time.Unix(n, 0), true
		}
	}
	return time.Time{}, false
}

// setLocked installs a link. given marks the one the download was started
// with: its age is unknown, so its expiry is taken as it stands. A link that
// has just been resolved cannot be about to expire, so one that looks that
// way means this machine's clock is off: the margin never exceeds a quarter
// of the life the link appears to have, and with no life left at all the link
// is not replaced until the CDN refuses it.
func (s *linkSource) setLocked(link string, given bool) {
	now := s.now()
	s.url, s.gotAt = link, now
	s.dueAt, s.expireAt = time.Time{}, time.Time{}
	exp, ok := linkExpiry(link)
	if !ok {
		return
	}
	margin := linkMargin
	if !given {
		life := exp.Sub(now)
		if life <= 0 {
			return
		}
		if life/4 < margin {
			margin = life / 4
		}
	}
	s.expireAt, s.dueAt = exp, exp.Add(-margin)
}

func (s *linkSource) current() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.url
}

// age is how long the current link has been in use.
func (s *linkSource) age() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.now().Sub(s.gotAt)
}

// get returns the link for the next request. Inside the margin it starts a
// refresh in the background and keeps handing out the old link, which still
// works; only a link already past its expiry makes the caller wait for the
// new one. A refresh that fails leaves the old link in place.
func (s *linkSource) get(ctx context.Context) string {
	s.mu.Lock()
	link, now := s.url, s.now()
	if s.resolve == nil || s.dueAt.IsZero() || now.Before(s.dueAt) || now.Before(s.notBefore) {
		s.mu.Unlock()
		return link
	}
	expired := !now.Before(s.expireAt)
	fl := s.startLocked()
	s.mu.Unlock()
	if !expired {
		return link
	}
	select {
	case <-fl.done:
	case <-ctx.Done():
		return link
	}
	return s.current()
}

// forceRefresh replaces the link whatever its expiry says, because the CDN
// refused it (spaced false) or the download stalled on it (spaced true, which
// keeps to linkMinGap and the backoff). It reports whether the link differs
// from old afterwards; another worker may already have replaced it.
func (s *linkSource) forceRefresh(ctx context.Context, old string, spaced bool) bool {
	s.mu.Lock()
	if s.resolve == nil {
		s.mu.Unlock()
		return false
	}
	if s.url != old {
		s.mu.Unlock()
		return true
	}
	if spaced && s.now().Before(s.notBefore) {
		s.mu.Unlock()
		return false
	}
	fl := s.startLocked()
	s.mu.Unlock()
	select {
	case <-fl.done:
	case <-ctx.Done():
		return false
	}
	return s.current() != old
}

func (s *linkSource) startLocked() *linkFlight {
	if s.flight != nil {
		return s.flight
	}
	fl := &linkFlight{done: make(chan struct{})}
	s.flight = fl
	age := s.now().Sub(s.gotAt)
	go func() {
		link, err := s.resolve(s.base)
		if err == nil && strings.TrimSpace(link) == "" {
			err = errors.New("empty download url")
		}
		s.mu.Lock()
		s.flight = nil
		if err != nil {
			s.backoff *= 2
			if s.backoff < linkBackoffMin {
				s.backoff = linkBackoffMin
			}
			if s.backoff > linkBackoffMax {
				s.backoff = linkBackoffMax
			}
			s.notBefore = s.now().Add(s.backoff)
		} else {
			s.backoff = 0
			s.setLocked(strings.TrimSpace(link), false)
			s.notBefore = s.now().Add(linkMinGap)
		}
		wait := s.backoff
		s.mu.Unlock()
		close(fl.done)
		switch {
		case err == nil:
			s.logf("download: link replaced after %s", age.Round(time.Second))
		case s.base.Err() == nil:
			s.logf("download: link refresh failed after %s, next try in %s: %v", age.Round(time.Second), wait, err)
		}
	}()
	return fl
}
