// Package source routes public file URLs to their download providers.
package source

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ErrPermanent marks input or files that cannot be downloaded by retrying.
var ErrPermanent = errors.New("file cannot be downloaded")

// Info contains the original filename and exact byte count.
type Info struct {
	Name string
	Size int64
}

// Strategy identifies a file within one site, looks up metadata at submission,
// and resolves a fresh, trusted download link for each attempt.
type Strategy interface {
	ParseURL(*url.URL) (string, error)
	Info(context.Context, string) (Info, error)
	Link(context.Context, string) (string, error)
}

// File binds a provider-local identifier to its registered strategy.
type File struct {
	strategy    Strategy
	Host, Ident string
}

// Info retrieves the metadata for this file.
func (f File) Info(ctx context.Context) (Info, error) { return f.strategy.Info(ctx, f.Ident) }

// Link resolves a fresh download link for this file.
func (f File) Link(ctx context.Context) (string, error) { return f.strategy.Link(ctx, f.Ident) }

// Registry maps canonical lowercase hostnames (without www.) to strategies.
type Registry map[string]Strategy

// Parse matches an HTTPS browser URL without contacting the provider.
func (r Registry) Parse(raw string) (File, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.User != nil || u.Host == "" {
		return File{}, fmt.Errorf("%w: expected an HTTPS file URL", ErrPermanent)
	}
	host := strings.TrimPrefix(strings.ToLower(u.Host), "www.")
	s, ok := r[host]
	if !ok {
		return File{}, fmt.Errorf("%w: unsupported download site", ErrPermanent)
	}
	id, err := s.ParseURL(u)
	if err != nil {
		return File{}, fmt.Errorf("%w: %w", ErrPermanent, err)
	}
	return File{strategy: s, Host: host, Ident: id}, nil
}

// ValidFilename reports whether name is a single portable SFTP filename component.
func ValidFilename(name string) bool {
	return name != "" && name != "." && name != ".." && len(name) <= 255 &&
		utf8.ValidString(name) && strings.TrimSpace(name) != "" &&
		!strings.ContainsAny(name, `/\`) && strings.IndexFunc(name, unicode.IsControl) < 0
}

// DownloadURL permits the configured API origin or HTTPS on a provider-owned domain.
func DownloadURL(raw string, origin *url.URL, domains ...string) (string, error) {
	link := strings.TrimSpace(raw)
	u, err := url.Parse(link)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") {
		return "", errors.New("invalid download URL")
	}
	if u.Scheme == origin.Scheme && strings.EqualFold(u.Host, origin.Host) {
		return link, nil
	}
	if u.Scheme == "https" && (u.Port() == "" || u.Port() == "443") {
		host := strings.ToLower(u.Hostname())
		for _, domain := range domains {
			if host == domain || strings.HasSuffix(host, "."+domain) {
				return link, nil
			}
		}
	}
	return "", errors.New("untrusted download origin")
}
