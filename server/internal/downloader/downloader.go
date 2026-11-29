// Package downloader streams and verifies downloads before publishing staging files.
package downloader

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var downloadClient = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// Fetch downloads link from byte zero into part, then renames it to final after
// verifying the complete response. Callers must give each active job its own
// staging paths. Progress receives cumulative bytes written on this attempt.
func Fetch(ctx context.Context, link, part, final string, size int64, stall time.Duration, progress func(int64)) (retErr error) {
	if size < 0 || part == "" || final == "" || filepath.Clean(part) == filepath.Clean(final) {
		return errors.New("invalid staging parameters")
	}
	if err := os.Remove(part); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove stale staging file: %w", err)
	}
	u, err := url.Parse(link)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") {
		return errors.New("invalid download URL")
	}
	if stall <= 0 {
		stall = 30 * time.Second
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return errors.New("invalid download request")
	}
	req.Header.Set("Accept-Encoding", "identity")
	// Arm the idle timer before Do: a peer may never send response headers.
	timer := time.AfterFunc(stall, func() { cancel(errors.New("download stalled")) })
	defer timer.Stop()
	resp, err := downloadClient.Do(req)
	if err != nil {
		if cause := context.Cause(ctx); cause != nil {
			return cause
		}
		// url.Error includes the full signed URL, which must not reach logs.
		var requestErr *url.Error
		if errors.As(err, &requestErr) {
			err = requestErr.Err
		}
		return fmt.Errorf("download request: %w", err)
	}
	bodyClosed := false
	defer func() {
		if !bodyClosed {
			if err := resp.Body.Close(); err != nil {
				retErr = errors.Join(retErr, fmt.Errorf("close download response: %w", err))
			}
		}
	}()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download returned HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength >= 0 && resp.ContentLength != size {
		return fmt.Errorf("download content length %d does not match expected %d", resp.ContentLength, size)
	}
	if isHTML(resp.Header.Get("Content-Type")) {
		return errors.New("download returned HTML")
	}
	if encoding := resp.Header.Get("Content-Encoding"); encoding != "" && !strings.EqualFold(encoding, "identity") {
		return errors.New("unexpected download content encoding")
	}
	file, err := os.OpenFile(part, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return fmt.Errorf("open staging file: %w", err)
	}
	defer func() {
		if err := os.Remove(part); err != nil && !errors.Is(err, os.ErrNotExist) {
			retErr = errors.Join(retErr, fmt.Errorf("remove partial staging file: %w", err))
		}
	}()
	copyErr := readBody(ctx, resp.Body, file, size, func(n int64) {
		timer.Reset(stall)
		if progress != nil {
			progress(n)
		}
	})
	timer.Stop()
	closeErr := file.Close()
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return fmt.Errorf("close staging file: %w", closeErr)
	}
	if err := resp.Body.Close(); err != nil {
		bodyClosed = true
		return fmt.Errorf("close download response: %w", err)
	}
	bodyClosed = true
	if err := os.Rename(part, final); err != nil {
		return fmt.Errorf("publish staging file: %w", err)
	}
	return nil
}

func readBody(ctx context.Context, body io.Reader, file *os.File, size int64, onBytes func(int64)) error {
	var head [512]byte
	var headLen int
	buf := make([]byte, 64<<10)
	var done int64
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, readErr := body.Read(buf)
		if n > 0 {
			if int64(n) > size-done {
				return errors.New("download is larger than advertised")
			}
			if headLen < len(head) {
				headLen += copy(head[headLen:], buf[:n])
				if headLen == len(head) && isHTML(http.DetectContentType(head[:])) {
					return errors.New("download body is HTML")
				}
			}
			if _, err := file.Write(buf[:n]); err != nil {
				return fmt.Errorf("write staging file: %w", err)
			}
			done += int64(n)
			onBytes(done)
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return fmt.Errorf("read download: %w", readErr)
		}
	}
	if done != size {
		return fmt.Errorf("received %d of %d expected bytes", done, size)
	}
	if headLen < len(head) && isHTML(http.DetectContentType(head[:headLen])) {
		return errors.New("download body is HTML")
	}
	return nil
}

func isHTML(contentType string) bool {
	mediaType, _, _ := strings.Cut(contentType, ";")
	switch strings.ToLower(strings.TrimSpace(mediaType)) {
	case "text/html", "application/xhtml+xml":
		return true
	default:
		return false
	}
}
