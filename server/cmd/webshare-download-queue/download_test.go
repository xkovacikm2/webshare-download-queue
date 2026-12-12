package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"webshare-download-queue/internal/queue"
	"webshare-download-queue/internal/source"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestDownloadUsesQueuedSourceURL(t *testing.T) {
	const api = "https://api.hellspy.to/gw/video/2461091/84864e299028473a"
	const cdn = "https://fixture.onecdn1.net/original?token=fixture"
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	links := 0
	http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		res := &http.Response{Request: r, StatusCode: 200, Header: make(http.Header), Body: http.NoBody}
		switch r.URL.String() {
		case api:
			res.Body = io.NopCloser(strings.NewReader(`{"filename":"fixture.avi","size":3}`))
		case api + "/download":
			links++
			res.StatusCode = 302
			res.Header.Set("Location", cdn)
		case cdn:
			res.ContentLength = 3
			res.Body = io.NopCloser(strings.NewReader("avi"))
		default:
			return nil, fmt.Errorf("unexpected request to %s", r.URL.Host)
		}
		return res, nil
	})
	sources := registeredSources("https://webshare.cz")
	const raw = "https://hellspy.to/video/84864e299028473a/2461091"
	file, err := sources.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	info, err := file.Info(t.Context())
	if err != nil || info.Name != "fixture.avi" || info.Size != 3 || links != 0 {
		t.Fatalf("metadata before dequeue: %+v, links=%d, err=%v", info, links, err)
	}
	dir := t.TempDir()
	final := filepath.Join(dir, "1.bin")
	job := queue.Download{SourceURL: raw, Ident: "not-used-to-route", SizeBytes: 3}
	fetch := queue.FetchFrom(sources)
	for range 2 {
		if err := fetch(t.Context(), job, final+".part", final, nil); err != nil {
			t.Fatal(err)
		}
	}
	if data, err := os.ReadFile(final); err != nil || string(data) != "avi" || links != 2 {
		t.Fatalf("staging: %q, links=%d, err=%v", data, links, err)
	}
	job.SourceURL = "https://not-registered.invalid/video/84864e299028473a/2461091"
	if err := fetch(t.Context(), job, final+".part", final, nil); !errors.Is(err, source.ErrPermanent) {
		t.Fatalf("unsupported queued URL: %v", err)
	}
}
