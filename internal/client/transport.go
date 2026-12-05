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

	utls "github.com/refraction-networking/utls"
	"golang.org/x/net/http2"
	"golang.org/x/net/proxy"
)

var errHTTP1 = errors.New("server selected HTTP/1.1")

// browserTransport negotiates with Chrome 112's ClientHello, then sends the
// connection to the matching HTTP implementation. net/http cannot recognise
// uTLS's ConnectionState itself; merely enabling ForceAttemptHTTP2 sends an
// HTTP/1 request into an h2 connection. HTTP/2 framing remains Go's, not Chrome's.
type browserTransport struct {
	h1        *http.Transport
	h2        *http2.Transport
	h1Hosts   sync.Map
	proxy     func(*http.Request) (*url.URL, error)
	tlsConfig *utls.Config
}

// NewBrowserTransport is shared by API, login and download clients. Each
// caller owns its connection pool; environment proxies apply to both protocols.
func NewBrowserTransport(download bool) http.RoundTripper {
	t := &browserTransport{
		proxy:     http.ProxyFromEnvironment,
		tlsConfig: &utls.Config{MinVersion: utls.VersionTLS12, OmitEmptyPsk: true},
	}
	t.h1 = &http.Transport{
		Proxy: func(req *http.Request) (*url.URL, error) {
			if req.URL.Scheme == "http" {
				return t.proxy(req)
			}
			return nil, nil // HTTPS CONNECT is handled before the uTLS handshake.
		},
		DialContext: (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		DialTLSContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return t.dialTLS(ctx, network, addr, true)
		},
		MaxIdleConns: 256, MaxIdleConnsPerHost: 128,
		IdleConnTimeout: 120 * time.Second, ResponseHeaderTimeout: 60 * time.Second,
		ExpectContinueTimeout: time.Second, DisableCompression: download,
		ReadBufferSize: 256 << 10, WriteBufferSize: 64 << 10,
	}
	t.h2 = &http2.Transport{
		DialTLSContext: func(ctx context.Context, network, addr string, _ *tls.Config) (net.Conn, error) {
			conn, err := t.dialTLS(ctx, network, addr, false)
			if err != nil {
				return nil, err
			}
			if conn.(*utls.UConn).ConnectionState().NegotiatedProtocol != "h2" {
				conn.Close()
				return nil, errHTTP1
			}
			return conn, nil
		},
		DisableCompression: download,
		IdleConnTimeout:    120 * time.Second,
		ReadIdleTimeout:    30 * time.Second, PingTimeout: 15 * time.Second,
	}
	return t
}

func (t *browserTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme != "https" {
		return t.h1.RoundTrip(req)
	}
	if _, ok := t.h1Hosts.Load(req.URL.Host); ok {
		return t.h1.RoundTrip(req)
	}
	resp, err := t.h2.RoundTrip(req)
	if errors.Is(err, errHTTP1) {
		// No HTTP request has been sent, so even a POST can safely fall back.
		t.h1Hosts.Store(req.URL.Host, true)
		return t.h1.RoundTrip(req)
	}
	return resp, err
}

func (t *browserTransport) CloseIdleConnections() {
	t.h1.CloseIdleConnections()
	t.h2.CloseIdleConnections()
}

func (t *browserTransport) dialTLS(ctx context.Context, network, addr string, http1 bool) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	raw, err := t.dialTarget(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	cfg := t.tlsConfig.Clone()
	cfg.ServerName, _, err = net.SplitHostPort(addr)
	if err != nil {
		raw.Close()
		return nil, err
	}
	conn := utls.UClient(raw, cfg, utls.HelloChrome_112_PSK_Shuf)
	if http1 {
		// Presets override Config.NextProtos. Change the actual ALPN extension.
		if err := conn.BuildHandshakeState(); err != nil {
			raw.Close()
			return nil, err
		}
		for _, ext := range conn.Extensions {
			if alpn, ok := ext.(*utls.ALPNExtension); ok {
				alpn.AlpnProtocols = []string{"http/1.1"}
			}
		}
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

func (t *limitedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	select {
	case t.slots <- struct{}{}:
	case <-req.Context().Done():
		return nil, req.Context().Err()
	}
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		<-t.slots
		return nil, err
	}
	resp.Body = &slotBody{ReadCloser: resp.Body, release: func() { <-t.slots }}
	return resp, nil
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
