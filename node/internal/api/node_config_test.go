package api

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"tsukuru/node/internal/schematest"
)

// configRig is newRig serving a Config the test adjusts, so /node/config has inputs to report.
func configRig(t *testing.T, mut func(*Config)) *rig {
	t.Helper()
	g := newRig(t)
	c := cfg()
	c.NodeID, c.Version, c.StartedAt, c.ProviderName = "node-abc", "1.2.3", time.Unix(0, 0), "fake"
	c.ListenAddr = "127.0.0.1:7878"
	if mut != nil {
		mut(&c)
	}
	g.srv = New(c, g.svc, g.st, g.p)
	return g
}

// The whole body, byte for byte: a fixed allowlist, so a new key is a test failure, never a leak.
func TestNodeConfigEndpoint(t *testing.T) {
	for name, tc := range map[string]struct {
		mut  func(*Config)
		want string
	}{
		"opencode, public URL, web dir": {func(c *Config) {
			c.ProviderName, c.OpenCodeURL, c.ClaudePermissionMode = "opencode", "http://127.0.0.1:4096", "acceptEdits"
			c.Members = []string{"opencode"}
			c.PublicOrigin, c.Web = "https://box.ts.net", fstest.MapFS{"index.html": {Data: []byte("x")}}
		}, `{"listen_addr":"127.0.0.1:7878","public_url":"https://box.ts.net","allowed_origins":["http://app.example:5173"],"static_token":true,"web_client":"directory","claude_permission_mode":null,"opencode_url":"http://127.0.0.1:4096"}`},
		"claude, embedded web": {func(c *Config) {
			c.ProviderName, c.ClaudePermissionMode, c.OpenCodeURL = "claude", "acceptEdits", "http://127.0.0.1:4096"
			c.Members = []string{"claude"}
			c.Web, c.WebEmbedded = fstest.MapFS{"index.html": {Data: []byte("x")}}, true
		}, `{"listen_addr":"127.0.0.1:7878","public_url":null,"allowed_origins":["http://app.example:5173"],"static_token":true,"web_client":"embedded","claude_permission_mode":"acceptEdits","opencode_url":null}`},
		"fake, no web, no extra origins": {func(c *Config) {
			c.ExtraOrigins, c.ClaudePermissionMode, c.OpenCodeURL = nil, "default", "http://127.0.0.1:4096"
			c.Members = []string{"fake"}
		}, `{"listen_addr":"127.0.0.1:7878","public_url":null,"allowed_origins":[],"static_token":true,"web_client":"none","claude_permission_mode":null,"opencode_url":null}`},
		// Each configured member's setting is reported, whichever of them came up first.
		"claude and opencode, opencode first available": {func(c *Config) {
			c.ProviderName, c.ClaudePermissionMode, c.OpenCodeURL = "opencode", "acceptEdits", "http://127.0.0.1:4096"
			c.Members = []string{"claude", "opencode"}
		}, `{"listen_addr":"127.0.0.1:7878","public_url":null,"allowed_origins":["http://app.example:5173"],"static_token":true,"web_client":"none","claude_permission_mode":"acceptEdits","opencode_url":"http://127.0.0.1:4096"}`},
		"claude and opencode, none available": {func(c *Config) {
			c.ProviderName, c.ClaudePermissionMode, c.OpenCodeURL = "", "default", "http://127.0.0.1:4096"
			c.Members = []string{"claude", "opencode"}
		}, `{"listen_addr":"127.0.0.1:7878","public_url":null,"allowed_origins":["http://app.example:5173"],"static_token":true,"web_client":"none","claude_permission_mode":"default","opencode_url":"http://127.0.0.1:4096"}`},
	} {
		t.Run(name, func(t *testing.T) {
			g := configRig(t, tc.mut)
			rec := g.call("GET", "/node/config", "")
			g.want(rec, 200, "NodeConfig")
			if got := strings.TrimSpace(rec.Body.String()); got != tc.want {
				t.Errorf("body\n got %s\nwant %s", got, tc.want)
			}
		})
	}
}

// static_token says whether TSUKURU_TOKEN is set, and nothing else about it.
func TestNodeConfigStaticTokenUnset(t *testing.T) {
	g := newRig(t)
	creds, err := NewCreds(ctx, g.st, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := cfg()
	c.Token, c.Creds, c.ProviderName, c.ListenAddr = "", creds, "fake", "127.0.0.1:7878"
	g.srv = New(c, g.svc, g.st, g.p)
	_, cred, _, err := creds.exchange(ctx, creds.Code(), "t")
	if err != nil {
		t.Fatal(err)
	}
	rec := g.call("GET", "/node/config", "", "Authorization", "Bearer "+cred)
	g.want(rec, 200, "NodeConfig")
	var m map[string]any
	decode(t, rec, &m)
	if m["static_token"] != false {
		t.Errorf("static_token = %v, want false", m["static_token"])
	}
	if strings.Contains(rec.Body.String(), cred) {
		t.Error("the body carries the credential that read it")
	}
}

// The OpenCode URL is served as its origin only: userinfo, path, query and fragment can carry
// a secret, and a value the Node could not use is null rather than echoed.
func TestNodeConfigOpenCodeURLIsReducedToItsOrigin(t *testing.T) {
	const sentinel = "S3NT1NELs3cr3t"
	var logs bytes.Buffer
	for raw, want := range map[string]any{
		"http://opencode:" + sentinel + "@127.0.0.1:4096/" + sentinel + "?k=" + sentinel + "#" + sentinel: "http://127.0.0.1:4096",
		"https://oc.example/":      "https://oc.example",
		"https://[::1]:4096":       "https://[::1]:4096",
		"ftp://oc.example":         nil,
		"http://" + sentinel + "%": nil,
		"/just/a/" + sentinel:      nil,
		"":                         nil,
	} {
		g := configRig(t, func(c *Config) {
			c.ProviderName, c.OpenCodeURL, c.Members = "opencode", raw, []string{"opencode"}
			c.Log = slog.New(slog.NewTextHandler(&logs, nil))
		})
		rec := g.call("GET", "/node/config", "")
		g.want(rec, 200, "NodeConfig")
		var m map[string]any
		decode(t, rec, &m)
		if m["opencode_url"] != want {
			t.Errorf("%q: opencode_url = %v, want %v", raw, m["opencode_url"], want)
		}
		if strings.Contains(rec.Body.String(), sentinel) {
			t.Errorf("%q: the body carries the sentinel: %s", raw, rec.Body)
		}
	}
	if logs.Len() == 0 || strings.Contains(logs.String(), sentinel) {
		t.Errorf("the log is empty or carries the sentinel:\n%s", logs.String())
	}
}

func TestNodeConfigAuthAndHost(t *testing.T) {
	g := configRig(t, func(c *Config) {
		c.ProviderName, c.OpenCodeURL, c.Members = "opencode", "http://127.0.0.1:4096", []string{"opencode"}
	})
	for _, kv := range [][]string{{"Authorization", ""}, {"Authorization", "Bearer wrong"}} {
		rec := g.call("GET", "/node/config", "", kv...)
		g.wantErr(rec, 401, "unauthorized")
		for _, leak := range []string{"listen_addr", "127.0.0.1", "opencode", "app.example", "static_token"} {
			if strings.Contains(rec.Body.String(), leak) {
				t.Errorf("a 401 body carries %q: %s", leak, rec.Body)
			}
		}
	}
	g.wantErr(g.call("GET", "/node/config", "", "Origin", "http://evil.example"), 403, "origin_forbidden")
	g.wantErr(g.call("POST", "/node/config", "{}"), 405, "method_not_allowed")
}

func TestNodeConfigDocumented(t *testing.T) {
	doc := schematest.Doc(t)
	s, _ := doc["components"].(map[string]any)["schemas"].(map[string]any)["NodeConfig"].(map[string]any)
	if s == nil || s["additionalProperties"] != false || len(s["required"].([]any)) != 7 || len(s["properties"].(map[string]any)) != 7 {
		t.Fatalf("NodeConfig = %v, want 7 required properties and additionalProperties false", s)
	}
	item, _ := doc["paths"].(map[string]any)["/api/v1/node/config"].(map[string]any)
	op, _ := item["get"].(map[string]any)
	if len(item) != 1 || op == nil || op["operationId"] != "getNodeConfig" || op["security"] == nil {
		t.Errorf("/api/v1/node/config = %v, want only a secured get named getNodeConfig", item)
	}
	ok := `{"listen_addr":"127.0.0.1:7878","public_url":null,"allowed_origins":[],"static_token":false,"web_client":"none","claude_permission_mode":null,"opencode_url":null}`
	if err := schematest.Valid(t, "NodeConfig", []byte(ok)); err != nil {
		t.Errorf("a complete NodeConfig was refused: %v", err)
	}
	var base map[string]any
	if err := json.Unmarshal([]byte(ok), &base); err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(map[string]any){
		"an extra token key":    func(m map[string]any) { m["token"] = "x" },
		"a missing field":       func(m map[string]any) { delete(m, "web_client") },
		"an unknown web client": func(m map[string]any) { m["web_client"] = "remote" },
		"a skip-the-human mode": func(m map[string]any) { m["claude_permission_mode"] = "bypassPermissions" },
		"a string static_token": func(m map[string]any) { m["static_token"] = "tok" },
	} {
		m := map[string]any{}
		for k, v := range base {
			m[k] = v
		}
		edit(m)
		b, _ := json.Marshal(m)
		if schematest.Valid(t, "NodeConfig", b) == nil {
			t.Errorf("%s: NodeConfig accepted %s", name, b)
		}
	}
}
