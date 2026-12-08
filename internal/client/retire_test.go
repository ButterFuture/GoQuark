package client

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// The slot callback fires when the request gets its slot, not while it waits.
func TestSlotNotifyFiresWithTheSlot(t *testing.T) {
	lt := &limitedTransport{
		slots: make(chan struct{}, 1),
		base: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
		}),
	}
	lt.slots <- struct{}{} // another file holds the only slot
	var notified atomic.Bool
	req, _ := http.NewRequestWithContext(WithSlotNotify(context.Background(), func() { notified.Store(true) }),
		http.MethodGet, "http://cdn.example/f", nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if resp, err := lt.RoundTrip(req); err == nil {
			resp.Body.Close()
		}
	}()
	time.Sleep(50 * time.Millisecond)
	if notified.Load() {
		t.Fatal("notified while still waiting for a slot")
	}
	<-lt.slots
	<-done
	if !notified.Load() {
		t.Fatal("not notified after the slot was taken")
	}
}

// After RetireConnections the next request dials a new connection.
func TestRetireConnections(t *testing.T) {
	var conns atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok") }))
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			conns.Add(1)
		}
	}
	srv.Start()
	defer srv.Close()

	c := New(nil)
	hc := c.DownloadHTTP()
	defer hc.CloseIdleConnections()
	get := func() {
		t.Helper()
		resp, err := hc.Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	get()
	get()
	if conns.Load() != 1 {
		t.Fatalf("connections before retiring = %d, want 1", conns.Load())
	}
	c.RetireDownloadConns()
	get()
	if conns.Load() != 2 {
		t.Fatalf("connections after retiring = %d, want 2", conns.Load())
	}
}
