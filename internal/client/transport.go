package client

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"

	fhttp "github.com/bogdanfinn/fhttp"
	fhttp2 "github.com/bogdanfinn/fhttp/http2"
	ftls "github.com/bogdanfinn/utls"
	utls "github.com/refraction-networking/utls"
	"golang.org/x/net/proxy"
)

var (
	errHTTP1 = errors.New("server selected HTTP/1.1")
	errHTTP2 = errors.New("server selected HTTP/2")
)

// The PC client's HTTP/2 connection preface: these SETTINGS in this order,
// then a connection WINDOW_UPDATE of h2ConnectionFlow.
var (
	h2Settings = map[fhttp2.SettingID]uint32{
		fhttp2.SettingHeaderTableSize:      65536,
		fhttp2.SettingEnablePush:           0,
		fhttp2.SettingMaxConcurrentStreams: 1000,
		fhttp2.SettingInitialWindowSize:    6291456,
		fhttp2.SettingMaxHeaderListSize:    262144,
	}
	h2SettingsOrder = []fhttp2.SettingID{
		fhttp2.SettingHeaderTableSize, fhttp2.SettingEnablePush, fhttp2.SettingMaxConcurrentStreams,
		fhttp2.SettingInitialWindowSize, fhttp2.SettingMaxHeaderListSize,
	}
	h2PseudoOrder = []string{":method", ":authority", ":scheme", ":path"}
)

const h2ConnectionFlow = 15663105

// headerOrder is Chrome 112's order for a fetch; names not listed follow in
// alphabetical order. HTTP/1.1 uses the same order after Host and Connection.
var headerOrder = []string{
	"host", "connection", "content-length", "pragma", "cache-control",
	"sec-ch-ua", "accept", "content-type", "sec-ch-ua-mobile", "user-agent", "sec-ch-ua-platform",
	"origin", "sec-fetch-site", "sec-fetch-mode", "sec-fetch-dest", "referer",
	"accept-encoding", "accept-language", "cookie", "range", "if-range",
}

// browserTransport is the session transport: the PC client's ClientHello
// (uTLS), then its HTTP/2 preface and header order, or HTTP/1.1 with the same
// header order when the server selects that. Every request leaves with
// device.SessionUA. Compression is never negotiated here: a caller that names
// encodings in Accept-Encoding gets the response decoded, any other response
// is passed through untouched.
type browserTransport struct {
	h1        *fhttp.Transport
	h2        *fhttp2.Transport
	h1Hosts   sync.Map // "host:port" of servers that selected HTTP/1.1
	proxy     func(*http.Request) (*url.URL, error)
	tlsConfig *utls.Config

	mu    sync.Mutex
	spare map[string][]spareConn // handshaken HTTP/1.1 connections awaiting h1
}

type spareConn struct {
	conn net.Conn
	at   time.Time
}

// A connection handed from the protocol probe to HTTP/1.1 is used at once or
// not at all; the server may have closed an older one.
const spareMaxAge = 10 * time.Second

// NewSessionHTTP is the way to reach Quark from new code (API, upload, report
// or any later channel): an http.Client on the session transport, which also
// carries the session User-Agent. timeout 0 means none, for transfers.
func NewSessionHTTP(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, Transport: NewBrowserTransport()}
}

// NewBrowserTransport returns a session transport with its own connection
// pool, for callers that need a custom http.Client (cookie jar, redirect
// policy). Environment proxies apply to both protocols.
func NewBrowserTransport() http.RoundTripper {
	t := &browserTransport{
		proxy:     http.ProxyFromEnvironment,
		tlsConfig: &utls.Config{MinVersion: utls.VersionTLS12, OmitEmptyPsk: true},
		spare:     make(map[string][]spareConn),
	}
	t.h1, t.h2 = t.newH1(), t.newH2()
	return t
}

func (t *browserTransport) newH1() *fhttp.Transport {
	return &fhttp.Transport{
		Proxy: func(req *fhttp.Request) (*url.URL, error) {
			if req.URL.Scheme == "http" {
				return t.proxy(&http.Request{URL: req.URL})
			}
			return nil, nil // HTTPS CONNECT is handled before the uTLS handshake.
		},
		DialContext: (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		DialTLSContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if conn := t.takeSpare(addr); conn != nil {
				return conn, nil
			}
			conn, err := t.dialTLS(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			if conn.ConnectionState().NegotiatedProtocol == "h2" {
				conn.Close()
				t.h1Hosts.Delete(addr)
				return nil, errHTTP2
			}
			return conn, nil
		},
		MaxIdleConns: 256, MaxIdleConnsPerHost: 128,
		IdleConnTimeout: 120 * time.Second, ResponseHeaderTimeout: 60 * time.Second,
		ExpectContinueTimeout: time.Second, DisableCompression: true,
		ReadBufferSize: 256 << 10, WriteBufferSize: 64 << 10,
	}
}

func (t *browserTransport) newH2() *fhttp2.Transport {
	return &fhttp2.Transport{
		DialTLS: func(network, addr string, _ *ftls.Config) (net.Conn, error) {
			conn, err := t.dialTLS(context.Background(), network, addr)
			if err != nil {
				return nil, err
			}
			if conn.ConnectionState().NegotiatedProtocol != "h2" {
				// The handshake is done; HTTP/1.1 takes this connection over.
				t.putSpare(addr, conn)
				return nil, errHTTP1
			}
			return conn, nil
		},
		Settings:           h2Settings,
		SettingsOrder:      h2SettingsOrder,
		ConnectionFlow:     h2ConnectionFlow,
		PseudoHeaderOrder:  h2PseudoOrder,
		DisableCompression: true,
		IdleConnTimeout:    120 * time.Second,
		ReadIdleTimeout:    30 * time.Second, PingTimeout: 15 * time.Second,
	}
}

func (t *browserTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	freq := sessionRequest(req)
	resp, err := t.roundTrip(freq)
	if err != nil {
		return nil, err
	}
	return sessionResponse(resp, req), nil
}

func (t *browserTransport) roundTrip(req *fhttp.Request) (*fhttp.Response, error) {
	h1, h2 := t.pools()
	if req.URL.Scheme != "https" {
		return h1.RoundTrip(req)
	}
	addr := hostPort(req.URL)
	// ALPN offers both protocols and the server chooses. No HTTP request has
	// been sent when a dial reports the other protocol, so even a POST can
	// safely move over; the bound covers a server that keeps changing its mind.
	for range 3 {
		var resp *fhttp.Response
		var err error
		if _, ok := t.h1Hosts.Load(addr); ok {
			resp, err = h1.RoundTrip(req)
			if !errors.Is(err, errHTTP2) {
				return resp, err
			}
		} else {
			resp, err = h2.RoundTrip(req)
			if !errors.Is(err, errHTTP1) {
				return resp, err
			}
			t.h1Hosts.Store(addr, true)
		}
		// A failed attempt may have closed the body.
		if req.GetBody != nil {
			body, err := req.GetBody()
			if err != nil {
				return nil, err
			}
			req.Body = body
		}
	}
	return nil, fmt.Errorf("%s: no stable HTTP version", addr)
}

func hostPort(u *url.URL) string {
	if u.Port() != "" {
		return u.Host
	}
	return net.JoinHostPort(u.Hostname(), "443")
}

func (t *browserTransport) putSpare(addr string, conn net.Conn) {
	t.mu.Lock()
	t.spare[addr] = append(t.spare[addr], spareConn{conn, time.Now()})
	t.mu.Unlock()
}

func (t *browserTransport) takeSpare(addr string) net.Conn {
	t.mu.Lock()
	defer t.mu.Unlock()
	list := t.spare[addr]
	delete(t.spare, addr)
	var found net.Conn
	for _, s := range list {
		if found == nil && time.Since(s.at) < spareMaxAge {
			found = s.conn
		} else {
			s.conn.Close()
		}
	}
	return found
}

// pools returns the connection pools new requests go to.
func (t *browserTransport) pools() (*fhttp.Transport, *fhttp2.Transport) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.h1, t.h2
}

// How long retired pools get to finish the requests they still carry before
// their connections are closed for good.
const retireGrace = 2 * time.Minute

// RetireConnections makes every later request dial a new connection. Requests
// already under way finish on the connection they have; it is closed once it
// is idle. HTTP/2 keeps all requests to a host on one connection, so this is
// the only way off a connection that has gone bad without failing its streams.
func (t *browserTransport) RetireConnections() {
	h1, h2 := t.newH1(), t.newH2()
	t.mu.Lock()
	old1, old2 := t.h1, t.h2
	t.h1, t.h2 = h1, h2
	t.mu.Unlock()
	closeIdle := func() {
		old1.CloseIdleConnections()
		old2.CloseIdleConnections()
	}
	closeIdle()
	time.AfterFunc(retireGrace, closeIdle)
}

func (t *browserTransport) CloseIdleConnections() {
	h1, h2 := t.pools()
	h1.CloseIdleConnections()
	h2.CloseIdleConnections()
	t.mu.Lock()
	for addr, list := range t.spare {
		for _, s := range list {
			s.conn.Close()
		}
		delete(t.spare, addr)
	}
	t.mu.Unlock()
}

// clientHello is Chrome 112's hello as the PC client sends it: TLS 1.3 down to
// 1.0 offered, no certificate compression, ALPN with HTTP/1.1 first, padded
// to 512 bytes. The base gives each connection a fresh extension order.
func clientHello() (*utls.ClientHelloSpec, error) {
	spec, err := utls.UTLSIdToSpec(utls.HelloChrome_112_PSK_Shuf)
	if err != nil {
		return nil, err
	}
	var padding utls.TLSExtension = &utls.UtlsPaddingExtension{GetPaddingLen: utls.BoringPaddingStyle}
	exts := make([]utls.TLSExtension, 0, len(spec.Extensions)+1)
	for _, ext := range spec.Extensions {
		switch e := ext.(type) {
		case *utls.UtlsCompressCertExtension:
			continue
		case *utls.SupportedVersionsExtension:
			e.Versions = []uint16{utls.GREASE_PLACEHOLDER, utls.VersionTLS13, utls.VersionTLS12, utls.VersionTLS11, utls.VersionTLS10}
		case *utls.ALPNExtension:
			e.AlpnProtocols = []string{"http/1.1", "h2"}
		}
		if _, psk := ext.(utls.PreSharedKeyExtension); psk {
			// A pre-shared key has to stay the last extension.
			exts = append(exts, padding, ext)
			padding = nil
			continue
		}
		exts = append(exts, ext)
	}
	if padding != nil {
		exts = append(exts, padding)
	}
	spec.Extensions = exts
	return &spec, nil
}

func (t *browserTransport) dialTLS(ctx context.Context, network, addr string) (*utls.UConn, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	raw, err := t.dialTarget(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		raw.Close()
		return nil, err
	}
	return t.handshake(ctx, raw, host)
}

// handshake owns raw: it is closed on failure.
func (t *browserTransport) handshake(ctx context.Context, raw net.Conn, serverName string) (*utls.UConn, error) {
	spec, err := clientHello()
	if err != nil {
		raw.Close()
		return nil, err
	}
	cfg := t.tlsConfig.Clone()
	cfg.ServerName = serverName
	conn := utls.UClient(raw, cfg, utls.HelloCustom)
	if err := conn.ApplyPreset(spec); err != nil {
		raw.Close()
		return nil, err
	}
	if err := conn.HandshakeContext(ctx); err != nil {
		raw.Close()
		return nil, err
	}
	return conn, nil
}

// dialTarget supports the same HTTP(S)/SOCKS proxy environment as net/http,
// while keeping the target's TLS handshake inside uTLS, even over CONNECT.
func (t *browserTransport) dialTarget(ctx context.Context, network, addr string) (net.Conn, error) {
	d := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
	p, err := t.proxy(&http.Request{URL: &url.URL{Scheme: "https", Host: addr}})
	if err != nil {
		return nil, err
	}
	if p == nil {
		return d.DialContext(ctx, network, addr)
	}
	if p.Scheme == "socks5" || p.Scheme == "socks5h" {
		pd, err := proxy.FromURL(p, d)
		if err != nil {
			return nil, err
		}
		return pd.(proxy.ContextDialer).DialContext(ctx, network, addr)
	}
	if p.Scheme != "http" && p.Scheme != "https" {
		return nil, fmt.Errorf("unsupported proxy scheme %q", p.Scheme)
	}
	port := p.Port()
	if port == "" {
		port = "80"
		if p.Scheme == "https" {
			port = "443"
		}
	}
	raw, err := d.DialContext(ctx, network, net.JoinHostPort(p.Hostname(), port))
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { raw.Close() })
	defer stop()
	conn := raw
	if p.Scheme == "https" {
		pc := tls.Client(raw, &tls.Config{ServerName: p.Hostname(), RootCAs: t.tlsConfig.RootCAs, MinVersion: tls.VersionTLS12})
		if err := pc.HandshakeContext(ctx); err != nil {
			raw.Close()
			return nil, err
		}
		conn = pc
	}
	req := &http.Request{Method: http.MethodConnect, URL: &url.URL{Opaque: addr}, Host: addr, Header: make(http.Header)}
	if p.User != nil {
		pw, _ := p.User.Password()
		req.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(p.User.Username()+":"+pw)))
	}
	if err := req.Write(conn); err != nil {
		conn.Close()
		return nil, err
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), req)
	if err != nil {
		conn.Close()
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		conn.Close()
		return nil, fmt.Errorf("proxy CONNECT: %s", resp.Status)
	}
	return conn, nil
}

// A slot covers the response body as well as its headers, so simultaneous
// files share twelve actual CDN requests rather than twelve workers per file.
type limitedTransport struct {
	base  http.RoundTripper
	slots chan struct{}
}

type slotNotifyKey struct{}

// WithSlotNotify returns a context whose download request calls fn once it
// holds a transfer slot, that is when it stops queueing behind other files
// and starts talking to the CDN. A stall timer belongs after this point.
func WithSlotNotify(ctx context.Context, fn func()) context.Context {
	return context.WithValue(ctx, slotNotifyKey{}, fn)
}

func (t *limitedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	select {
	case t.slots <- struct{}{}:
	case <-req.Context().Done():
		return nil, req.Context().Err()
	}
	if fn, ok := req.Context().Value(slotNotifyKey{}).(func()); ok {
		fn()
	}
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		<-t.slots
		return nil, err
	}
	resp.Body = &slotBody{ReadCloser: resp.Body, release: func() { <-t.slots }}
	return resp, nil
}

func (t *limitedTransport) RetireConnections() {
	if c, ok := t.base.(interface{ RetireConnections() }); ok {
		c.RetireConnections()
	}
}

func (t *limitedTransport) CloseIdleConnections() {
	if c, ok := t.base.(interface{ CloseIdleConnections() }); ok {
		c.CloseIdleConnections()
	}
}

type slotBody struct {
	io.ReadCloser
	once    sync.Once
	release func()
}

func (b *slotBody) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(b.release)
	return err
}
