// Package config reads Node settings from the environment.
package config

import (
	"errors"
	"fmt"
	"net/url"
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

// providers are the TSUKURU_PROVIDER values the Node accepts.
var providers = []string{"opencode", "fake", "claude"}

// CheckProvider returns the validated TSUKURU_PROVIDER (opencode when unset). Any other
// value is an error naming the allowed ones: a typo must never silently run another provider.
func CheckProvider() (string, error) {
	name := Provider()
	for _, p := range providers {
		if name == p {
			return name, nil
		}
	}
	return "", fmt.Errorf("TSUKURU_PROVIDER %q is not supported; use one of: %s", name, strings.Join(providers, ", "))
}

// Providers returns the providers the Node runs: every real one (claude, opencode) when
// TSUKURU_PROVIDER is unset, only the named one when it is set. The fake is never part of
// the default set. An unsupported value is the same error CheckProvider returns.
func Providers() ([]string, error) {
	if os.Getenv("TSUKURU_PROVIDER") == "" {
		return []string{"claude", "opencode"}, nil
	}
	name, err := CheckProvider()
	if err != nil {
		return nil, err
	}
	return []string{name}, nil
}

// claudeModes are the TSUKURU_CLAUDE_PERMISSION_MODE values the Node accepts. Anything that
// skips the human (bypassPermissions, dontAsk, auto, plan) is deliberately absent.
var claudeModes = []string{"default", "acceptEdits"}

// ClaudePermissionMode returns the validated TSUKURU_CLAUDE_PERMISSION_MODE (default when
// unset). Any other value is an error naming the allowed ones; it never echoes the value.
func ClaudePermissionMode() (string, error) {
	mode := env("TSUKURU_CLAUDE_PERMISSION_MODE", "default")
	for _, m := range claudeModes {
		if mode == m {
			return mode, nil
		}
	}
	return "", fmt.Errorf("TSUKURU_CLAUDE_PERMISSION_MODE is not supported; use one of: %s", strings.Join(claudeModes, ", "))
}

// Token returns TSUKURU_TOKEN; empty means there is no static token, and pairing is the
// only way in. The Node mints none.
func Token() string { return os.Getenv("TSUKURU_TOKEN") }

// AllowedOrigins returns the TSUKURU_ALLOWED_ORIGINS comma list, trimmed, empties dropped.
// Origins are matched as exact strings against what a browser sends, so an entry that
// no browser could send (uppercase, a path, a wildcard, an empty or default port) is an
// error naming it, never a silently dead allowlist row.
func AllowedOrigins() (out []string, err error) {
	for _, o := range strings.Split(os.Getenv("TSUKURU_ALLOWED_ORIGINS"), ",") {
		if o = strings.TrimSpace(o); o == "" {
			continue
		}
		if err := checkOrigin(o); err != nil {
			return nil, fmt.Errorf("TSUKURU_ALLOWED_ORIGINS entry %q: %w", o, err)
		}
		out = append(out, o)
	}
	return out, nil
}

// PublicURL returns TSUKURU_PUBLIC_URL, trimmed: the one https origin a reverse proxy
// (tailscale serve) shows browsers. Empty means unset. It must pass checkOrigin and be
// https, so the Node can allow exactly that Host and Origin; anything else is an error
// naming the value (it is not a secret).
func PublicURL() (string, error) {
	o := strings.TrimSpace(os.Getenv("TSUKURU_PUBLIC_URL"))
	if o == "" {
		return "", nil
	}
	err := checkOrigin(o)
	if err == nil && !strings.HasPrefix(o, "https://") {
		err = errors.New("scheme must be https")
	}
	if err != nil {
		return "", fmt.Errorf("TSUKURU_PUBLIC_URL %q: %w", o, err)
	}
	return o, nil
}

// checkOrigin accepts only lowercase http(s)://host[:port] with a non-default port.
func checkOrigin(o string) error {
	u, err := url.Parse(o)
	switch {
	case err != nil:
		return err
	case u.Scheme != "http" && u.Scheme != "https":
		return errors.New("scheme must be http or https")
	case o != strings.ToLower(o):
		return errors.New("must be lowercase")
	case o != u.Scheme+"://"+u.Host: // path, query, fragment, userinfo, trailing slash
		return errors.New("must be exactly scheme://host[:port]")
	case u.Hostname() == "" || strings.Contains(o, "*"):
		return errors.New("needs a concrete host, no wildcard")
	case strings.HasSuffix(u.Host, ":"):
		return errors.New("empty port")
	case u.Port() == "80" && u.Scheme == "http", u.Port() == "443" && u.Scheme == "https":
		return errors.New("default port: browsers omit it, so the entry could never match")
	}
	return nil
}

// WebDir returns TSUKURU_WEB_DIR, verbatim and untrimmed; empty means unset and the
// Node serves no static files.
func WebDir() string { return os.Getenv("TSUKURU_WEB_DIR") }

// OpenCodeURL returns TSUKURU_OPENCODE_URL, defaulting to http://127.0.0.1:4096.
func OpenCodeURL() string { return env("TSUKURU_OPENCODE_URL", "http://127.0.0.1:4096") }

// OpenCodePassword returns TSUKURU_OPENCODE_PASSWORD; empty means no auth.
func OpenCodePassword() string { return os.Getenv("TSUKURU_OPENCODE_PASSWORD") }

// ExpoAccessToken returns TSUKURU_EXPO_ACCESS_TOKEN, trimmed; empty means the Expo push
// client sends no Authorization header. It is a secret: callers add it to the scrub list.
func ExpoAccessToken() string { return strings.TrimSpace(os.Getenv("TSUKURU_EXPO_ACCESS_TOKEN")) }
