package main

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestFixtures(t *testing.T) {
	s := httptest.NewUnstartedServer(nil)
	base := "http://" + s.Listener.Addr().String()
	s.Config.Handler = handler(base, 1024, 256, time.Millisecond)
	s.Start()
	defer s.Close()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, tc := range []struct {
		id, name string
		status   int
		good     bool
	}{
		{"ok1", "ok1.bin", 200, true}, {"slow2", "slow2.bin", 200, true}, {"truncate1", "truncate1.bin", 200, false}, {"redirect1", "redirect1.bin", 302, false}, {"http4041", "http4041.bin", 404, false},
		{"clash1", "clash.bin", 200, true}, {"clash2", "clash.bin", 200, true}, {"truncate1", "truncate1.bin", 200, false},
	} {
		t.Run(tc.id, func(t *testing.T) {
			var response struct {
				Status string `xml:"status"`
				Name   string `xml:"name"`
				Size   int64  `xml:"size"`
				Link   string `xml:"link"`
			}
			post := func(operation string) {
				r, err := client.PostForm(base+"/api/"+operation+"/", url.Values{"ident": {tc.id}})
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = r.Body.Close() }()
				if err := xml.NewDecoder(r.Body).Decode(&response); err != nil {
					t.Fatal(err)
				}
			}
			post("file_info")
			if response.Status != "OK" || response.Name != tc.name || response.Size != 1024 {
				t.Errorf("unexpected metadata: %#v", response)
			}
			post("file_link")
			if !strings.HasPrefix(response.Link, base+"/") {
				t.Fatalf("unexpected link: %q", response.Link)
			}
			r, err := client.Get(response.Link)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = r.Body.Close() }()
			body, err := io.ReadAll(r.Body)
			if r.StatusCode != tc.status || (err == nil && len(body) == 1024) != tc.good {
				t.Fatalf("status=%d size=%d err=%v", r.StatusCode, len(body), err)
			}
		})
	}
	r, err := client.Get(base + "/stats")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Body.Close() }()
	var stats struct {
		Attempts  map[string]int `json:"attempts"`
		Active    int            `json:"active"`
		MaxActive int            `json:"maxActive"`
	}
	if err := json.NewDecoder(r.Body).Decode(&stats); err != nil || stats.Attempts["truncate1"] != 2 || stats.Active != 0 || stats.MaxActive != 1 {
		t.Errorf("unexpected stats %+v, %v", stats, err)
	}
}

func TestFixtureMissingAndStall(t *testing.T) {
	s := httptest.NewServer(handler("http://127.0.0.1:1", 1024, 256, time.Millisecond))
	defer s.Close()
	r, err := http.PostForm(s.URL+"/api/file_info/", url.Values{"ident": {"missing1"}})
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(r.Body)
	_ = r.Body.Close()
	if err != nil || !strings.Contains(string(body), "FATAL") {
		t.Errorf("missing fixture = %s, %v", body, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", s.URL+"/download/stall1", nil)
	if err != nil {
		t.Fatal(err)
	}
	r, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Body.Close() }()
	body, err = io.ReadAll(r.Body)
	if err == nil || len(body) == 0 || len(body) >= 1024 || ctx.Err() == nil {
		t.Errorf("expected a stalled partial response: %d bytes, %v", len(body), err)
	}
}

func TestLoopbackAddress(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:0", "localhost:8089", "[::1]:8100"} {
		if _, err := loopbackAddress(addr); err != nil {
			t.Errorf("%s: %v", addr, err)
		}
	}
	for _, addr := range []string{":8089", "0.0.0.0:8089", "[::]:8089", "example.com:8089"} {
		if _, err := loopbackAddress(addr); err == nil {
			t.Errorf("accepted non-loopback %s", addr)
		}
	}
}
