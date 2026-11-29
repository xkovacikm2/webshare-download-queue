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
	"unicode"
	"unicode/utf8"
)

// ErrPermanent marks files that cannot be downloaded by an anonymous user.
var ErrPermanent = errors.New("file cannot be downloaded")

var (
	identifier = regexp.MustCompile(`^[A-Za-z0-9]+$`)
	apiClient  = &http.Client{
		Timeout:       20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
)

// ParseURL extracts an alphanumeric ident from a Webshare browser URL.
func ParseURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.User != nil ||
		(!strings.EqualFold(u.Host, "webshare.cz") && !strings.EqualFold(u.Host, "www.webshare.cz")) ||
		(u.Path != "/" && u.Path != "") {
		return "", errors.New("expected an HTTPS Webshare file URL")
	}
	rest, ok := strings.CutPrefix(u.EscapedFragment(), "/file/")
	ident, _, _ := strings.Cut(rest, "/")
	if !ok || !identifier.MatchString(ident) {
		return "", errors.New("invalid Webshare file identifier")
	}
	return ident, nil
}

// ValidFilename reports whether name is a single portable SFTP filename component.
func ValidFilename(name string) bool {
	return name != "" && name != "." && name != ".." && len(name) <= 255 &&
		utf8.ValidString(name) && strings.TrimSpace(name) != "" &&
		!strings.ContainsAny(name, `/\`) && strings.IndexFunc(name, unicode.IsControl) < 0
}

// Client calls Webshare's anonymous XML API. BaseURL defaults to https://webshare.cz.
// Configure the origin only, without /api.
type Client struct{ BaseURL string }

// Info contains the metadata used to name and verify a download.
type Info struct {
	Name string
	Size int64
}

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
func (c Client) Info(ctx context.Context, ident string) (Info, error) {
	r, err := c.post(ctx, "file_info", ident, url.Values{})
	if err != nil {
		return Info{}, err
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
			return Info{}, errors.New("invalid flag in file metadata")
		}
		if field.permanent && b {
			return Info{}, fmt.Errorf("%w: %s", ErrPermanent, field.reason)
		}
		if !field.permanent && !b {
			return Info{}, errors.New("file temporarily unavailable")
		}
	}
	if r.Name == "" {
		return Info{}, errors.New("missing filename in file metadata")
	}
	if !ValidFilename(r.Name) {
		return Info{}, fmt.Errorf("%w: unsafe filename", ErrPermanent)
	}
	size, err := strconv.ParseInt(strings.TrimSpace(r.Size), 10, 64)
	if err != nil || size < 0 {
		return Info{}, errors.New("invalid size in file metadata")
	}
	return Info{Name: r.Name, Size: size}, nil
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
	link := strings.TrimSpace(r.Link)
	u, err := url.Parse(link)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") {
		return "", errors.New("invalid download URL")
	}
	origin, err := c.origin()
	if err != nil {
		return "", err
	}
	host := strings.ToLower(u.Hostname())
	official := host == "wsfiles.cz" || strings.HasSuffix(host, ".wsfiles.cz") || host == "webshare.cz" || strings.HasSuffix(host, ".webshare.cz")
	if (u.Scheme != origin.Scheme || !strings.EqualFold(u.Host, origin.Host)) &&
		(u.Scheme != "https" || (u.Port() != "" && u.Port() != "443") || !official) {
		return "", errors.New("untrusted download origin")
	}
	return link, nil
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
		return reply{}, fmt.Errorf("%w: invalid identifier", ErrPermanent)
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
				return reply{}, fmt.Errorf("%w: %s", ErrPermanent, phrase)
			}
		}
		if r.Code == "FILE_INFO_FATAL_1" || r.Code == "FILE_LINK_FATAL_1" {
			return reply{}, fmt.Errorf("%w: file not found", ErrPermanent)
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
