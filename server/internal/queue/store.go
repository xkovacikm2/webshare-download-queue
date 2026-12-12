// Package queue persists transfers and schedules bounded download and upload workers.
package queue

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrInvalid         = errors.New("invalid request")
	ErrConflict        = errors.New("resource conflict")
	ErrNotFound        = errors.New("not found")
	ErrSchedulerLocked = errors.New("another scheduler owns this queue")
)

// Store provides persistent path and download operations.
type Store struct{ DB *pgxpool.Pool }

// Path is a named remote directory.
type Path struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	Path string `json:"path"`
}

// Download is a persisted transfer with optional live progress.
type Download struct {
	ID          int64      `json:"id"`
	Ident       string     `json:"ident"`
	SourceURL   string     `db:"source_url" json:"sourceUrl"`
	SourceHost  string     `db:"source_host" json:"-"`
	Name        string     `json:"name"`
	SizeBytes   int64      `db:"size_bytes" json:"sizeBytes"`
	PathID      *int64     `db:"path_id" json:"pathId"`
	Status      string     `json:"status"`
	Round       int        `json:"round"`
	Attempt     int        `json:"attempt"`
	BytesDone   int64      `db:"bytes_done" json:"bytesDone"`
	Error       string     `json:"error"`
	FailedStage string     `db:"failed_stage" json:"failedStage"`
	StagingFile string     `db:"staging_file" json:"-"`
	DestPath    string     `db:"dest_path" json:"destPath"`
	QueuedAt    time.Time  `db:"queued_at" json:"queuedAt"`
	StartedAt   *time.Time `db:"started_at" json:"startedAt"`
	FinishedAt  *time.Time `db:"finished_at" json:"finishedAt"`
	CreatedAt   time.Time  `db:"created_at" json:"createdAt"`
	Speed       float64    `db:"-" json:"speed"`
	ETA         *float64   `db:"-" json:"eta"`
}

func domainError(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		switch pg.Code {
		case "23505":
			if pg.ConstraintName == "downloads_active_ident" {
				return fmt.Errorf("%w: file already in queue", ErrConflict)
			}
			return fmt.Errorf("%w: name already exists", ErrConflict)
		case "23503":
			return fmt.Errorf("%w: destination does not exist", ErrInvalid)
		}
	}
	return err
}

// Paths lists destinations by name.
func (s Store) Paths(ctx context.Context) ([]Path, error) {
	rows, err := s.DB.Query(ctx, "SELECT id,name,path FROM download_paths ORDER BY name,id")
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Path])
}

// SavePath creates (id zero) or edits a path without connecting to SFTP.
func (s Store) SavePath(ctx context.Context, id int64, name, dir string) (Path, error) {
	name, dir = strings.TrimSpace(name), strings.TrimSpace(dir)
	if name == "" || dir == "" || strings.ContainsRune(dir, 0) || strings.ContainsRune(name, 0) || slices.Contains(strings.Split(dir, "/"), "..") {
		return Path{}, fmt.Errorf("%w: name and directory required; '..' is not allowed", ErrInvalid)
	}
	p := Path{id, name, path.Clean(dir)}
	var err error
	if id == 0 {
		err = s.DB.QueryRow(ctx, "INSERT INTO download_paths(name,path) VALUES($1,$2) RETURNING id", name, p.Path).Scan(&p.ID)
	} else {
		err = s.DB.QueryRow(ctx, "UPDATE download_paths SET name=$2,path=$3 WHERE id=$1 RETURNING id", id, name, p.Path).Scan(&p.ID)
	}
	return p, domainError(err)
}

// DeletePath serializes the use check with concurrent inserts referencing the path.
func (s Store) DeletePath(ctx context.Context, id int64) error {
	return pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		var locked int64
		if err := tx.QueryRow(ctx, "SELECT id FROM download_paths WHERE id=$1 FOR UPDATE", id).Scan(&locked); err != nil {
			return domainError(err)
		}
		cmd, err := tx.Exec(ctx, "DELETE FROM download_paths WHERE id=$1 AND NOT EXISTS (SELECT 1 FROM downloads WHERE path_id=$1 AND status<>'completed')", id)
		if err == nil && cmd.RowsAffected() == 0 {
			return fmt.Errorf("%w: destination is in use", ErrConflict)
		}
		return err
	})
}

// Add appends a validated file, deduplicating active identifiers within their provider.
func (s Store) Add(ctx context.Context, host, ident, url, name string, size, pathID int64) (int64, error) {
	var id int64
	err := s.DB.QueryRow(ctx, "INSERT INTO downloads(source_host,ident,source_url,name,size_bytes,path_id) VALUES($1,$2,$3,$4,$5,$6) RETURNING id", host, ident, url, name, size, pathID).Scan(&id)
	return id, domainError(err)
}

// List returns both pending transfers and history in queue order.
func (s Store) List(ctx context.Context) ([]Download, error) {
	rows, err := s.DB.Query(ctx, "SELECT * FROM downloads ORDER BY queued_at,id")
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByName[Download])
}

// ClearCompleted removes delivery history without touching the delivered files.
func (s Store) ClearCompleted(ctx context.Context) error {
	_, err := s.DB.Exec(ctx, "DELETE FROM downloads WHERE status='completed'")
	return err
}

// Requeue restarts a failed item at the failed stage only.
func (s Store) Requeue(ctx context.Context, id int64) error {
	cmd, err := s.DB.Exec(ctx, `UPDATE downloads SET status=CASE failed_stage WHEN 'upload' THEN 'downloaded' ELSE 'queued' END,
		queued_at=now(),round=1,attempt=0,bytes_done=0,error='',failed_stage='',finished_at=NULL WHERE id=$1 AND status='failed'`, id)
	if err != nil || cmd.RowsAffected() == 1 {
		return err
	}
	var exists bool
	if err = s.DB.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM downloads WHERE id=$1)", id).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return ErrNotFound
	}
	return fmt.Errorf("%w: only failed items can be requeued", ErrConflict)
}

func (s Store) claim(ctx context.Context, upload bool) (Download, error) {
	from, to := "queued", "downloading"
	if upload {
		from, to = "downloaded", "uploading"
	}
	rows, err := s.DB.Query(ctx, `UPDATE downloads SET status=$2,bytes_done=0,attempt=1,started_at=COALESCE(started_at,now()),error=''
		WHERE id=(SELECT id FROM downloads WHERE status=$1 ORDER BY queued_at,id FOR UPDATE SKIP LOCKED LIMIT 1) RETURNING *`, from, to)
	if err != nil {
		return Download{}, err
	}
	return pgx.CollectOneRow(rows, pgx.RowToStructByName[Download])
}
