package client

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/ButterFuture/GoQuark/internal/config"
	"time"
)

func trustedTransport(t *testing.T, srv *httptest.Server) *browserTransport {
	t.Helper()
	tr := NewBrowserTransport(false).(*browserTransport)
	tr.tlsConfig.RootCAs = x509.NewCertPool()
	tr.tlsConfig.RootCAs.AddCert(srv.Certificate())
	tr.proxy = func(*http.Request) (*url.URL, error) { return nil, nil }
	t.Cleanup(tr.CloseIdleConnections)
	return tr
}

func TestBrowserTransportProtocols(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		t.Run(fmt.Sprint("h2=", h2), func(t *testing.T) {
			var connections atomic.Int32
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				fmt.Fprintf(w, "%s:%s", r.Proto, body)
			}))
			srv.EnableHTTP2 = h2
			srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
				if state == http.StateNew {
					connections.Add(1)
				}
			}
			srv.StartTLS()
			defer srv.Close()
			tr := trustedTransport(t, srv)
			hc := &http.Client{Transport: tr, Timeout: 5 * time.Second}
			for i := 0; i < 3; i++ {
				resp, err := hc.Post(srv.URL, "text/plain", strings.NewReader("payload"))
				if err != nil {
					t.Fatal(err)
				}
				body, err := io.ReadAll(resp.Body)
				resp.Body.Close()
				want := "HTTP/1.1:payload"
				if h2 {
					want = "HTTP/2.0:payload"
				}
				if err != nil || string(body) != want {
					t.Fatalf("body=%q err=%v, want %q", body, err, want)
				}
			}
			max := int32(2) // HTTP/1 fallback makes one initial ALPN probe.
			if h2 {
				max = 1
			}
			if n := connections.Load(); n > max {
				t.Errorf("opened %d connections, want <= %d (reuse)", n, max)
			}
		})
	}
}

func TestBrowserTransportVerifiesCertificate(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("untrusted server reached") }))
	defer srv.Close()
	tr := NewBrowserTransport(false).(*browserTransport)
	defer tr.CloseIdleConnections()
	hc := &http.Client{Transport: tr, Timeout: 5 * time.Second}
	if resp, err := hc.Get(srv.URL); err == nil {
		resp.Body.Close()
		t.Fatal("accepted untrusted certificate")
	}
}

func TestBrowserTransportCONNECT(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		t.Run(fmt.Sprint("h2=", h2), func(t *testing.T) {
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Proxy-Authorization") != "" {
					t.Error("proxy credentials reached origin")
				}
				fmt.Fprint(w, r.Proto)
			}))
			srv.EnableHTTP2 = h2
			srv.StartTLS()
			defer srv.Close()
			var tunnels atomic.Int32
			ps := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "CONNECT" {
					t.Error("missing CONNECT")
					return
				}
				if r.Header.Get("Proxy-Authorization") != "Basic dTpw" {
					t.Error("missing proxy auth")
				}
				dst, err := net.Dial("tcp", r.Host)
				if err != nil {
					t.Error(err)
					return
				}
				src, _, _ := w.(http.Hijacker).Hijack()
				fmt.Fprint(src, "HTTP/1.1 200 Connection Established\r\n\r\n")
				tunnels.Add(1)
				go func() { defer src.Close(); defer dst.Close(); io.Copy(dst, src) }()
				go func() { defer src.Close(); defer dst.Close(); io.Copy(src, dst) }()
			}))
			defer ps.Close()
			p, _ := url.Parse(ps.URL)
			p.User = url.UserPassword("u", "p")
			tr := trustedTransport(t, srv)
			tr.proxy = func(*http.Request) (*url.URL, error) { return p, nil }
			hc := &http.Client{Transport: tr, Timeout: 5 * time.Second}
			resp, err := hc.Get(srv.URL)
			if err != nil {
				t.Fatal(err)
			}
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			want := 1
			if h2 {
				want = 2
			}
			if resp.ProtoMajor != want || tunnels.Load() == 0 {
				t.Fatalf("protocol=%s tunnels=%d", resp.Proto, tunnels.Load())
			}
		})
	}
}

func TestDownloadSlotsIncludeBodiesAndCancelWaiters(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "body") }))
	defer srv.Close()
	tr := &limitedTransport{base: http.DefaultTransport, slots: make(chan struct{}, 2)}
	request := func(ctx context.Context) (*http.Response, error) {
		req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL, nil)
		return tr.RoundTrip(req)
	}
	r1, err := request(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer r1.Body.Close()
	r2, err := request(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer r2.Body.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := request(ctx); err == nil {
		t.Fatal("third response escaped the two-body limit")
	}
	r1.Body.Close()
	r3, err := request(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	r3.Body.Close()
	if len(tr.slots) != 1 {
		t.Fatalf("slots=%d; repeated Close released a slot twice", len(tr.slots))
	}
}

func TestDownloadLimitSurvivesClientRebind(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "body") }))
	defer srv.Close()
	first, rebound := New(&config.Config{}).DownloadHTTP(), New(&config.Config{}).DownloadHTTP()
	defer first.CloseIdleConnections()
	defer rebound.CloseIdleConnections()
	for range 12 {
		resp, err := first.Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL, nil)
	if resp, err := rebound.Do(req); err == nil {
		resp.Body.Close()
		t.Fatal("a rebound client exceeded the shared twelve-response limit")
	}
}

func TestBrowserTransportCancelsH2Request(t *testing.T) {
	started := make(chan struct{})
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	tr := trustedTransport(t, srv)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL, nil)
	done := make(chan error, 1)
	go func() {
		resp, err := (&http.Client{Transport: tr}).Do(req)
		if resp != nil {
			resp.Body.Close()
		}
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("request never reached server")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("cancel error=%v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("HTTP/2 request ignored cancellation")
	}
}

// Requests on a negotiated h2 connection must be multiplexed, not serialised.
func TestBrowserTransportConcurrentH2(t *testing.T) {
	ready := make(chan struct{}, 4)
	release := make(chan struct{})
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		ready <- struct{}{}
		<-release
		fmt.Fprint(w, "ok")
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	tr := trustedTransport(t, srv)
	hc := &http.Client{Transport: tr, Timeout: 5 * time.Second}
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := hc.Get(srv.URL)
			if err != nil {
				t.Error(err)
				return
			}
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}()
	}
	for range 4 {
		select {
		case <-ready:
		case <-time.After(3 * time.Second):
			close(release)
			wg.Wait()
			t.Fatal("h2 requests did not run concurrently")
		}
	}
	close(release)
	wg.Wait()
}
