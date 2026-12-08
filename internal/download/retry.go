package download

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"time"

	"github.com/ButterFuture/GoQuark/internal/api"
	"github.com/ButterFuture/GoQuark/internal/client"
)

// A task whose download failed is tried again by itself: it goes back to the
// queue, waits out retryBackoff without holding a file slot, then takes a
// fresh link and continues from its part map. download_retries in the config
// sets how often; errors another attempt cannot cure end the task at once.
const (
	defaultAutoRetries = 3
	// MaxAutoRetries is the most download_retries can ask for.
	MaxAutoRetries = 10
)

// retryBackoff is the wait before the first, second, third... retry; the
// last value serves every later one. A variable so tests can shorten it.
var retryBackoff = []time.Duration{10 * time.Second, 30 * time.Second, 90 * time.Second}

// Kinds of failure the classifier tells apart. They are matched with
// errors.Is, never by their text.
var (
	// errStalled: a request delivered nothing for stallIdle and was given up.
	errStalled = errors.New("download stalled")
	// errShortRead: a part's body ended before the range was complete.
	errShortRead = errors.New("short read")
	// errIncomplete: the transfer ended with bytes missing.
	errIncomplete = errors.New("incomplete download")
	// errMismatch: the answer is not the range or the size that was asked
	// for. Writing it would put the wrong bytes in the file.
	errMismatch = errors.New("unexpected range or size")
	// errNoLink: the task has no link and no way to get one.
	errNoLink = errors.New("empty download url")
	// errStopped: a pause or a cancel ended the attempt before it fetched.
	errStopped = errors.New("download stopped")
)

// kindError carries one of the kinds above under a message of its own.
type kindError struct {
	kind error
	msg  string
}

func (e *kindError) Error() string { return e.msg }
func (e *kindError) Unwrap() error { return e.kind }

// kinded returns an error that reads as the formatted message and matches
// kind with errors.Is.
func kinded(kind error, format string, args ...any) error {
	return &kindError{kind: kind, msg: fmt.Sprintf(format, args...)}
}

type errClass int

const (
	// errUnknown is retried like errTransient; the retry limit bounds it.
	errUnknown errClass = iota
	errTransient
	errPermanent
)

// classify says whether another attempt at a failed download can help.
func classify(err error) errClass {
	var (
		code   *api.CodeError
		status *statusError
		path   *fs.PathError
		link   *os.LinkError
		netErr interface{ Timeout() bool } // net.Error
	)
	switch {
	case err == nil:
		return errUnknown
	case client.IsAuthError(err):
		// The login is gone; only the user can bring it back.
		return errPermanent
	case errors.As(err, &code):
		// The drive refused to hand out a link for this file.
		return errPermanent
	case errors.Is(err, errRemoteChanged), errors.Is(err, errMismatch), errors.Is(err, errNoLink):
		return errPermanent
	case errors.As(err, &status):
		c := status.code
		if c == 408 || c == 429 || c >= 500 {
			return errTransient
		}
		if c >= 400 {
			return errPermanent
		}
		return errUnknown
	case errors.As(err, &path), errors.As(err, &link):
		// Local file errors: no space, no permission, a missing directory.
		return errPermanent
	case errors.Is(err, errStalled), errors.Is(err, errShortRead), errors.Is(err, errIncomplete),
		errors.Is(err, io.ErrUnexpectedEOF):
		return errTransient
	case errors.As(err, &netErr):
		return errTransient
	}
	return errUnknown
}

// EffectiveRetries turns the download_retries setting into the number of
// automatic retries: 0 (unset) is the default 3, a negative value turns them
// off, and more than 10 is held at 10.
func EffectiveRetries(n int) int {
	switch {
	case n == 0:
		return defaultAutoRetries
	case n < 0:
		return 0
	case n > MaxAutoRetries:
		return MaxAutoRetries
	}
	return n
}

// SetAutoRetries sets how many times a failed task is retried by itself, for
// the tasks already running too. n is read as EffectiveRetries reads it. It
// returns the number now in force.
func (m *Manager) SetAutoRetries(n int) int {
	n = EffectiveRetries(n)
	m.mu.Lock()
	m.retries = n
	m.mu.Unlock()
	return n
}

// retryWait is the wait before retry n (1-based).
func retryWait(n int) time.Duration {
	if len(retryBackoff) == 0 {
		return 0
	}
	return retryBackoff[min(max(n, 1), len(retryBackoff))-1]
}

func retryLabel(n, of int) string { return fmt.Sprintf("第 %d/%d 次重试", n, of) }

// clearRetry drops what the automatic retry shows about t. Callers hold m.mu.
func (t *Task) clearRetry() {
	t.Note = ""
	t.RetryAt = time.Time{}
}

// clip shortens s to at most n runes.
func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
