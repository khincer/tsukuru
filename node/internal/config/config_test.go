package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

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

func TestNodeEnv(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		for _, k := range []string{"TSUKURU_ADDR", "TSUKURU_PROVIDER", "TSUKURU_TOKEN", "TSUKURU_ALLOWED_ORIGINS"} {
			t.Setenv(k, "")
		}
		if got := Addr(); got != "127.0.0.1:7878" {
			t.Fatalf("addr %q", got)
		}
		if got := Provider(); got != "opencode" {
			t.Fatalf("provider %q", got)
		}
		if got := Token(); got != "" {
			t.Fatalf("token %q, want empty (generate one)", got)
		}
		if got := AllowedOrigins(); len(got) != 0 {
			t.Fatalf("origins %q, want none", got)
		}
	})
	t.Run("overrides", func(t *testing.T) {
		t.Setenv("TSUKURU_ADDR", "127.0.0.1:0")
		t.Setenv("TSUKURU_PROVIDER", "fake")
		t.Setenv("TSUKURU_TOKEN", "tok")
		t.Setenv("TSUKURU_ALLOWED_ORIGINS", "http://a.example:1, http://b.example ,,")
		if got := Addr(); got != "127.0.0.1:0" {
			t.Fatalf("addr %q", got)
		}
		if got := Provider(); got != "fake" {
			t.Fatalf("provider %q", got)
		}
		if got := Token(); got != "tok" {
			t.Fatalf("token %q", got)
		}
		want := []string{"http://a.example:1", "http://b.example"}
		if got := AllowedOrigins(); !slices.Equal(got, want) {
			t.Fatalf("origins %q, want %q (trimmed, empties dropped)", got, want)
		}
	})
}

func TestWebDir(t *testing.T) {
	t.Run("unset is empty", func(t *testing.T) {
		t.Setenv("TSUKURU_WEB_DIR", "")
		if got := WebDir(); got != "" {
			t.Fatalf("web dir %q, want empty (unset)", got)
		}
	})
	t.Run("set verbatim", func(t *testing.T) {
		for _, want := range []string{`C:\srv\dist`, "../web/dist", "dist", `/tmp/x/`, "sp ace/di r"} {
			t.Setenv("TSUKURU_WEB_DIR", want)
			if got := WebDir(); got != want {
				t.Fatalf("web dir %q, want %q (verbatim, untrimmed)", got, want)
			}
		}
	})
}

func TestDBPath(t *testing.T) {
	t.Run("override", func(t *testing.T) {
		t.Setenv("TSUKURU_DB_PATH", "/x/y.db")
		got, err := DBPath()
		if err != nil || got != "/x/y.db" {
			t.Fatalf("got %q, %v", got, err)
		}
	})
	t.Run("default is under the user config dir", func(t *testing.T) {
		home := t.TempDir()
		// one of these decides UserConfigDir on windows / linux / darwin
		t.Setenv("APPDATA", home)
		t.Setenv("XDG_CONFIG_HOME", home)
		t.Setenv("HOME", home)
		t.Setenv("TSUKURU_DB_PATH", "")
		base, err := os.UserConfigDir()
		if err != nil {
			t.Fatal(err)
		}
		got, err := DBPath()
		if err != nil {
			t.Fatal(err)
		}
		if want := filepath.Join(base, "tsukuru", "tsukuru.db"); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
		if !strings.HasPrefix(got, home) {
			t.Fatalf("%q is not under the pinned config root %q", got, home)
		}
	})
	t.Run("no config dir is an error, not a cwd fallback", func(t *testing.T) {
		t.Setenv("APPDATA", "")
		t.Setenv("XDG_CONFIG_HOME", "")
		t.Setenv("HOME", "")
		t.Setenv("TSUKURU_DB_PATH", "")
		if got, err := DBPath(); err == nil {
			t.Fatalf("got %q, nil error", got)
		}
	})
}
