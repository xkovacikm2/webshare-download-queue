package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"webshare-download-queue/internal/auth"
	"webshare-download-queue/internal/dbtest"
	"webshare-download-queue/internal/hellspy"
	"webshare-download-queue/internal/queue"
	"webshare-download-queue/internal/source"
	"webshare-download-queue/internal/webshare"
)

type fixtureMetadata struct{ source.Strategy }

func (fixtureMetadata) Info(context.Context, string) (source.Info, error) {
	return source.Info{Name: "example", Size: 10}, nil
}

func TestSessionAndQueueAPI(t *testing.T) {
	pool := dbtest.Pool(t)
	store := queue.Store{DB: pool}
	m := queue.NewManager(store, t.TempDir(), 2, nil, nil)
	authn := auth.New(pool, "test-password", []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")})
	h := New(store, m, authn, source.Registry{
		"webshare.cz": fixtureMetadata{webshare.Client{}}, "hellspy.to": fixtureMetadata{hellspy.Client{}},
	}, fstest.MapFS{"index.html": {Data: []byte("queue UI")}})
	var cookie *http.Cookie
	req := func(method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.RemoteAddr = "127.0.0.1:1234"
		r.Header.Set("X-Forwarded-Proto", "https")
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: %d %s (wanted %d)", method, path, w.Code, w.Body, want)
		}
		return w
	}
	req("GET", "/up", "", 200)
	req("GET", "/api/downloads", "", 401)
	req("DELETE", "/api/downloads/completed", "", 401)
	if !strings.Contains(req("GET", "/another/spa/route", "", 200).Body.String(), "queue UI") {
		t.Fatal("missing SPA")
	}
	login := req("POST", "/api/session", `{"password":"test-password","remember":true}`, 200)
	cookie = login.Result().Cookies()[0]
	if !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteLaxMode || cookie.MaxAge != 30*24*3600 {
		t.Fatalf("invalid cookie flags or lifetime")
	}
	sum := sha256.Sum256([]byte(cookie.Value))
	if _, err := pool.Exec(t.Context(), "UPDATE sessions SET refreshed_at=now()-interval '2 hours' WHERE token_hash=$1", hex.EncodeToString(sum[:])); err != nil {
		t.Fatal(err)
	}
	if len(req("GET", "/api/session", "", 200).Result().Cookies()) != 1 || len(req("GET", "/api/session", "", 200).Result().Cookies()) != 0 {
		t.Fatal("sliding session should refresh only once per hour")
	}
	req("POST", "/api/paths", `{"name":"books","path":"/upload/books"}`, 201)
	req("POST", "/api/downloads", `{"url":"https://other.invalid/file","pathId":1}`, 400)
	const add = `{"url":"https://webshare.cz/#/file/test1/example","pathId":1}`
	req("POST", "/api/downloads", add, 201)
	req("POST", "/api/downloads", add, 409)
	const hellspy = `{"url":"https://hellspy.to/video/84864e299028473a/2461091","pathId":1}`
	req("POST", "/api/downloads", hellspy, 201)
	req("POST", "/api/downloads", hellspy, 409)
	// Both queued files also have a previous successful delivery.
	if _, err := pool.Exec(t.Context(), `INSERT INTO downloads(ident,source_host,source_url,name,size_bytes,path_id,status)
		SELECT ident,source_host,source_url,name,size_bytes,path_id,'completed' FROM downloads`); err != nil {
		t.Fatal(err)
	}
	req("DELETE", "/api/downloads/completed", "", 204)
	req("DELETE", "/api/downloads/completed", "", 204)
	items, err := store.List(t.Context())
	if err != nil || len(items) != 2 || items[1].SourceURL != "https://hellspy.to/video/84864e299028473a/2461091" {
		t.Fatalf("queued sources: %+v, %v", items, err)
	}
	req("DELETE", "/api/downloads/"+strconv.FormatInt(items[1].ID, 10), "", 204)
	req("DELETE", "/api/paths/1", "", 409)
	req("POST", "/api/downloads/1/requeue", "", 409)
	req("DELETE", "/api/downloads/1", "", 204)
	req("PATCH", "/api/paths/1", `{"name":"audio","path":"/upload/audio"}`, 200)
	req("DELETE", "/api/paths/1", "", 204)
	req("DELETE", "/api/session", "", 204)
	req("GET", "/api/session", "", 401)
	normal := req("POST", "/api/session", `{"password":"test-password"}`, 200)
	cookie = normal.Result().Cookies()[0]
	if cookie.MaxAge != 0 || !cookie.Expires.IsZero() {
		t.Fatal("session cookie persisted")
	}
	var expiry time.Time
	if err := pool.QueryRow(t.Context(), "SELECT expires_at FROM sessions").Scan(&expiry); err != nil || time.Until(expiry) < 23*time.Hour || time.Until(expiry) > 24*time.Hour {
		t.Fatalf("session expiry: %v %v", expiry, err)
	}
	if _, err := pool.Exec(t.Context(), "UPDATE sessions SET expires_at=now()-interval '1 minute'"); err != nil {
		t.Fatal(err)
	}
	req("GET", "/api/session", "", 401)
}

func TestLoginProtection(t *testing.T) {
	pool := dbtest.Pool(t)
	h := New(queue.Store{DB: pool}, nil, auth.New(pool, "valid", nil), nil, nil)
	for i := range 6 {
		r := httptest.NewRequest("POST", "/api/session", strings.NewReader(`{"password":"bad"}`))
		r.Header.Set("X-Forwarded-For", string(rune('a'+i))+".invalid")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if (i < 5 && w.Code != 401) || (i == 5 && w.Code != 429) {
			t.Fatalf("attempt %d: %d", i+1, w.Code)
		}
	}
	r := httptest.NewRequest("POST", "/api/session", strings.NewReader(`{"password":"valid"}`))
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatalf("cross-origin login: %d", w.Code)
	}
}
