// Package config reads Node settings from the environment.
package config

import "os"

// DBPath returns TSUKURU_DB_PATH, defaulting to tsukuru.db.
func DBPath() string {
	if p := os.Getenv("TSUKURU_DB_PATH"); p != "" {
		return p
	}
	return "tsukuru.db"
}

// OpenCodeURL returns TSUKURU_OPENCODE_URL, defaulting to http://127.0.0.1:4096.
func OpenCodeURL() string {
	if u := os.Getenv("TSUKURU_OPENCODE_URL"); u != "" {
		return u
	}
	return "http://127.0.0.1:4096"
}

// OpenCodePassword returns TSUKURU_OPENCODE_PASSWORD; empty means no auth.
func OpenCodePassword() string { return os.Getenv("TSUKURU_OPENCODE_PASSWORD") }
