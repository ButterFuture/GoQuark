package client

import (
	"bufio"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/andybalholm/brotli"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"

	"github.com/ButterFuture/GoQuark/internal/config"
	"github.com/ButterFuture/GoQuark/internal/device"
)

// hello is a parsed ClientHello handshake message.
type hello struct {
	size    int // handshake message, header included
	ciphers []uint16
	exts    map[uint16][]byte
}

func isGREASE(v uint16) bool { return v&0x0f0f == 0x0a0a && v>>8 == v&0xff }

// u16s reads big-endian values, leaving GREASE out.
func u16s(b []byte) []uint16 {
	var out []uint16
	for ; len(b) >= 2; b = b[2:] {
		if v := binary.BigEndian.Uint16(b); !isGREASE(v) {
			out = append(out, v)
		}
	}
	return out
}

func parseHello(t *testing.T, msg []byte) hello {
	t.Helper()
	h := hello{size: len(msg), exts: map[uint16][]byte{}}
	b := msg[4+2+32:]
	b = b[1+int(b[0]):] // session id
	n := int(binary.BigEndian.Uint16(b))
	h.ciphers = u16s(b[2 : 2+n])
	b = b[2+n:]
	b = b[1+int(b[0]):] // compression methods
	b = b[2:]
	for len(b) >= 4 {
		id, n := binary.BigEndian.Uint16(b), int(binary.BigEndian.Uint16(b[2:]))
		if !isGREASE(id) {
			if _, dup := h.exts[id]; dup {
				t.Errorf("extension %d sent twice", id)
			}
			h.exts[id] = b[4 : 4+n]
		}
		b = b[4+n:]
	}
	return h
}

// recordHello returns the hello the transport sends for serverName.
func recordHello(t *testing.T, serverName string) hello {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	got := make(chan []byte, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		head := make([]byte, 5)
		if _, err := io.ReadFull(conn, head); err != nil {
			return
		}
		msg := make([]byte, binary.BigEndian.Uint16(head[3:]))
		if _, err := io.ReadFull(conn, msg); err != nil {
			return
		}
		got <- msg
	}()
	tr := NewBrowserTransport().(*browserTransport)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	raw, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	go func() {
		conn, err := tr.handshake(ctx, raw, serverName)
		if err == nil {
			conn.Close()
		}
	}()
	select {
	case msg := <-got:
		return parseHello(t, msg)
	case <-ctx.Done():
		t.Fatal("no ClientHello")
		return hello{}
	}
}

func TestClientHello(t *testing.T) {
	for _, name := range []string{"pan.quark.cn", "drive-pc.quark.cn", "a-rather-long-download-node-name.example-cdn.quark.cn"} {
		h := recordHello(t, name)
		if h.size != 512 {
			t.Errorf("%s: hello is %d bytes, want 512", name, h.size)
		}
		if pad, ok := h.exts[21]; !ok || len(pad) == 0 {
			t.Errorf("%s: padding missing", name)
		}
		if !slices.Equal(h.ciphers, []uint16{4865, 4866, 4867, 49195, 49199, 49196, 49200, 52393, 52392, 49171, 49172, 156, 157, 47, 53}) {
			t.Errorf("cipher suites %v", h.ciphers)
		}
		for id, why := range map[uint16]string{27: "compress_certificate", 41: "pre_shared_key on a first connection", 65037: "ECH"} {
			if _, ok := h.exts[id]; ok {
				t.Errorf("%s sent", why)
			}
		}
		var ids []uint16
		for id := range h.exts {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		if want := []uint16{0, 5, 10, 11, 13, 16, 18, 21, 23, 35, 43, 45, 51, 17513, 65281}; !slices.Equal(ids, want) {
			t.Errorf("extensions %v, want %v", ids, want)
		}
		if v := h.exts[43]; !slices.Equal(u16s(v[1:]), []uint16{772, 771, 770, 769}) {
			t.Errorf("supported_versions %v", u16s(v[1:]))
		}
		if v := u16s(h.exts[10][2:]); !slices.Equal(v, []uint16{29, 23, 24}) {
			t.Errorf("supported_groups %v", v)
		}
		if v := u16s(h.exts[13][2:]); !slices.Equal(v, []uint16{1027, 2052, 1025, 1283, 2053, 1281, 2054, 1537}) {
			t.Errorf("signature algorithms %v", v)
		}
		var shares []uint16
		for b := h.exts[51][2:]; len(b) >= 4; b = b[4+int(binary.BigEndian.Uint16(b[2:])):] {
			if g := binary.BigEndian.Uint16(b); !isGREASE(g) {
				shares = append(shares, g)
			}
		}
		if !slices.Equal(shares, []uint16{29}) {
			t.Errorf("key_share %v", shares)
		}
		var alpn []string
		for b := h.exts[16][2:]; len(b) > 0; b = b[1+int(b[0]):] {
			alpn = append(alpn, string(b[1:1+int(b[0])]))
		}
		if !slices.Equal(alpn, []string{"http/1.1", "h2"}) {
			t.Errorf("ALPN %v", alpn)
		}
		if v := h.exts[17513]; string(v[3:]) != "h2" {
			t.Errorf("ALPS %q", v)
		}
		if len(h.exts[35]) != 0 {
			t.Error("session_ticket should be sent empty on a first connection")
		}
	}
}

func localTLS(t *testing.T, protos ...string) (net.Listener, *x509.Certificate) {
	t.Helper()
	srv := httptest.NewTLSServer(nil)
	t.Cleanup(srv.Close)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: srv.TLS.Certificates, NextProtos: protos})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	return ln, srv.Certificate()
}

func trustedClient(t *testing.T, cert *x509.Certificate) *Client {
	t.Helper()
	c := New(&config.Config{Session: config.Session{Cookies: map[string]string{"__pus": "one", "__puus": "two"}}})
	tr := c.api.Transport.(*browserTransport)
	tr.tlsConfig.RootCAs = x509.NewCertPool()
	tr.tlsConfig.RootCAs.AddCert(cert)
	tr.proxy = func(*http.Request) (*url.URL, error) { return nil, nil }
	t.Cleanup(tr.CloseIdleConnections)
	return c
}

func brotliBytes(s string) []byte {
	var buf bytes.Buffer
	w := brotli.NewWriter(&buf)
	io.WriteString(w, s)
	w.Close()
	return buf.Bytes()
}

// What an API request must carry, in wire order after the pseudo-headers.
var wantAPIHeaders = [][2]string{
	{"content-length", "11"},
	{"sec-ch-ua", `"Not:A-Brand";v="99", "Chromium";v="112"`},
	{"accept", "application/json, text/plain, */*"},
	{"content-type", "application/json"},
	{"sec-ch-ua-mobile", "?0"},
	{"user-agent", device.SessionUA},
	{"sec-ch-ua-platform", `"macOS"`},
	{"origin", "https://pan.quark.cn"},
	{"sec-fetch-site", "cross-site"},
	{"sec-fetch-mode", "cors"},
	{"sec-fetch-dest", "empty"},
	{"referer", "https://pan.quark.cn"},
	{"accept-encoding", "gzip, deflate, br"},
	{"accept-language", "zh-CN,zh;q=0.9"},
}

func TestHTTP2Preface(t *testing.T) {
	ln, cert := localTLS(t, "h2")
	type seen struct {
		settings []http2.Setting
		window   uint32
		fields   []hpack.HeaderField
		err      error
	}
	done := make(chan seen, 1)
	go func() {
		var s seen
		defer func() { done <- s }()
		conn, err := ln.Accept()
		if err != nil {
			s.err = err
			return
		}
		defer conn.Close()
		preface := make([]byte, len(http2.ClientPreface))
		if _, s.err = io.ReadFull(conn, preface); s.err != nil {
			return
		}
		fr := http2.NewFramer(conn, conn)
		dec := hpack.NewDecoder(65536, func(f hpack.HeaderField) { s.fields = append(s.fields, f) })
		fr.WriteSettings()
		for first := true; ; first = false {
			f, err := fr.ReadFrame()
			if err != nil {
				s.err = err
				return
			}
			switch f := f.(type) {
			case *http2.SettingsFrame:
				if f.IsAck() {
					continue
				}
				if !first {
					s.err = fmt.Errorf("SETTINGS is not the first frame")
					return
				}
				f.ForeachSetting(func(v http2.Setting) error { s.settings = append(s.settings, v); return nil })
				fr.WriteSettingsAck()
			case *http2.WindowUpdateFrame:
				if f.StreamID == 0 && s.window == 0 {
					s.window = f.Increment
				}
			case *http2.HeadersFrame:
				dec.Write(f.HeaderBlockFragment())
			case *http2.DataFrame:
				if !f.StreamEnded() {
					continue
				}
				var hb bytes.Buffer
				enc := hpack.NewEncoder(&hb)
				enc.WriteField(hpack.HeaderField{Name: ":status", Value: "200"})
				enc.WriteField(hpack.HeaderField{Name: "content-type", Value: "application/json"})
				enc.WriteField(hpack.HeaderField{Name: "content-encoding", Value: "br"})
				fr.WriteHeaders(http2.HeadersFrameParam{StreamID: f.StreamID, BlockFragment: hb.Bytes(), EndHeaders: true})
				fr.WriteData(f.StreamID, true, brotliBytes(`{"code":0,"data":{"via":"brotli"}}`))
				return
			}
		}
	}()
	c := trustedClient(t, cert)
	out, err := c.DoJSON("POST", "https://"+ln.Addr().String()+"/1/clouddrive/file/download", nil, map[string]any{"fids": []string{}})
	if err != nil {
		t.Fatal(err)
	}
	if via := out["data"].(map[string]any)["via"]; via != "brotli" {
		t.Errorf("brotli response decoded to %v", out)
	}
	s := <-done
	if s.err != nil {
		t.Fatal(s.err)
	}
	wantSettings := []http2.Setting{{ID: 1, Val: 65536}, {ID: 2, Val: 0}, {ID: 3, Val: 1000}, {ID: 4, Val: 6291456}, {ID: 6, Val: 262144}}
	if !slices.Equal(s.settings, wantSettings) {
		t.Errorf("SETTINGS %v, want %v", s.settings, wantSettings)
	}
	if s.window != 15663105 {
		t.Errorf("connection WINDOW_UPDATE %d, want 15663105", s.window)
	}
	var names []string
	for _, f := range s.fields {
		names = append(names, f.Name)
	}
	if len(names) < 4 || !slices.Equal(names[:4], []string{":method", ":authority", ":scheme", ":path"}) {
		t.Fatalf("pseudo-header order %v", names)
	}
	rest := s.fields[4:]
	for i, want := range wantAPIHeaders {
		if i >= len(rest) || rest[i].Name != want[0] || rest[i].Value != want[1] {
			t.Fatalf("header %d: got %v, want %v\nall: %v", i, rest[min(i, len(rest)-1)], want, names)
		}
	}
	// Chrome sends each cookie pair as its own field, after everything else.
	var cookies []string
	for _, f := range rest[len(wantAPIHeaders):] {
		if f.Name != "cookie" {
			t.Errorf("unexpected header %q after the fixed set", f.Name)
		}
		cookies = append(cookies, f.Value)
	}
	slices.Sort(cookies)
	if !slices.Equal(cookies, []string{"__pus=one", "__puus=two"}) {
		t.Errorf("cookies %v", cookies)
	}
}

func TestHTTP1HeaderOrderAndGzip(t *testing.T) {
	ln, cert := localTLS(t, "http/1.1")
	lines := make(chan []string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		br := bufio.NewReader(conn)
		var got []string
		length := 0
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimRight(line, "\r\n")
			if line == "" {
				break
			}
			fmt.Sscanf(line, "Content-Length: %d", &length)
			got = append(got, line)
		}
		io.CopyN(io.Discard, br, int64(length))
		var zb bytes.Buffer
		zw := gzip.NewWriter(&zb)
		io.WriteString(zw, `{"code":0,"data":{"via":"gzip"}}`)
		zw.Close()
		fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Encoding: gzip\r\nContent-Length: %d\r\n\r\n", zb.Len())
		conn.Write(zb.Bytes())
		lines <- got
	}()
	c := trustedClient(t, cert)
	out, err := c.DoJSON("POST", "https://"+ln.Addr().String()+"/1/clouddrive/file/download", nil, map[string]any{"fids": []string{}})
	if err != nil {
		t.Fatal(err)
	}
	if via := out["data"].(map[string]any)["via"]; via != "gzip" {
		t.Errorf("gzip response decoded to %v", out)
	}
	got := <-lines
	want := []string{"Host: " + ln.Addr().String(), "Connection: keep-alive"}
	for _, h := range wantAPIHeaders {
		want = append(want, http.CanonicalHeaderKey(h[0])+": "+h[1])
	}
	want = append(want, "Cookie: ")
	got = got[1:] // request line
	if len(got) != len(want) {
		t.Fatalf("headers %q", got)
	}
	for i := range want {
		if !strings.HasPrefix(strings.ToLower(got[i]), strings.ToLower(want[i])) {
			t.Errorf("header %d: %q, want %q", i, got[i], want[i])
		}
	}
}

// Whatever a caller sets, a request on the session transport carries the
// session User-Agent, and a body the caller did not ask to have encoded is
// passed through as sent (the CDN path).
func TestSessionTransportUAAndIdentity(t *testing.T) {
	var zb bytes.Buffer
	zw := gzip.NewWriter(&zb)
	io.WriteString(zw, "stored compressed")
	zw.Close()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.UserAgent() != device.SessionUA {
			t.Errorf("%s UA=%q", r.URL.Path, r.UserAgent())
		}
		if ae := r.Header.Get("Accept-Encoding"); ae != r.URL.Query().Get("ae") {
			t.Errorf("Accept-Encoding=%q, want the caller's %q", ae, r.URL.Query().Get("ae"))
		}
		w.Header().Set("Content-Encoding", "gzip")
		w.Write(zb.Bytes())
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	hc := &http.Client{Transport: trustedTransport(t, srv), Timeout: 5 * time.Second}
	for _, ae := range []string{"", "identity", "gzip, deflate, br"} {
		req, _ := http.NewRequest("GET", srv.URL+"/?ae="+url.QueryEscape(ae), nil)
		req.Header.Set("User-Agent", "Go-http-client/1.1")
		if ae != "" {
			req.Header.Set("Accept-Encoding", ae)
		}
		resp, err := hc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		want, decoded := zb.Bytes(), false
		if strings.Contains(ae, "gzip") {
			want, decoded = []byte("stored compressed"), true
		}
		if !bytes.Equal(body, want) || resp.Uncompressed != decoded {
			t.Errorf("Accept-Encoding %q: decoded=%v body=%q", ae, resp.Uncompressed, body)
		}
	}
}

func TestDecodeBody(t *testing.T) {
	const text = "response body"
	var gz, zl, raw bytes.Buffer
	w1 := gzip.NewWriter(&gz)
	w2 := zlib.NewWriter(&zl)
	w3, _ := flate.NewWriter(&raw, flate.DefaultCompression)
	for _, w := range []io.WriteCloser{w1, w2, w3} {
		io.WriteString(w, text)
		w.Close()
	}
	for _, tc := range []struct {
		coding string
		data   []byte
	}{{"gzip", gz.Bytes()}, {"br", brotliBytes(text)}, {"deflate", zl.Bytes()}, {"deflate", raw.Bytes()}} {
		req, _ := http.NewRequest("GET", "https://pan.quark.cn/", nil)
		req.Header.Set("Accept-Encoding", device.AcceptEncoding)
		resp := &http.Response{
			StatusCode: 200, Request: req, ContentLength: int64(len(tc.data)),
			Header: http.Header{"Content-Encoding": {tc.coding}, "Content-Length": {fmt.Sprint(len(tc.data))}},
			Body:   io.NopCloser(bytes.NewReader(tc.data)),
		}
		decodeBody(resp)
		got, err := io.ReadAll(resp.Body)
		if err != nil || string(got) != text {
			t.Errorf("%s: %q, %v", tc.coding, got, err)
		}
		if resp.Header.Get("Content-Encoding") != "" || resp.ContentLength != -1 || !resp.Uncompressed {
			t.Errorf("%s: response still described as encoded", tc.coding)
		}
	}
}

// A host remembered as HTTP/1.1 whose server now selects HTTP/2 moves over
// without failing the request.
func TestBrowserTransportFollowsServerProtocol(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		fmt.Fprintf(w, "%s:%s", r.Proto, body)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	tr := trustedTransport(t, srv)
	tr.h1Hosts.Store(strings.TrimPrefix(srv.URL, "https://"), true)
	hc := &http.Client{Transport: tr, Timeout: 5 * time.Second}
	resp, err := hc.Post(srv.URL, "text/plain", strings.NewReader("payload"))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "HTTP/2.0:payload" {
		t.Errorf("body=%q", body)
	}
}
