package downloader

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFetchPublishesCompleteFile(t *testing.T) {
	data := bytes.Repeat([]byte{0, 1, 2, 3}, 48*1024)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.Header.Get("Range") != "" {
			t.Errorf("unexpected %s with Range=%q", r.Method, r.Header.Get("Range"))
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(data)
	}))
	defer s.Close()
	dir := t.TempDir()
	part, final := filepath.Join(dir, "job.part"), filepath.Join(dir, "job.bin")
	if err := os.WriteFile(part, []byte("stale partial"), 0600); err != nil {
		t.Fatal(err)
	}
	var last int64
	err := Fetch(t.Context(), s.URL, part, final, int64(len(data)), time.Second, func(n int64) {
		if n <= last || n > int64(len(data)) {
			t.Errorf("invalid progress %d after %d", n, last)
		}
		last = n
	})
	got, readErr := os.ReadFile(final)
	if err != nil || readErr != nil || !bytes.Equal(got, data) || last != int64(len(data)) {
		t.Fatalf("Fetch err=%v readErr=%v length=%d last=%d", err, readErr, len(got), last)
	}
	if _, err := os.Stat(part); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("partial remains: %v", err)
	}
}

func TestFetchRejectsBadResponses(t *testing.T) {
	for _, tc := range []struct {
		name               string
		status             int
		mime, length, body string
		size               int64
	}{
		{"redirect", 302, "", "", "", 0},
		{"notFound", 404, "", "", "x", 1},
		{"range", 206, "", "", "x", 1},
		{"htmlType", 200, "text/html; charset=utf-8", "", "abc", 3},
		{"htmlBody", 200, "application/octet-stream", "", "<!doctype html><p>oops", 22},
		{"lyingHeader", 200, "", "10", "abc", 3},
		{"cutOff", 200, "", "10", "abc", 10},
		{"shortChunked", 200, "", "", "xx", 3},
		{"longChunked", 200, "", "", "xx", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/" {
					t.Error("followed redirect")
				}
				if tc.mime != "" {
					w.Header().Set("Content-Type", tc.mime)
				}
				if tc.length != "" {
					w.Header().Set("Content-Length", tc.length)
				}
				w.Header().Set("Location", "/elsewhere")
				w.WriteHeader(tc.status)
				w.(http.Flusher).Flush()
				_, _ = fmt.Fprint(w, tc.body)
			}))
			defer s.Close()
			dir := t.TempDir()
			part, final := filepath.Join(dir, "1.part"), filepath.Join(dir, "1.bin")
			if err := Fetch(t.Context(), s.URL, part, final, tc.size, time.Second, nil); err == nil {
				t.Fatal("accepted invalid response")
			}
			assertEmpty(t, dir)
		})
	}
}

func TestFetchTimesOutIdleConnection(t *testing.T) {
	for _, sendHeaders := range []bool{false, true} {
		t.Run(fmt.Sprint(sendHeaders), func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if sendHeaders {
					w.Header().Set("Content-Length", "10")
					_, _ = fmt.Fprint(w, "a")
					w.(http.Flusher).Flush()
				}
				<-r.Context().Done()
			}))
			defer s.Close()
			dir := t.TempDir()
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			err := Fetch(ctx, s.URL, filepath.Join(dir, "p"), filepath.Join(dir, "f"), 10, 100*time.Millisecond, nil)
			if err == nil || ctx.Err() != nil {
				t.Fatalf("idle timeout did not fire: %v (parent %v)", err, ctx.Err())
			}
			assertEmpty(t, dir)
		})
	}
}

func TestFetchCancelsInProgress(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = fmt.Fprint(w, "x")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer s.Close()
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := Fetch(ctx, s.URL, filepath.Join(dir, "p"), filepath.Join(dir, "f"), 10, time.Second, func(int64) { cancel() })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Fetch after cancel = %v", err)
	}
	assertEmpty(t, dir)
}

func assertEmpty(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("unexpected files %v, err %v", entries, err)
	}
}
