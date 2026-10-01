// Package config reads Node settings from the environment.
package config

import (
	"os"
	"path/filepath"
	"strings"
)

// DBPath returns TSUKURU_DB_PATH, defaulting to <user config dir>/tsukuru/tsukuru.db.
// It fails when the OS has no user config dir; it never falls back to the cwd.
func DBPath() (string, error) {
	if p := os.Getenv("TSUKURU_DB_PATH"); p != "" {
		return p, nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "tsukuru", "tsukuru.db"), nil
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// Addr returns TSUKURU_ADDR, defaulting to 127.0.0.1:7878 (port 0 picks a free port).
func Addr() string { return env("TSUKURU_ADDR", "127.0.0.1:7878") }

// Provider returns TSUKURU_PROVIDER, defaulting to opencode ("fake" selects the fake).
func Provider() string { return env("TSUKURU_PROVIDER", "opencode") }

// Token returns TSUKURU_TOKEN; empty means the Node generates one.
func Token() string { return os.Getenv("TSUKURU_TOKEN") }

// AllowedOrigins returns the TSUKURU_ALLOWED_ORIGINS comma list, trimmed, empties dropped.
func AllowedOrigins() (out []string) {
	for _, o := range strings.Split(os.Getenv("TSUKURU_ALLOWED_ORIGINS"), ",") {
		if o = strings.TrimSpace(o); o != "" {
			out = append(out, o)
		}
	}
	return out
}

// WebDir returns TSUKURU_WEB_DIR, verbatim and untrimmed; empty means unset and the
// Node serves no static files.
func WebDir() string { return os.Getenv("TSUKURU_WEB_DIR") }

// OpenCodeURL returns TSUKURU_OPENCODE_URL, defaulting to http://127.0.0.1:4096.
func OpenCodeURL() string { return env("TSUKURU_OPENCODE_URL", "http://127.0.0.1:4096") }

// OpenCodePassword returns TSUKURU_OPENCODE_PASSWORD; empty means no auth.
func OpenCodePassword() string { return os.Getenv("TSUKURU_OPENCODE_PASSWORD") }
