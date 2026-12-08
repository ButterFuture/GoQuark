package api

import (
	"errors"
	"testing"
)

func TestDownloadAnswer(t *testing.T) {
	link := map[string]any{"download_url": " https://cdn.example/f ", "size": float64(42)}

	// The usual answer: a list with one entry.
	u, size, err := downloadAnswer(map[string]any{"code": float64(0), "data": []any{link}})
	if err != nil || u != "https://cdn.example/f" || size != 42 {
		t.Fatalf("got %q, %d, %v", u, size, err)
	}

	// A link is used even if the answer carries a code.
	u, _, err = downloadAnswer(map[string]any{"code": float64(23018), "message": "x", "data": []any{link}})
	if err != nil || u == "" {
		t.Fatalf("link with a code: got %q, %v", u, err)
	}

	// A refusal: a code, a message and nothing to download.
	for _, data := range []any{nil, []any{}, map[string]any{}} {
		_, _, err = downloadAnswer(map[string]any{"code": float64(23018), "message": "download file size limit", "data": data})
		var ce *CodeError
		if !errors.As(err, &ce) || ce.Code != 23018 || ce.Message != "download file size limit" {
			t.Fatalf("data %v: got %v, want *CodeError 23018", data, err)
		}
	}

	// No code and no data stays the plain error it was.
	_, _, err = downloadAnswer(map[string]any{"code": float64(0)})
	var ce *CodeError
	if err == nil || errors.As(err, &ce) {
		t.Fatalf("empty answer: got %v, want a plain error", err)
	}
}
