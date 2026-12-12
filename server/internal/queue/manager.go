package queue

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"
	"webshare-download-queue/internal/downloader"
	"webshare-download-queue/internal/source"
)

type fetcher func(context.Context, Download, string, string, func(int64)) error
type uploader func(context.Context, Download, string, func(int64)) (string, error)

// FetchFrom selects the provider from the claimed job's source URL on every attempt.
func FetchFrom(sources source.Registry) fetcher {
	return func(ctx context.Context, j Download, part, final string, progress func(int64)) error {
		file, err := sources.Parse(j.SourceURL)
		if err != nil {
			return err
		}
		link, err := file.Link(ctx)
		if err != nil {
			return err
		}
		return downloader.Fetch(ctx, link, part, final, j.SizeBytes, 30*time.Second, progress)
	}
}

type transfer struct {
	cancel context.CancelFunc
	done   chan struct{}
	status string
	bytes  int64
	start  time.Time
}

// Manager coordinates independent pools and owns live progress for this scheduler.
type Manager struct {
	store    Store
	dir      string
	parallel int
	fetch    fetcher
	upload   uploader
	backoff  []time.Duration
	poll     time.Duration
	mu       sync.Mutex
	active   map[int64]*transfer
	ready    chan struct{}
}

// NewManager sets the production retry schedule and idle polling interval.
func NewManager(store Store, dir string, parallel int, fetch fetcher, upload uploader) *Manager {
	return &Manager{store: store, dir: dir, parallel: parallel, fetch: fetch, upload: upload,
		backoff: []time.Duration{5 * time.Second, 15 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute},
		poll:    300 * time.Millisecond, active: make(map[int64]*transfer), ready: make(chan struct{})}
}

// Ready closes once recovery has finished under the scheduler lock.
func (m *Manager) Ready() <-chan struct{} { return m.ready }

func (m *Manager) filename(id int64, ext string) string {
	return filepath.Join(m.dir, strconv.FormatInt(id, 10)+ext)
}

func removeFile(name string) error {
	err := os.Remove(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (m *Manager) recover(ctx context.Context) error {
	if err := os.MkdirAll(m.dir, 0700); err != nil {
		return err
	}
	if _, err := m.store.DB.Exec(ctx, `UPDATE downloads SET status=CASE status WHEN 'uploading' THEN 'downloaded' ELSE 'queued' END,
		bytes_done=0,attempt=0,error='' WHERE status IN ('uploading','downloading')`); err != nil {
		return err
	}
	entries, err := os.ReadDir(m.dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		ext := filepath.Ext(e.Name())
		id, err := strconv.ParseInt(strings.TrimSuffix(e.Name(), ext), 10, 64)
		if err != nil || e.IsDir() || (ext != ".part" && ext != ".bin") || filepath.Base(m.filename(id, ext)) != e.Name() {
			continue
		}
		if ext == ".bin" {
			var keep bool
			if err = m.store.DB.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM downloads WHERE id=$1 AND
				(status='downloaded' OR (status='failed' AND failed_stage='upload')))`, id).Scan(&keep); err != nil {
				return err
			}
			if keep {
				continue
			}
		}
		if err = removeFile(m.filename(id, ext)); err != nil {
			return err
		}
	}
	return nil
}

// Run holds a dedicated PostgreSQL session lock until all workers have stopped.
func (m *Manager) Run(ctx context.Context) error {
	if m.parallel < 1 || m.parallel > 2 {
		return fmt.Errorf("%w: download concurrency must be 1 or 2", ErrInvalid)
	}
	conn, err := pgx.ConnectConfig(ctx, m.store.DB.Config().ConnConfig)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.Background()) }()
	var owner bool
	if err = conn.QueryRow(ctx, "SELECT pg_try_advisory_lock(1464095025,hashtext(current_schema()))").Scan(&owner); err != nil {
		return err
	}
	if !owner {
		return ErrSchedulerLocked
	}
	if err = m.recover(ctx); err != nil {
		return err
	}
	close(m.ready)
	g, run := errgroup.WithContext(ctx)
	g.Go(func() error {
		t := time.NewTicker(5 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-run.Done():
				return run.Err()
			case <-t.C:
				check, cancel := context.WithTimeout(run, 4*time.Second)
				err := conn.Ping(check)
				if err == nil {
					err = m.flush(check)
				}
				cancel()
				if err != nil {
					return err
				}
			}
		}
	})
	for i := range m.parallel + 2 {
		g.Go(func() error { return m.worker(run, i >= m.parallel) })
	}
	err = g.Wait()
	if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
		return nil
	}
	return err
}

func (m *Manager) flush(ctx context.Context) error {
	// Serialize snapshots with attempt resets and claims so old progress cannot
	// overwrite a new attempt or a different stage.
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, a := range m.active {
		if _, err := m.store.DB.Exec(ctx, "UPDATE downloads SET bytes_done=$2 WHERE id=$1 AND status=$3", id, a.bytes, a.status); err != nil {
			return err
		}
	}
	return nil
}

func wait(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (m *Manager) worker(ctx context.Context, upload bool) error {
	for ctx.Err() == nil {
		m.mu.Lock()
		job, err := m.store.claim(ctx, upload)
		if err != nil {
			m.mu.Unlock()
			if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if err = wait(ctx, m.poll); err != nil {
				return err
			}
			continue
		}
		work, cancel := context.WithCancel(ctx)
		a := &transfer{cancel: cancel, done: make(chan struct{}), status: job.Status, start: time.Now()}
		m.active[job.ID] = a
		m.mu.Unlock()
		err = m.execute(work, job, a, upload)
		cancelled := work.Err() != nil
		cancel()
		m.mu.Lock()
		if m.active[job.ID] == a {
			delete(m.active, job.ID)
		}
		close(a.done)
		m.mu.Unlock()
		if err != nil && !cancelled {
			return fmt.Errorf("job %d: %w", job.ID, err)
		}
	}
	return ctx.Err()
}

func (m *Manager) execute(ctx context.Context, j Download, a *transfer, upload bool) error {
	progress := func(n int64) { m.mu.Lock(); a.bytes = n; m.mu.Unlock() }
	stage := "download"
	var dest string
	if upload {
		stage = "upload"
		if err := m.store.DB.QueryRow(ctx, "SELECT path FROM download_paths WHERE id=$1", j.PathID).Scan(&dest); err != nil {
			return err
		}
	}
	for attempt := 1; ; attempt++ {
		m.mu.Lock()
		a.bytes, a.start = 0, time.Now()
		_, err := m.store.DB.Exec(ctx, "UPDATE downloads SET attempt=$2,bytes_done=0,error='' WHERE id=$1", j.ID, attempt)
		m.mu.Unlock()
		if err != nil {
			return err
		}
		j.Attempt = attempt
		var remote string
		if upload {
			remote, err = m.upload(ctx, j, dest, progress)
		} else {
			err = m.fetch(ctx, j, m.filename(j.ID, ".part"), m.filename(j.ID, ".bin"), progress)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil {
			if upload {
				_, err = m.store.DB.Exec(ctx, `UPDATE downloads SET status='completed',finished_at=now(),bytes_done=size_bytes,
					error='',staging_file='',dest_path=$2 WHERE id=$1`, j.ID, remote)
				if err != nil {
					return err
				}
				return removeFile(m.filename(j.ID, ".bin"))
			}
			_, err = m.store.DB.Exec(ctx, "UPDATE downloads SET status='downloaded',staging_file=$2,bytes_done=size_bytes,attempt=0 WHERE id=$1", j.ID, m.filename(j.ID, ".bin"))
			return err
		}
		permanent := errors.Is(err, source.ErrPermanent)
		msg := err.Error()
		m.mu.Lock()
		n := a.bytes
		a.start = time.Time{}
		m.mu.Unlock()
		if permanent || attempt > len(m.backoff) {
			if !permanent && !upload && j.Round == 1 {
				_, err = m.store.DB.Exec(ctx, `UPDATE downloads SET status='queued',round=2,attempt=0,error=$2,bytes_done=0,queued_at=now() WHERE id=$1`, j.ID, msg)
			} else {
				_, err = m.store.DB.Exec(ctx, `UPDATE downloads SET status='failed',finished_at=now(),error=$2,failed_stage=$3,bytes_done=$4 WHERE id=$1`, j.ID, msg, stage, n)
			}
			return err
		}
		if _, err = m.store.DB.Exec(ctx, "UPDATE downloads SET error=$2,bytes_done=$3 WHERE id=$1", j.ID, msg, n); err != nil {
			return err
		}
		if err = wait(ctx, m.backoff[attempt-1]); err != nil {
			return err
		}
	}
}

// List overlays transfer counters on the persistent snapshot.
func (m *Manager) List(ctx context.Context) ([]Download, error) {
	rows, err := m.store.List(ctx)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range rows {
		j := &rows[i]
		if a := m.active[j.ID]; a != nil && j.Status == a.status {
			j.BytesDone = a.bytes
			if !a.start.IsZero() && a.bytes > 0 {
				j.Speed = float64(a.bytes) / time.Since(a.start).Seconds()
				eta := float64(max(0, j.SizeBytes-a.bytes)) / j.Speed
				j.ETA = &eta
			}
		}
	}
	return rows, nil
}

// Remove cancels local work before cleaning staging. Delivered files are never removed.
func (m *Manager) Remove(ctx context.Context, id int64) error {
	m.mu.Lock()
	cmd, err := m.store.DB.Exec(ctx, "DELETE FROM downloads WHERE id=$1", id)
	a := m.active[id]
	if err == nil && a != nil {
		a.cancel()
	}
	m.mu.Unlock()
	if err != nil {
		return err
	}
	if cmd.RowsAffected() == 0 {
		return ErrNotFound
	}
	if a != nil {
		<-a.done
	}
	return errors.Join(removeFile(m.filename(id, ".part")), removeFile(m.filename(id, ".bin")))
}
