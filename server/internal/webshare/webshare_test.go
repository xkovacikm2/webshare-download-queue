package webshare

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"webshare-download-queue/internal/source"
)

func TestParseURL(t *testing.T) {
	sources := source.Registry{"webshare.cz": Client{}}
	for _, raw := range []string{
		"https://webshare.cz/#/file/79F5Ly13z1/a-file",
		"https://www.webshare.cz/#/file/79F5Ly13z1",
	} {
		file, err := sources.Parse(raw)
		if err != nil || file.Ident != "79F5Ly13z1" {
			t.Errorf("Parse(%q) = %q, %v", raw, file.Ident, err)
		}
	}
	for _, raw := range []string{
		"https://webshare.cz.invalid/#/file/a/b", "https://webshare.cz@evil.invalid/#/file/a/b",
		"https://name@webshare.cz/#/file/a/b", "https://webshare.cz:123/#/file/a/b",
		"https://webshare.cz/#/file//slug", "https://webshare.cz/#/file/a-b/slug",
		"https://webshare.cz/#/file/a%2Fb/slug", "https://webshare.cz/file/a/slug",
		"file://webshare.cz/#/file/a/slug",
	} {
		if _, err := sources.Parse(raw); err == nil {
			t.Errorf("accepted invalid URL %q", raw)
		}
	}
}

func TestAnonymousRequests(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.PostFormValue("ident") != "ok1" {
			t.Errorf("unexpected request %s %s ident=%q", r.Method, r.URL, r.PostFormValue("ident"))
		}
		switch r.URL.Path {
		case "/api/file_info/":
			_, _ = fmt.Fprint(w, `<response><status>OK</status><name>A &amp; B.zip</name><size>65</size><password>0</password><removed>0</removed><available>1</available></response>`)
		case "/api/file_link/":
			for key, value := range map[string]string{"force_https": "1", "download_type": "file_download", "wst": "", "password": ""} {
				if got := r.PostForm[key]; len(got) != 1 || got[0] != value {
					t.Errorf("unexpected form field %s=%v", key, got)
				}
			}
			if r.PostFormValue("device_uuid") == "" {
				t.Error("missing device_uuid")
			}
			_, _ = fmt.Fprint(w, `<response><status>OK</status><link>https://free.1.dl.wsfiles.cz/abc?x=1&amp;y=2</link></response>`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := Client{BaseURL: srv.URL}
	info, err := c.Info(t.Context(), "ok1")
	if err != nil || info != (source.Info{Name: "A & B.zip", Size: 65}) {
		t.Fatalf("Info = %#v, %v", info, err)
	}
	if link, err := c.Link(t.Context(), "ok1"); err != nil || link != "https://free.1.dl.wsfiles.cz/abc?x=1&y=2" {
		t.Errorf("Link = %q, %v", link, err)
	}
}

func TestClassifyServiceErrors(t *testing.T) {
	for _, tc := range []struct {
		name      string
		status    int
		body      string
		permanent bool
	}{
		{"missing", 200, "<status>FATAL</status><code>FILE_INFO_FATAL_1</code><message>File not found.</message>", true},
		{"password", 200, "<status>OK</status><password>1</password>", true},
		{"removed", 200, "<status>OK</status><removed>1</removed>", true},
		{"unavailable", 200, "<status>OK</status><available>0</available>", false},
		{"serverBusy", 200, "<status>FATAL</status><message>Servers are busy</message>", false},
		{"rateLimit", 429, "", false},
		{"badGateway", 502, "", false},
		{"malformed", 200, "<status>OK", false},
		{"negativeSize", 200, "<status>OK</status><size>-5</size><name>test</name>", false},
		{"absentSize", 200, "<status>OK</status><name>ok.bin</name>", false},
		{"unsafeName", 200, "<status>OK</status><size>1</size><name>../escape</name>", true},
		{"unsafeWindowsName", 200, `<status>OK</status><size>1</size><name>bad\name</name>`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprintf(w, "<response>%s</response>", tc.body)
			}))
			defer s.Close()
			_, err := (Client{BaseURL: s.URL}).Info(t.Context(), "test1")
			if err == nil || errors.Is(err, source.ErrPermanent) != tc.permanent {
				t.Fatalf("expected permanent=%v, got %v", tc.permanent, err)
			}
		})
	}
}

func TestLinkRejectsUnsafeTargets(t *testing.T) {
	for _, link := range []string{"file:///etc/hosts", "http://127.0.0.1:25/", "https://wsfiles.cz.invalid/", "https://user@files.wsfiles.cz/x", "http://files.wsfiles.cz/x", "/relative/file", "https://wsfiles.cz:123/x"} {
		t.Run(link, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprintf(w, "<response><status>OK</status><link>%s</link></response>", link)
			}))
			defer s.Close()
			_, err := (Client{BaseURL: s.URL}).Link(t.Context(), "test1")
			if err == nil {
				t.Error("accepted unsafe link")
			}
		})
	}
}

func TestServiceHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	s := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Error(err)
		}
		cancel()
		<-r.Context().Done()
	}))
	defer s.Close()
	defer cancel()
	_, err := (Client{BaseURL: s.URL}).Link(ctx, "ok1")
	if !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "device_uuid") {
		t.Fatalf("unexpected cancellation result: %v", err)
	}
}
