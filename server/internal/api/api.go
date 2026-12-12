// Package api serves the session-protected JSON API and the embedded browser application.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"path"
	"strconv"
	"strings"

	"webshare-download-queue/internal/auth"
	"webshare-download-queue/internal/queue"
	"webshare-download-queue/internal/source"
)

type endpoint func(http.ResponseWriter, *http.Request) error

func reply(w http.ResponseWriter, status int, v any) error {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if v == nil {
		return nil
	}
	return json.NewEncoder(w).Encode(v)
}

func body(w http.ResponseWriter, r *http.Request, v any) error {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(v); err != nil {
		return fmt.Errorf("%w: invalid JSON", queue.ErrInvalid)
	}
	if decoder.Decode(new(any)) != io.EOF {
		return fmt.Errorf("%w: expected one JSON object", queue.ErrInvalid)
	}
	return nil
}

var errUpstream = errors.New("file metadata service unavailable")

func handleError(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	message := err.Error()
	switch {
	case errors.Is(err, queue.ErrInvalid), errors.Is(err, source.ErrPermanent):
		code = 400
	case errors.Is(err, auth.ErrPassword), errors.Is(err, auth.ErrUnauthorized):
		code = 401
	case errors.Is(err, queue.ErrNotFound):
		code = 404
	case errors.Is(err, queue.ErrConflict):
		code = 409
	case errors.Is(err, auth.ErrLimited):
		code = 429
		w.Header().Set("Retry-After", "60")
	case errors.Is(err, errUpstream):
		code = 502
		message = errUpstream.Error()
		slog.Warn("file metadata lookup failed", "error", err)
	default:
		message = "internal server error"
		slog.Error("request failed", "error", err)
	}
	if e := reply(w, code, map[string]string{"error": message}); e != nil {
		slog.Warn("write error response", "error", e)
	}
}

func id(r *http.Request) (int64, error) {
	n, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("%w: invalid id", queue.ErrInvalid)
	}
	return n, nil
}

// New constructs the HTTP handler. Lookups and static files can be substituted in tests.
func New(store queue.Store, m *queue.Manager, s *auth.Service, sources source.Registry, assets fs.FS) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /up", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
	api := http.NewServeMux()
	on := func(pattern string, h endpoint) {
		api.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if err := h(w, r); err != nil {
				handleError(w, err)
			}
		})
	}
	session := map[string]bool{"authenticated": true}
	on("POST /api/session", func(w http.ResponseWriter, r *http.Request) error {
		var data struct {
			Password string
			Remember bool
		}
		if err := body(w, r, &data); err != nil {
			return err
		}
		if err := s.Login(w, r, data.Password, data.Remember); err != nil {
			return err
		}
		return reply(w, 200, session)
	})
	on("GET /api/session", func(w http.ResponseWriter, _ *http.Request) error { return reply(w, 200, session) })
	on("DELETE /api/session", func(w http.ResponseWriter, r *http.Request) error {
		if err := s.Logout(w, r); err != nil {
			return err
		}
		return reply(w, 204, nil)
	})
	on("GET /api/paths", func(w http.ResponseWriter, r *http.Request) error {
		items, err := store.Paths(r.Context())
		if err != nil {
			return err
		}
		return reply(w, 200, items)
	})
	savePath := func(w http.ResponseWriter, r *http.Request) error {
		var key int64
		var err error
		status := 201
		if r.Method == "PATCH" {
			key, err = id(r)
			if err != nil {
				return err
			}
			status = 200
		}
		var data struct{ Name, Path string }
		if err = body(w, r, &data); err != nil {
			return err
		}
		p, err := store.SavePath(r.Context(), key, data.Name, data.Path)
		if err != nil {
			return err
		}
		return reply(w, status, p)
	}
	on("POST /api/paths", savePath)
	on("PATCH /api/paths/{id}", savePath)
	mutate := func(f func(context.Context, int64) error) endpoint {
		return func(w http.ResponseWriter, r *http.Request) error {
			n, err := id(r)
			if err != nil {
				return err
			}
			if err = f(r.Context(), n); err != nil {
				return err
			}
			return reply(w, 204, nil)
		}
	}
	on("DELETE /api/paths/{id}", mutate(store.DeletePath))
	on("DELETE /api/downloads/completed", func(w http.ResponseWriter, r *http.Request) error {
		if err := store.ClearCompleted(r.Context()); err != nil {
			return err
		}
		return reply(w, 204, nil)
	})
	on("DELETE /api/downloads/{id}", mutate(m.Remove))
	on("POST /api/downloads/{id}/requeue", mutate(store.Requeue))
	on("GET /api/downloads", func(w http.ResponseWriter, r *http.Request) error {
		items, err := m.List(r.Context())
		if err != nil {
			return err
		}
		return reply(w, 200, items)
	})
	on("POST /api/downloads", func(w http.ResponseWriter, r *http.Request) error {
		var data struct {
			URL    string
			PathID int64 `json:"pathId"`
		}
		if err := body(w, r, &data); err != nil {
			return err
		}
		file, err := sources.Parse(data.URL)
		if err != nil {
			return err
		}
		if data.PathID <= 0 {
			return fmt.Errorf("%w: choose a destination", queue.ErrInvalid)
		}
		meta, err := file.Info(r.Context())
		if err != nil {
			if errors.Is(err, source.ErrPermanent) {
				return err
			}
			return fmt.Errorf("%w: %w", errUpstream, err)
		}
		n, err := store.Add(r.Context(), file.Host, file.Ident, data.URL, meta.Name, meta.Size, data.PathID)
		if err != nil {
			return err
		}
		return reply(w, 201, map[string]int64{"id": n})
	})
	guard := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != "POST" || r.URL.Path != "/api/session" {
			if err := s.Check(w, r); err != nil {
				handleError(w, err)
				return
			}
		}
		api.ServeHTTP(w, r)
	})
	mux.Handle("/api/", guard)
	mux.Handle("/api", guard)
	if assets != nil {
		static := http.FileServerFS(assets)
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" && r.Method != "HEAD" {
				w.Header().Set("Allow", "GET, HEAD")
				w.WriteHeader(405)
				return
			}
			name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
			if name != "" {
				if _, err := fs.Stat(assets, name); errors.Is(err, fs.ErrNotExist) && path.Ext(name) == "" {
					r.URL.Path = "/"
				}
			}
			static.ServeHTTP(w, r)
		})
	}
	return http.NewCrossOriginProtection().Handler(mux)
}
