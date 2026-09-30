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
