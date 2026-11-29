// Command fakeshare serves a loopback-only deterministic Webshare fixture for E2E tests.
package main

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"log"
	"math/rand"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

var identPattern = regexp.MustCompile(`^[A-Za-z0-9]+$`)

type fixture struct {
	name string
	size int64
	kind string
}

func lookup(id string, size int64) fixture {
	switch {
	case strings.HasPrefix(id, "missing"):
		return fixture{kind: "missing"}
	case strings.HasPrefix(id, "http404"):
		return fixture{name: id + ".bin", size: size, kind: "http404"}
	case strings.HasPrefix(id, "redirect"):
		return fixture{name: id + ".bin", size: size, kind: "redirect"}
	case strings.HasPrefix(id, "truncate"):
		return fixture{name: id + ".bin", size: size, kind: "truncate"}
	case strings.HasPrefix(id, "stall"):
		return fixture{name: id + ".bin", size: size, kind: "stall"}
	case strings.HasPrefix(id, "slow"):
		return fixture{name: id + ".bin", size: size, kind: "slow"}
	case strings.HasPrefix(id, "clash"):
		return fixture{name: "clash.bin", size: size, kind: "ok"}
	default:
		return fixture{name: id + ".bin", size: size, kind: "ok"}
	}
}

type stats struct {
	mu        sync.Mutex
	attempts  map[string]int
	active    int
	maxActive int
}

type xmlResponse struct {
	XMLName   xml.Name `xml:"response"`
	Status    string   `xml:"status"`
	Code      string   `xml:"code,omitempty"`
	Message   string   `xml:"message,omitempty"`
	Name      string   `xml:"name,omitempty"`
	Size      int64    `xml:"size,omitempty"`
	Available int      `xml:"available,omitempty"`
	Password  int      `xml:"password"`
	Removed   int      `xml:"removed"`
	Link      string   `xml:"link,omitempty"`
}

func writeXML(w http.ResponseWriter, value xmlResponse) {
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	_ = xml.NewEncoder(w).Encode(value)
}

func handler(base string, size int64, chunk int, delay time.Duration) http.Handler {
	s := &stats{attempts: make(map[string]int)}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/file_info/", func(w http.ResponseWriter, r *http.Request) {
		id := r.FormValue("ident")
		if !identPattern.MatchString(id) {
			writeXML(w, xmlResponse{Status: "FATAL", Code: "FILE_INFO_FATAL_1", Message: "File not found"})
			return
		}
		f := lookup(id, size)
		if f.kind == "missing" {
			writeXML(w, xmlResponse{Status: "FATAL", Code: "FILE_INFO_FATAL_1", Message: "File not found"})
			return
		}
		writeXML(w, xmlResponse{Status: "OK", Name: f.name, Size: f.size, Available: 1})
	})
	mux.HandleFunc("POST /api/file_link/", func(w http.ResponseWriter, r *http.Request) {
		id := r.FormValue("ident")
		if !identPattern.MatchString(id) {
			writeXML(w, xmlResponse{Status: "FATAL", Code: "FILE_LINK_FATAL_1", Message: "File not found"})
			return
		}
		f := lookup(id, size)
		if f.kind == "missing" {
			writeXML(w, xmlResponse{Status: "FATAL", Code: "FILE_LINK_FATAL_1", Message: "File not found"})
			return
		}
		s.mu.Lock()
		s.attempts[id]++
		s.mu.Unlock()
		writeXML(w, xmlResponse{Status: "OK", Link: base + "/download/" + url.PathEscape(id)})
	})
	mux.HandleFunc("GET /stats", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"attempts": s.attempts, "active": s.active, "maxActive": s.maxActive})
	})
	mux.HandleFunc("GET /download/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		f := lookup(id, size)
		if f.kind == "missing" || f.kind == "http404" {
			http.NotFound(w, r)
			return
		}
		if f.kind == "redirect" {
			http.Redirect(w, r, "/error", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.FormatInt(f.size, 10))
		s.mu.Lock()
		s.active++
		if s.active > s.maxActive {
			s.maxActive = s.active
		}
		s.mu.Unlock()
		defer func() { s.mu.Lock(); s.active--; s.mu.Unlock() }()
		remaining := f.size
		if f.kind == "truncate" {
			remaining /= 2
		}
		buf := make([]byte, chunk)
		random := rand.New(rand.NewSource(42))
		for remaining > 0 {
			n := int64(len(buf))
			if n > remaining {
				n = remaining
			}
			if _, err := random.Read(buf[:n]); err != nil {
				return
			}
			if _, err := w.Write(buf[:n]); err != nil {
				return
			}
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			remaining -= n
			if f.kind == "stall" {
				<-r.Context().Done()
				return
			}
			wait := delay
			if f.kind == "slow" && wait < 250*time.Millisecond {
				wait = 250 * time.Millisecond
			}
			if wait > 0 {
				timer := time.NewTimer(wait)
				select {
				case <-r.Context().Done():
					timer.Stop()
					return
				case <-timer.C:
				}
			}
		}
	})
	return mux
}

func loopbackAddress(value string) (string, error) {
	host, port, err := net.SplitHostPort(value)
	if err != nil {
		return "", err
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 0 || n > 65535 {
		return "", errors.New("invalid listen port")
	}
	if host == "localhost" {
		return net.JoinHostPort(host, port), nil
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil || !ip.IsLoopback() {
		return "", errors.New("fake server must bind to a loopback address")
	}
	return net.JoinHostPort(host, port), nil
}

func run(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("fakeshare", flag.ContinueOnError)
	addr := flags.String("addr", "127.0.0.1:8081", "loopback listen address")
	size := flags.Int64("size", 1024, "fixture file size in bytes")
	chunk := flags.Int("chunk", 256, "stream chunk size")
	delay := flags.Duration("delay", time.Millisecond, "delay between chunks")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *size < 1 || *chunk < 1 || *chunk > 1<<20 || *delay < 0 {
		return errors.New("size and chunk must be positive; delay cannot be negative")
	}
	address, err := loopbackAddress(*addr)
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return err
	}
	server := &http.Server{Handler: handler("http://"+listener.Addr().String(), *size, *chunk, *delay), ReadHeaderTimeout: 5 * time.Second}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	log.Printf("fake Webshare listening on %s", listener.Addr())
	select {
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return server.Shutdown(shutdown)
	case err := <-done:
		if err == http.ErrServerClosed {
			return nil
		}
		return err
	}
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
