package download

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/ButterFuture/GoQuark/internal/client"
	"github.com/ButterFuture/GoQuark/internal/config"
	"github.com/ButterFuture/GoQuark/internal/device"
)

func TestPartitionThresholdAndLegacyResume(t *testing.T) {
	for _, tc := range []struct {
		name      string
		size      int
		legacy    bool
		multipart bool
	}{
		{"below 8MiB", (8 << 20) - 1, false, false},
		{"at 8MiB", 8 << 20, false, true},
		{"old multipart below 8MiB", 6 << 20, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := bytes.Repeat([]byte{7}, tc.size)
			var mu sync.Mutex
			var ranges []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.UserAgent() != device.SessionUA {
					t.Errorf("CDN UA=%q", r.UserAgent())
				}
				rg := r.Header.Get("Range")
				mu.Lock()
				ranges = append(ranges, rg)
				mu.Unlock()
				start, end := 0, len(data)-1
				if rg != "" {
					if _, err := fmt.Sscanf(rg, "bytes=%d-%d", &start, &end); err != nil {
						t.Error(err)
						return
					}
					w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
				}
				w.Header().Set("Content-Length", strconv.Itoa(end-start+1))
				if rg != "" {
					w.WriteHeader(206)
				}
				w.Write(data[start : end+1])
			}))
			defer srv.Close()
			dest := filepath.Join(t.TempDir(), "file")
			if tc.legacy {
				partial := make([]byte, tc.size)
				copy(partial, data[:4<<20])
				if err := os.WriteFile(dest, partial, 0o600); err != nil {
					t.Fatal(err)
				}
				pm := newPartMap(4<<20, int64(tc.size))
				pm.mark(0)
				if err := savePartMap(dest, pm); err != nil {
					t.Fatal(err)
				}
			}
			c := client.New(&config.Config{PartSize: 4 << 20})
			defer c.DownloadHTTP().CloseIdleConnections()
			if err := File(context.Background(), c, srv.URL, dest, Options{Resume: tc.legacy}); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(dest)
			if err != nil || !bytes.Equal(got, data) {
				t.Fatalf("download content wrong (len=%d): %v", len(got), err)
			}
			mu.Lock()
			defer mu.Unlock()
			var multipart bool
			for _, rg := range ranges[1:] {
				if rg != "" {
					multipart = true
				}
			}
			if multipart != tc.multipart {
				t.Errorf("requests=%v, multipart=%v want %v", ranges, multipart, tc.multipart)
			}
		})
	}
}

func TestSmallFileResumeAndIgnoredRange(t *testing.T) {
	for _, mode := range []string{"resume", "ignore", "wrong offset"} {
		t.Run(mode, func(t *testing.T) {
			data := []byte("the entire small file")
			const offset = 7
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Range") != "bytes=7-" {
					t.Errorf("resume Range=%q", r.Header.Get("Range"))
				}
				if mode == "ignore" {
					w.Write(data)
					return
				}
				start := offset
				if mode == "wrong offset" {
					start--
				}
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(data)-1, len(data)))
				w.WriteHeader(206)
				w.Write(data[start:])
			}))
			defer srv.Close()
			dest := filepath.Join(t.TempDir(), "file")
			if err := os.WriteFile(dest, data[:offset], 0o600); err != nil {
				t.Fatal(err)
			}
			err := singleAttempt(context.Background(), srv.Client(), srv.URL, "", dest, int64(len(data)), Options{Resume: true})
			got, _ := os.ReadFile(dest)
			if mode == "wrong offset" {
				if err == nil || !bytes.Equal(got, data[:offset]) {
					t.Fatalf("bad range modified file: %q err=%v", got, err)
				}
			} else if err != nil || !bytes.Equal(got, data) {
				t.Fatalf("resume=%q err=%v", got, err)
			}
		})
	}
}

func TestSingleStreamLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, strings.Repeat("x", 100)) }))
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "file")
	if err := singleAttempt(context.Background(), srv.Client(), srv.URL, "", dest, 10, Options{Limit: 10}); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(dest)
	if err != nil || st.Size() != 10 {
		t.Fatalf("limit: size=%v err=%v", st, err)
	}
}
