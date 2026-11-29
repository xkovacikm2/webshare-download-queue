package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/errgroup"
	"webshare-download-queue/internal/api"
	"webshare-download-queue/internal/auth"
	"webshare-download-queue/internal/config"
	"webshare-download-queue/internal/db"
	"webshare-download-queue/internal/downloader"
	"webshare-download-queue/internal/queue"
	"webshare-download-queue/internal/sftpstore"
	"webshare-download-queue/internal/webshare"
	"webshare-download-queue/internal/webui"
)

func run(ctx context.Context, args []string) error {
	if len(args) != 1 || (args[0] != "migrate" && args[0] != "serve") {
		return errors.New("usage: webshare-download-queue serve|migrate")
	}
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		return errors.New("DATABASE_URL is required")
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return errors.New("invalid DATABASE_URL")
	}
	defer pool.Close()
	if args[0] == "migrate" {
		return db.Migrate(ctx, pool)
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	slog.Warn("SFTP host key verification is disabled; only use a trusted network")
	client := webshare.Client{BaseURL: cfg.WebshareURL}
	remote := sftpstore.Store{Host: cfg.SFTPHost, Port: cfg.SFTPPort, Username: cfg.SFTPUsername, Password: cfg.SFTPPassword}
	manager := queue.NewManager(queue.Store{DB: pool}, cfg.Staging, cfg.Parallel,
		func(ctx context.Context, j queue.Download, part, final string, p func(int64)) error {
			url, err := client.Link(ctx, j.Ident)
			if err != nil {
				return err
			}
			return downloader.Fetch(ctx, url, part, final, j.SizeBytes, 30*time.Second, p)
		}, func(ctx context.Context, j queue.Download, dir string, p func(int64)) (string, error) {
			return remote.Upload(ctx, j.StagingFile, dir, j.Name, j.SizeBytes, p)
		})
	assets, err := webui.Files()
	if err != nil {
		return err
	}
	srv := &http.Server{Addr: cfg.Listen, Handler: api.New(queue.Store{DB: pool}, manager, auth.New(pool, cfg.Password, cfg.Trusted), client.Info, assets),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 60 * time.Second, IdleTimeout: 60 * time.Second}
	g, run := errgroup.WithContext(ctx)
	g.Go(func() error { return manager.Run(run) })
	g.Go(func() error {
		select {
		case <-run.Done():
			return nil
		case <-manager.Ready():
		}
		slog.Info("serving download queue", "address", cfg.Listen)
		err := srv.ListenAndServe()
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	})
	g.Go(func() error {
		<-run.Done()
		stop, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		return srv.Shutdown(stop)
	})
	return g.Wait()
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
