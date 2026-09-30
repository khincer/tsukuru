package config

import "testing"

func TestOpenCodeEnv(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		t.Setenv("TSUKURU_OPENCODE_URL", "")
		t.Setenv("TSUKURU_OPENCODE_PASSWORD", "")
		if got := OpenCodeURL(); got != "http://127.0.0.1:4096" {
			t.Fatalf("url %q", got)
		}
		if got := OpenCodePassword(); got != "" {
			t.Fatalf("password %q, want empty", got)
		}
	})
	t.Run("overrides", func(t *testing.T) {
		t.Setenv("TSUKURU_OPENCODE_URL", "https://oc.example:9")
		t.Setenv("TSUKURU_OPENCODE_PASSWORD", "pw")
		if got := OpenCodeURL(); got != "https://oc.example:9" {
			t.Fatalf("url %q", got)
		}
		if got := OpenCodePassword(); got != "pw" {
			t.Fatalf("password %q", got)
		}
	})
}
