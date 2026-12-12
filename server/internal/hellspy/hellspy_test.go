package hellspy

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"webshare-download-queue/internal/source"
)

func TestRejectInvalidPages(t *testing.T) {
	sources := source.Registry{"hellspy.to": Client{}}
	for _, raw := range []string{
		"https://hellspy.to.example/video/84864e299028473a/1",
		"https://user@hellspy.to/video/84864e299028473a/1",
		"http://hellspy.to/video/84864e299028473a/1",
		"https://hellspy.to:8080/video/84864e299028473a/1",
		"https://hellspy.to/video/84864e299028473a",
		"https://hellspy.to/video/84864e299028473a/1/extra",
		"https://hellspy.to/video/84864e299028473a%2f1",
		"https://hellspy.to/video/84864e299028473a/not-an-id",
	} {
		if _, err := sources.Parse(raw); !errors.Is(err, source.ErrPermanent) {
			t.Errorf("Parse(%q): %v", raw, err)
		}
	}
}

func TestProviderErrors(t *testing.T) {
	for _, tc := range []struct {
		name, body, location string
		status               int
		permanent            bool
	}{
		{"missing", "", "", 404, true},
		{"busy", "", "", 503, false},
		{"unknown size", `{"filename":"clip.mp4"}`, "", 200, false},
		{"negative size", `{"filename":"clip.mp4","size":-1}`, "", 200, false},
		{"unsafe filename", `{"filename":"../clip.mp4","size":1}`, "", 200, true},
		{"unsafe redirect", "", "https://onecdn1.net.invalid/signed?token=secret", 302, false},
		{"insecure redirect", "", "http://cdn.onecdn1.net/signed?token=secret", 302, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.location != "" {
					w.Header().Set("Location", tc.location)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer s.Close()
			c := Client{BaseURL: s.URL}
			const ident = "2461091/84864e299028473a"
			var err error
			if tc.location == "" {
				_, err = c.Info(t.Context(), ident)
			} else {
				_, err = c.Link(t.Context(), ident)
			}
			if err == nil || errors.Is(err, source.ErrPermanent) != tc.permanent || strings.Contains(err.Error(), "secret") {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}
