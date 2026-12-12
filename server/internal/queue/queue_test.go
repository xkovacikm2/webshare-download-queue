package queue

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"webshare-download-queue/internal/dbtest"
)

func TestPathsAndActiveIdent(t *testing.T) {
	s := Store{DB: dbtest.Pool(t)}
	ctx := t.Context()
	if _, err := s.SavePath(ctx, 0, "escape", "/a/../b"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("traversal: %v", err)
	}
	p, err := s.SavePath(ctx, 0, "Books", "/upload//books/")
	if err != nil || p.Path != "/upload/books" {
		t.Fatalf("path: %+v %v", p, err)
	}
	add := func() (int64, error) { return s.Add(ctx, "webshare.cz", "abc", "url", "book", 3, p.ID) }
	id, err := add()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = add(); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate: %v", err)
	}
	if _, err = s.Add(ctx, "other.test", "abc", "other-url", "other book", 7, p.ID); err != nil {
		t.Fatalf("same identifier on a different site: %v", err)
	}
	if err = s.DeletePath(ctx, p.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("in-use: %v", err)
	}
	if _, err = s.DB.Exec(ctx, "UPDATE downloads SET status='completed' WHERE path_id=$1", p.ID); err != nil {
		t.Fatal(err)
	}
	if err = s.DeletePath(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	rows, err := s.List(ctx)
	if err != nil || len(rows) != 2 || rows[0].ID != id || rows[0].PathID != nil {
		t.Fatalf("history: %+v %v", rows, err)
	}
}

func TestWorkerRetryRoundsUploadAndManualRequeue(t *testing.T) {
	s := Store{DB: dbtest.Pool(t)}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p, err := s.SavePath(ctx, 0, "Files", "/files")
	if err != nil {
		t.Fatal(err)
	}
	add := func(ident string) int64 {
		id, err := s.Add(ctx, "webshare.cz", ident, "url", ident, 3, p.ID)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	bad, good := add("bad"), add("good")
	var mu sync.Mutex
	var order []string
	var uploads atomic.Int32
	var fixUpload atomic.Bool
	dir := t.TempDir()
	m := NewManager(s, dir, 1, func(_ context.Context, j Download, part, final string, progress func(int64)) error {
		mu.Lock()
		order = append(order, j.Ident)
		mu.Unlock()
		if j.Ident == "bad" {
			return errors.New("truncated")
		}
		progress(3)
		return os.WriteFile(final, []byte("abc"), 0600)
	}, func(_ context.Context, j Download, dest string, progress func(int64)) (string, error) {
		uploads.Add(1)
		b, err := os.ReadFile(j.StagingFile)
		if err != nil || string(b) != "abc" {
			return "", fmt.Errorf("staging: %v", err)
		}
		if !fixUpload.Load() {
			return "", errors.New("offline")
		}
		progress(3)
		return dest + "/good", nil
	})
	m.backoff = []time.Duration{0, 0, 0, 0, 0}
	m.poll = time.Millisecond
	done := make(chan error, 1)
	go func() { done <- m.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	waitStatus := func(id int64, status, stage string) {
		t.Helper()
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); {
			rows, err := m.List(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, j := range rows {
				if j.ID == id && j.Status == status && j.FailedStage == stage {
					return
				}
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("job %d never reached %s/%s", id, status, stage)
	}
	waitStatus(bad, "failed", "download")
	waitStatus(good, "failed", "upload")
	if uploads.Load() != 6 {
		t.Fatalf("uploads: %d", uploads.Load())
	}
	fixUpload.Store(true)
	if err := s.Requeue(ctx, good); err != nil {
		t.Fatal(err)
	}
	waitStatus(good, "completed", "")
	mu.Lock()
	defer mu.Unlock()
	if len(order) != 13 || order[6] != "good" || slices.Contains(order[7:], "good") {
		t.Fatalf("attempt order: %v", order)
	}
	if _, err := os.Stat(filepath.Join(dir, fmt.Sprintf("%d.bin", good))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staging not cleaned: %v", err)
	}
}

func TestRecoveryCapLockAndCancellation(t *testing.T) {
	s := Store{DB: dbtest.Pool(t)}
	ctx := t.Context()
	p, err := s.SavePath(ctx, 0, "Files", "/files")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	var ids []int64
	for i := range 4 {
		id, err := s.Add(ctx, "webshare.cz", fmt.Sprint(i), "url", "file", 42, p.ID)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if _, err = s.DB.Exec(ctx, "UPDATE downloads SET status='downloading' WHERE id=$1", ids[0]); err != nil {
		t.Fatal(err)
	}
	part := filepath.Join(dir, fmt.Sprintf("%d.part", ids[0]))
	if err = os.WriteFile(part, []byte("partial"), 0600); err != nil {
		t.Fatal(err)
	}
	staged := filepath.Join(dir, fmt.Sprintf("%d.bin", ids[3]))
	if err = os.WriteFile(staged, []byte("ok"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = s.DB.Exec(ctx, "UPDATE downloads SET status='uploading',staging_file=$2 WHERE id=$1", ids[3], staged); err != nil {
		t.Fatal(err)
	}
	entered := make(chan int64, 4)
	upload := make(chan struct{}, 1)
	m := NewManager(s, dir, 2, func(ctx context.Context, j Download, _, _ string, progress func(int64)) error {
		progress(10)
		entered <- j.ID
		<-ctx.Done()
		return ctx.Err()
	}, func(ctx context.Context, _ Download, _ string, _ func(int64)) (string, error) {
		upload <- struct{}{}
		<-ctx.Done()
		return "", ctx.Err()
	})
	m.poll = time.Millisecond
	run, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- m.Run(run) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	receive := func() int64 {
		select {
		case id := <-entered:
			return id
		case <-time.After(3 * time.Second):
			t.Fatal("no worker started")
			return 0
		}
	}
	first := receive()
	receive()
	select {
	case <-upload:
	case <-time.After(time.Second):
		t.Fatal("upload not recovered independently")
	}
	select {
	case <-entered:
		t.Fatal("exceeded two downloads")
	case <-time.After(50 * time.Millisecond):
	}
	if _, err = os.Stat(part); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("partial recovery: %v", err)
	}
	short, stop := context.WithTimeout(ctx, time.Second)
	defer stop()
	if err = m.Run(short); !errors.Is(err, ErrSchedulerLocked) {
		t.Fatalf("second scheduler: %v", err)
	}
	if err = m.Remove(ctx, first); err != nil {
		t.Fatal(err)
	}
	receive()
	rows, err := m.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range rows {
		if j.ID == first {
			t.Fatal("cancelled item remains")
		}
	}
}
