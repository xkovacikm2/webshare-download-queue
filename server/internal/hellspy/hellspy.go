// Package hellspy resolves anonymous Hellspy video downloads.
package hellspy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"webshare-download-queue/internal/source"
)

var (
	videoPath = regexp.MustCompile(`^/video/([a-fA-F0-9]+)/([1-9][0-9]*)/?$`)
	apiClient = &http.Client{
		Timeout:       20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
)

// Client calls Hellspy's public video gateway. BaseURL defaults to https://api.hellspy.to.
type Client struct{ BaseURL string }

// ParseURL converts the browser's /video/hash/id into the gateway's id/hash.
func (Client) ParseURL(u *url.URL) (string, error) {
	match := videoPath.FindStringSubmatch(u.EscapedPath())
	if match == nil {
		return "", errors.New("expected a Hellspy /video/hash/id URL")
	}
	return match[2] + "/" + strings.ToLower(match[1]), nil
}

func (c Client) get(ctx context.Context, ident, suffix string) (*http.Response, error) {
	base := c.BaseURL
	if base == "" {
		base = "https://api.hellspy.to"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/gw/video/"+ident+suffix, nil)
	if err != nil {
		return nil, errors.New("invalid Hellspy API URL")
	}
	resp, err := apiClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// A malformed Location in the response may put a signed URL in err.
		return nil, errors.New("Hellspy gateway request failed")
	}
	return resp, nil
}

func statusError(status int) error {
	if status == http.StatusNotFound || status == http.StatusGone || status == http.StatusForbidden || status == http.StatusUnauthorized {
		return fmt.Errorf("%w: Hellspy returned HTTP %d", source.ErrPermanent, status)
	}
	return fmt.Errorf("Hellspy gateway returned HTTP %d", status)
}

// Info retrieves the original filename and exact byte count (not a transcoded stream).
func (c Client) Info(ctx context.Context, ident string) (source.Info, error) {
	resp, err := c.get(ctx, ident, "")
	if err != nil {
		return source.Info{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return source.Info{}, statusError(resp.StatusCode)
	}
	const maxReply = 256 << 10
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxReply+1))
	if err != nil {
		return source.Info{}, fmt.Errorf("read Hellspy metadata: %w", err)
	}
	if len(data) > maxReply {
		return source.Info{}, errors.New("oversized Hellspy metadata")
	}
	var meta struct {
		Filename string `json:"filename"`
		Size     *int64 `json:"size"`
	}
	if err := json.Unmarshal(data, &meta); err != nil {
		return source.Info{}, fmt.Errorf("decode Hellspy metadata: %w", err)
	}
	if meta.Size == nil || *meta.Size < 0 || meta.Filename == "" {
		return source.Info{}, errors.New("invalid Hellspy file metadata")
	}
	if !source.ValidFilename(meta.Filename) {
		return source.Info{}, fmt.Errorf("%w: unsafe filename", source.ErrPermanent)
	}
	return source.Info{Name: meta.Filename, Size: *meta.Size}, nil
}

// Link resolves the public download button's redirect without following it.
func (c Client) Link(ctx context.Context, ident string) (string, error) {
	resp, err := c.get(ctx, ident, "/download")
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return source.DownloadURL(resp.Header.Get("Location"), resp.Request.URL, "onecdn1.net", "hellspy.to")
	default:
		return "", statusError(resp.StatusCode)
	}
}
