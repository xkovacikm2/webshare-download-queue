// Package webshare resolves anonymous Webshare file metadata and download links.
package webshare

import (
	"context"
	"crypto/rand"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"webshare-download-queue/internal/source"
)

var (
	identifier = regexp.MustCompile(`^[A-Za-z0-9]+$`)
	apiClient  = &http.Client{
		Timeout:       20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
)

// ParseURL extracts the alphanumeric ident from a Webshare file fragment.
func (Client) ParseURL(u *url.URL) (string, error) {
	if u.Path != "/" && u.Path != "" {
		return "", errors.New("expected a Webshare file URL")
	}
	rest, ok := strings.CutPrefix(u.EscapedFragment(), "/file/")
	ident, _, _ := strings.Cut(rest, "/")
	if !ok || !identifier.MatchString(ident) {
		return "", errors.New("invalid Webshare file identifier")
	}
	return ident, nil
}

// Client calls Webshare's anonymous XML API. BaseURL defaults to https://webshare.cz.
// Configure the origin only, without /api.
type Client struct{ BaseURL string }

type reply struct {
	XMLName   xml.Name `xml:"response"`
	Status    string   `xml:"status"`
	Code      string   `xml:"code"`
	Message   string   `xml:"message"`
	Name      string   `xml:"name"`
	Size      string   `xml:"size"`
	Password  string   `xml:"password"`
	Removed   string   `xml:"removed"`
	Available string   `xml:"available"`
	Link      string   `xml:"link"`
}

// Info retrieves the filename and exact byte count of an anonymous download.
func (c Client) Info(ctx context.Context, ident string) (source.Info, error) {
	r, err := c.post(ctx, "file_info", ident, url.Values{})
	if err != nil {
		return source.Info{}, err
	}
	for _, field := range []struct {
		value, reason string
		permanent     bool
	}{
		{r.Password, "password-protected", true}, {r.Removed, "removed", true}, {r.Available, "unavailable", false},
	} {
		if field.value == "" {
			continue
		}
		b, err := strconv.ParseBool(strings.TrimSpace(field.value))
		if err != nil {
			return source.Info{}, errors.New("invalid flag in file metadata")
		}
		if field.permanent && b {
			return source.Info{}, fmt.Errorf("%w: %s", source.ErrPermanent, field.reason)
		}
		if !field.permanent && !b {
			return source.Info{}, errors.New("file temporarily unavailable")
		}
	}
	if r.Name == "" {
		return source.Info{}, errors.New("missing filename in file metadata")
	}
	if !source.ValidFilename(r.Name) {
		return source.Info{}, fmt.Errorf("%w: unsafe filename", source.ErrPermanent)
	}
	size, err := strconv.ParseInt(strings.TrimSpace(r.Size), 10, 64)
	if err != nil || size < 0 {
		return source.Info{}, errors.New("invalid size in file metadata")
	}
	return source.Info{Name: r.Name, Size: size}, nil
}

// Link requests a fresh download URL. Only the configured origin or an HTTPS
// Webshare download host is accepted.
func (c Client) Link(ctx context.Context, ident string) (string, error) {
	deviceID, err := anonymousDeviceID()
	if err != nil {
		return "", fmt.Errorf("generate anonymous device identifier: %w", err)
	}
	r, err := c.post(ctx, "file_link", ident, url.Values{
		"password": {""}, "wst": {""}, "download_type": {"file_download"}, "force_https": {"1"},
		"device_uuid": {deviceID}, "device_res_x": {"1920"}, "device_res_y": {"1080"},
	})
	if err != nil {
		return "", err
	}
	origin, err := c.origin()
	if err != nil {
		return "", err
	}
	return source.DownloadURL(r.Link, origin, "wsfiles.cz", "webshare.cz")
}

func (c Client) origin() (*url.URL, error) {
	base := c.BaseURL
	if base == "" {
		base = "https://webshare.cz"
	}
	u, err := url.Parse(base)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") ||
		u.Fragment != "" || u.RawQuery != "" || (u.Path != "" && u.Path != "/") {
		return nil, errors.New("invalid Webshare API origin")
	}
	return u, nil
}

func (c Client) post(ctx context.Context, operation, ident string, form url.Values) (reply, error) {
	if !identifier.MatchString(ident) {
		return reply{}, fmt.Errorf("%w: invalid identifier", source.ErrPermanent)
	}
	u, err := c.origin()
	if err != nil {
		return reply{}, err
	}
	u.Path = "/api/" + operation + "/"
	form.Set("ident", ident)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), strings.NewReader(form.Encode()))
	if err != nil {
		return reply{}, fmt.Errorf("build Webshare request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/xml, text/xml")
	resp, err := apiClient.Do(req)
	if err != nil {
		return reply{}, fmt.Errorf("request %s: %w", operation, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return reply{}, fmt.Errorf("%s returned HTTP %d", operation, resp.StatusCode)
	}
	const maxReply = 256 << 10
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxReply+1))
	if err != nil {
		return reply{}, fmt.Errorf("read %s: %w", operation, err)
	}
	if len(data) > maxReply {
		return reply{}, errors.New("oversized Webshare response")
	}
	var r reply
	if err := xml.Unmarshal(data, &r); err != nil {
		return reply{}, fmt.Errorf("decode %s: %w", operation, err)
	}
	switch strings.TrimSpace(r.Status) {
	case "OK":
		return r, nil
	case "FATAL", "ERROR", "WARN":
		msg := strings.ToLower(r.Message)
		for _, phrase := range []string{"not found", "does not exist", "has been removed", "was removed", "password protected", "password-protected", "incorrect password", "wrong password", "requires a password", "password required"} {
			if strings.Contains(msg, phrase) {
				return reply{}, fmt.Errorf("%w: %s", source.ErrPermanent, phrase)
			}
		}
		if r.Code == "FILE_INFO_FATAL_1" || r.Code == "FILE_LINK_FATAL_1" {
			return reply{}, fmt.Errorf("%w: file not found", source.ErrPermanent)
		}
	}
	return reply{}, fmt.Errorf("%s did not succeed", operation)
}

func anonymousDeviceID() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", err
	}
	id[6] = id[6]&0x0f | 0x40
	id[8] = id[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:]), nil
}
