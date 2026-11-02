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
		if got, err := AllowedOrigins(); err != nil || len(got) != 0 {
			t.Fatalf("origins %q, %v, want none and no error", got, err)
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
		if got, err := AllowedOrigins(); err != nil || !slices.Equal(got, want) {
			t.Fatalf("origins %q, %v, want %q (trimmed, empties dropped)", got, err, want)
		}
	})
}

// TestAllowedOriginsTable pins the origin format: a browser sends lowercase
// scheme://host[:port] with no path and never a default port, so anything else could
// never match and is refused rather than silently ignored.
func TestAllowedOriginsTable(t *testing.T) {
	for _, tc := range []struct{ name, env string }{
		{"wildcard", "*"}, {"null", "null"}, {"path", "http://ok.test/path"},
		{"trailing slash", "http://ok.test/"}, {"scheme ftp", "ftp://x.test"},
		{"no scheme", "ok.test"}, {"empty port", "http://x.test:"},
		{"default port http", "http://x.test:80"}, {"default port https", "https://x.test:443"},
		{"default port ipv6", "http://[::1]:80"},
		{"uppercase", "HTTP://X.test"}, {"uppercase host", "http://X.test"},
		{"userinfo", "http://u@x.test"}, {"query", "http://x.test?a=1"},
		{"fragment", "http://x.test#f"}, {"wildcard host", "http://*.x.test"},
		{"empty host", "http://"}, {"port only", "http://:5173"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TSUKURU_ALLOWED_ORIGINS", tc.env)
			got, err := AllowedOrigins()
			if err == nil {
				t.Fatalf("%q accepted as %q, want an error", tc.env, got)
			}
			if !strings.Contains(err.Error(), tc.env) {
				t.Errorf("error %q does not name the entry %q", err, tc.env)
			}
		})
	}
	t.Run("one bad entry refuses the whole list", func(t *testing.T) {
		t.Setenv("TSUKURU_ALLOWED_ORIGINS", "http://ok.test,*")
		if got, err := AllowedOrigins(); err == nil || !strings.Contains(err.Error(), `"*"`) {
			t.Fatalf("got %q, %v, want an error naming \"*\"", got, err)
		}
	})
	t.Run("valid", func(t *testing.T) {
		t.Setenv("TSUKURU_ALLOWED_ORIGINS", " http://localhost:5173, https://a.example ,,https://b.example:8443,http://[::1]:5173")
		want := []string{"http://localhost:5173", "https://a.example", "https://b.example:8443", "http://[::1]:5173"}
		if got, err := AllowedOrigins(); err != nil || !slices.Equal(got, want) {
			t.Fatalf("got %q, %v, want %q", got, err, want)
		}
	})
	t.Run("80 and 443 are default only for their own scheme", func(t *testing.T) {
		t.Setenv("TSUKURU_ALLOWED_ORIGINS", "http://x.test:443,https://x.test:80")
		if got, err := AllowedOrigins(); err != nil || len(got) != 2 {
			t.Fatalf("got %q, %v, want both accepted", got, err)
		}
	})
}

// TestPublicURL pins TSUKURU_PUBLIC_URL: one https origin a browser could send, or
// nothing. Anything else is an error naming the var and the value.
func TestPublicURL(t *testing.T) {
	for _, env := range []string{"", "   "} {
		t.Setenv("TSUKURU_PUBLIC_URL", env)
		if got, err := PublicURL(); got != "" || err != nil {
			t.Fatalf("%q: got %q, %v, want off and no error", env, got, err)
		}
	}
	for _, tc := range []struct{ env, want string }{
		{"https://box.tail1234.ts.net", "https://box.tail1234.ts.net"},
		{"https://box.tail1234.ts.net:8443", "https://box.tail1234.ts.net:8443"},
		{"  https://box.ts.net ", "https://box.ts.net"},
	} {
		t.Setenv("TSUKURU_PUBLIC_URL", tc.env)
		if got, err := PublicURL(); got != tc.want || err != nil {
			t.Errorf("%q: got %q, %v, want %q", tc.env, got, err, tc.want)
		}
	}
	for _, env := range []string{
		"http://box.tail1234.ts.net", "https://box.ts.net:443", "https://box.ts.net/",
		"https://box.ts.net/x", "https://box.ts.net?a=1", "https://box.ts.net#f",
		"https://u:p@box.ts.net", "https://*.ts.net", "https://Box.ts.net", "https://",
		"https://box.ts.net:", "ftp://box.ts.net", "box.ts.net",
	} {
		t.Setenv("TSUKURU_PUBLIC_URL", env)
		got, err := PublicURL()
		if err == nil {
			t.Errorf("%q accepted as %q, want an error", env, got)
			continue
		}
		if want := `TSUKURU_PUBLIC_URL "` + env + `"`; !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %s", err, want)
		}
	}
	t.Setenv("TSUKURU_PUBLIC_URL", "http://box.tail1234.ts.net")
	if _, err := PublicURL(); err == nil || !strings.Contains(err.Error(), "https") {
		t.Errorf("http error %v does not say https", err)
	}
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

func TestCheckProvider(t *testing.T) {
	for in, want := range map[string]string{"": "opencode", "opencode": "opencode", "fake": "fake", "claude": "claude"} {
		t.Setenv("TSUKURU_PROVIDER", in)
		got, err := CheckProvider()
		if err != nil || got != want {
			t.Errorf("CheckProvider(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"claud", "Claude", "Fake", " fake", "opencode2"} {
		t.Setenv("TSUKURU_PROVIDER", in)
		_, err := CheckProvider()
		if err == nil {
			t.Fatalf("CheckProvider(%q) accepted it", in)
		}
		for _, w := range []string{"TSUKURU_PROVIDER", "opencode", "fake", "claude"} {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("the error for %q does not name %q: %v", in, w, err)
			}
		}
	}
}

func TestProvidersUnsetMeansAll(t *testing.T) {
	t.Setenv("TSUKURU_PROVIDER", "")
	got, err := Providers()
	if err != nil || !slices.Equal(got, []string{"claude", "opencode"}) {
		t.Errorf("Providers() = %v, %v; want [claude opencode]", got, err)
	}
}

func TestProvidersSetMeansOnly(t *testing.T) {
	for _, name := range []string{"opencode", "fake", "claude"} {
		t.Setenv("TSUKURU_PROVIDER", name)
		got, err := Providers()
		if err != nil || !slices.Equal(got, []string{name}) {
			t.Errorf("Providers(%q) = %v, %v; want [%s]", name, got, err, name)
		}
	}
}

func TestProvidersRejectsUnknown(t *testing.T) {
	for _, in := range []string{"Claude", "codex"} {
		t.Setenv("TSUKURU_PROVIDER", in)
		_, err := Providers()
		if err == nil {
			t.Fatalf("Providers(%q) accepted it", in)
		}
		for _, w := range []string{"TSUKURU_PROVIDER", "opencode", "fake", "claude"} {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("the error for %q does not name %q: %v", in, w, err)
			}
		}
	}
}

func TestClaudePermissionMode(t *testing.T) {
	for in, want := range map[string]string{"": "default", "default": "default", "acceptEdits": "acceptEdits"} {
		t.Setenv("TSUKURU_CLAUDE_PERMISSION_MODE", in)
		got, err := ClaudePermissionMode()
		if err != nil || got != want {
			t.Errorf("ClaudePermissionMode(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"bypassPermissions", "plan", "auto", "dontAsk", "AcceptEdits", " default", "x"} {
		t.Setenv("TSUKURU_CLAUDE_PERMISSION_MODE", in)
		_, err := ClaudePermissionMode()
		if err == nil {
			t.Fatalf("ClaudePermissionMode(%q) accepted it", in)
		}
		for _, w := range []string{"TSUKURU_CLAUDE_PERMISSION_MODE", "default", "acceptEdits"} {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("the error for %q does not name %q: %v", in, w, err)
			}
		}
		if strings.Contains(in, "bypass") && strings.Contains(err.Error(), in) {
			t.Errorf("the error echoes the rejected value %q: %v", in, err)
		}
	}
}

func TestExpoAccessToken(t *testing.T) {
	for in, want := range map[string]string{"": "", "  expo-secret-1 ": "expo-secret-1"} {
		t.Setenv("TSUKURU_EXPO_ACCESS_TOKEN", in)
		if got := ExpoAccessToken(); got != want {
			t.Fatalf("%q -> %q, want %q", in, got, want)
		}
	}
}
