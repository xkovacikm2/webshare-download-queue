// Package auth handles password checks, throttling and opaque database-backed sessions.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const cookieName = "wdq_session"
const remembered = 30 * 24 * time.Hour

var (
	ErrUnauthorized = errors.New("invalid or expired session")
	ErrPassword     = errors.New("incorrect password")
	ErrLimited      = errors.New("too many login attempts; try again in a minute")
)

// Service manages sessions and a per-client sliding window for login attempts.
type Service struct {
	db       *pgxpool.Pool
	password [32]byte
	trusted  []netip.Prefix
	mu       sync.Mutex
	attempts map[string][]time.Time
	swept    time.Time
}

// New trusts forwarded headers only from explicitly configured networks.
func New(db *pgxpool.Pool, password string, trusted []netip.Prefix) *Service {
	return &Service{db: db, password: sha256.Sum256([]byte(password)), trusted: trusted, attempts: make(map[string][]time.Time)}
}

func (s *Service) trustedIP(addr netip.Addr) bool {
	for _, p := range s.trusted {
		if p.Contains(addr.Unmap()) {
			return true
		}
	}
	return false
}

func (s *Service) client(r *http.Request) (string, bool) {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip, err := netip.ParseAddr(host)
	secure := r.TLS != nil
	if err != nil || !s.trustedIP(ip) {
		return host, secure
	}
	secure = secure || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
	hops := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
	for i := len(hops) - 1; i >= 0 && s.trustedIP(ip); i-- {
		next, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil {
			break
		}
		ip = next
	}
	return ip.Unmap().String(), secure
}

func (s *Service) allow(ip string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	cut := now.Add(-time.Minute)
	if s.swept.Before(cut) {
		for k, v := range s.attempts {
			if v[len(v)-1].Before(cut) {
				delete(s.attempts, k)
			}
		}
		s.swept = now
	}
	v := s.attempts[ip]
	for len(v) > 0 && !v[0].After(cut) {
		v = v[1:]
	}
	if len(v) >= 5 {
		return false
	}
	s.attempts[ip] = append(v, now)
	return true
}

func tokenHash(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

func (s *Service) cookie(w http.ResponseWriter, r *http.Request, token string, age int) {
	_, secure := s.client(r)
	c := http.Cookie{Name: cookieName, Value: token, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: secure, MaxAge: age}
	if age > 0 {
		c.Expires = time.Now().Add(time.Duration(age) * time.Second)
	}
	http.SetCookie(w, &c)
}

// Login issues a random token and stores only its digest.
func (s *Service) Login(w http.ResponseWriter, r *http.Request, password string, remember bool) error {
	ip, _ := s.client(r)
	if !s.allow(ip) {
		return ErrLimited
	}
	got := sha256.Sum256([]byte(password))
	if subtle.ConstantTimeCompare(got[:], s.password[:]) != 1 {
		return ErrPassword
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return fmt.Errorf("generate session token: %w", err)
	}
	token := base64.RawURLEncoding.EncodeToString(b)
	lifetime, age := 24*time.Hour, 0
	if remember {
		lifetime, age = remembered, int(remembered.Seconds())
	}
	ctx := r.Context()
	if err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "DELETE FROM sessions WHERE expires_at<=now()"); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO sessions(token_hash,expires_at,remember,user_agent)
			VALUES($1,now()+make_interval(secs=>$2),$3,$4)`, tokenHash(token), lifetime.Seconds(), remember, r.UserAgent())
		return err
	}); err != nil {
		return err
	}
	s.cookie(w, r, token, age)
	return nil
}

// Check enforces server-side expiry and refreshes a remembered browser at most hourly.
func (s *Service) Check(w http.ResponseWriter, r *http.Request) error {
	c, err := r.Cookie(cookieName)
	if err != nil || len(c.Value) != 43 {
		return ErrUnauthorized
	}
	hash := tokenHash(c.Value)
	var refresh bool
	err = s.db.QueryRow(r.Context(), `SELECT remember AND refreshed_at<=now()-interval '1 hour' FROM sessions WHERE token_hash=$1 AND expires_at>now()`, hash).Scan(&refresh)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrUnauthorized
	}
	if err != nil || !refresh {
		return err
	}
	cmd, err := s.db.Exec(r.Context(), `UPDATE sessions SET refreshed_at=now(),expires_at=now()+interval '30 days'
		WHERE token_hash=$1 AND expires_at>now() AND refreshed_at<=now()-interval '1 hour'`, hash)
	if err == nil && cmd.RowsAffected() == 1 {
		s.cookie(w, r, c.Value, int(remembered.Seconds()))
	}
	return err
}

// Logout invalidates the session even if the old cookie is replayed.
func (s *Service) Logout(w http.ResponseWriter, r *http.Request) error {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return ErrUnauthorized
	}
	if err = s.revoke(r.Context(), c.Value); err != nil {
		return err
	}
	s.cookie(w, r, "", -1)
	return nil
}

func (s *Service) revoke(ctx context.Context, token string) error {
	_, err := s.db.Exec(ctx, "DELETE FROM sessions WHERE token_hash=$1", tokenHash(token))
	return err
}
