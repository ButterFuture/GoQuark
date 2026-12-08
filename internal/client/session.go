package client

import (
	"bufio"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"io"
	"net/http"
	"strings"

	"github.com/andybalholm/brotli"
	fhttp "github.com/bogdanfinn/fhttp"

	"github.com/ButterFuture/GoQuark/internal/device"
)

// sessionRequest is req as the session sends it: the session User-Agent
// whatever the caller set, and the client's header order.
func sessionRequest(req *http.Request) *fhttp.Request {
	h := make(fhttp.Header, len(req.Header)+3)
	for k, v := range req.Header {
		h[k] = append([]string(nil), v...)
	}
	h.Set("User-Agent", device.SessionUA)
	if _, ok := h["Connection"]; !ok && !req.Close {
		h.Set("Connection", "keep-alive") // HTTP/1.1 only; HTTP/2 drops it
	}
	h[fhttp.HeaderOrderKey] = headerOrder
	h[fhttp.PHeaderOrderKey] = h2PseudoOrder
	out := &fhttp.Request{
		Method: req.Method, URL: req.URL, Host: req.Host,
		Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: h, Body: req.Body, GetBody: req.GetBody,
		ContentLength: req.ContentLength, TransferEncoding: req.TransferEncoding,
		Close: req.Close, Trailer: fhttp.Header(req.Trailer),
	}
	return out.WithContext(req.Context())
}

func sessionResponse(resp *fhttp.Response, req *http.Request) *http.Response {
	out := &http.Response{
		Status: resp.Status, StatusCode: resp.StatusCode,
		Proto: resp.Proto, ProtoMajor: resp.ProtoMajor, ProtoMinor: resp.ProtoMinor,
		Header: http.Header(resp.Header), Body: resp.Body,
		ContentLength: resp.ContentLength, TransferEncoding: resp.TransferEncoding,
		Close: resp.Close, Uncompressed: resp.Uncompressed,
		Trailer: http.Header(resp.Trailer), Request: req,
	}
	decodeBody(out)
	return out
}

// decodeBody undoes the content coding of a response to a request that named
// codings itself. A request without Accept-Encoding, or with identity (the
// CDN), keeps its body as sent.
func decodeBody(resp *http.Response) {
	asked := strings.ToLower(resp.Request.Header.Get("Accept-Encoding"))
	coding := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Encoding")))
	if asked == "" || asked == "identity" || resp.Request.Method == http.MethodHead ||
		resp.ContentLength == 0 || resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusNotModified {
		return
	}
	var open func(io.Reader) (io.Reader, error)
	switch coding {
	case "gzip", "x-gzip":
		open = func(r io.Reader) (io.Reader, error) { return gzip.NewReader(r) }
	case "br":
		open = func(r io.Reader) (io.Reader, error) { return brotli.NewReader(r), nil }
	case "deflate":
		open = inflate
	default:
		return
	}
	resp.Body = &decodedBody{src: resp.Body, open: open}
	resp.Header.Del("Content-Encoding")
	resp.Header.Del("Content-Length")
	resp.ContentLength = -1
	resp.Uncompressed = true
}

// inflate accepts both forms servers send as "deflate": zlib-wrapped, as the
// RFC says, and the bare stream.
func inflate(r io.Reader) (io.Reader, error) {
	br := bufio.NewReader(r)
	if b, err := br.Peek(2); err == nil && b[0]&0x0f == 8 && (uint16(b[0])<<8|uint16(b[1]))%31 == 0 {
		return zlib.NewReader(br)
	}
	return flate.NewReader(br), nil
}

// decodedBody opens its decoder on the first Read, so RoundTrip never waits
// for body bytes.
type decodedBody struct {
	src  io.ReadCloser
	open func(io.Reader) (io.Reader, error)
	r    io.Reader
	err  error
}

func (b *decodedBody) Read(p []byte) (int, error) {
	if b.r == nil && b.err == nil {
		b.r, b.err = b.open(b.src)
	}
	if b.err != nil {
		return 0, b.err
	}
	return b.r.Read(p)
}

func (b *decodedBody) Close() error { return b.src.Close() }
