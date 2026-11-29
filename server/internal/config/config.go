// Package config validates the service's environment at startup.
package config

import (
	"errors"
	"fmt"
	"net/netip"
	"os"
	"strconv"
	"strings"
)

// Config contains validated service settings.
type Config struct {
	DatabaseURL, Password, Staging, Listen, WebshareURL string
	SFTPHost, SFTPPort, SFTPUsername, SFTPPassword      string
	Parallel                                            int
	Trusted                                             []netip.Prefix
}

func setting(name, fallback string) string {
	if v, ok := os.LookupEnv(name); ok {
		return v
	}
	return fallback
}

// Load rejects incomplete credentials and limits download concurrency to two.
func Load() (Config, error) {
	c := Config{
		DatabaseURL: os.Getenv("DATABASE_URL"), Password: os.Getenv("APP_PASSWORD"),
		Staging: setting("STAGING_DIR", "/data/staging"), Listen: setting("LISTEN_ADDR", ":8080"),
		WebshareURL: setting("WEBSHARE_BASE_URL", "https://webshare.cz"),
		SFTPHost:    os.Getenv("SFTP_HOST"), SFTPPort: setting("SFTP_PORT", "22"),
		SFTPUsername: os.Getenv("SFTP_USERNAME"), SFTPPassword: os.Getenv("SFTP_PASSWORD"),
	}
	for k, v := range map[string]string{"APP_PASSWORD": c.Password, "DATABASE_URL": c.DatabaseURL, "SFTP_HOST": c.SFTPHost, "SFTP_USERNAME": c.SFTPUsername, "SFTP_PASSWORD": c.SFTPPassword, "STAGING_DIR": c.Staging, "LISTEN_ADDR": c.Listen} {
		if v == "" {
			return c, fmt.Errorf("%s is required", k)
		}
	}
	n, err := strconv.Atoi(setting("MAX_PARALLEL_DOWNLOADS", "2"))
	if err != nil || n < 1 || n > 2 {
		return c, errors.New("MAX_PARALLEL_DOWNLOADS must be 1 or 2")
	}
	c.Parallel = n
	port, err := strconv.Atoi(c.SFTPPort)
	if err != nil || port < 1 || port > 65535 {
		return c, errors.New("invalid SFTP_PORT")
	}
	if v := os.Getenv("TRUSTED_PROXIES"); v != "" {
		for _, s := range strings.Split(v, ",") {
			p, err := netip.ParsePrefix(strings.TrimSpace(s))
			if err != nil {
				return c, fmt.Errorf("TRUSTED_PROXIES: %w", err)
			}
			c.Trusted = append(c.Trusted, p)
		}
	}
	return c, nil
}
