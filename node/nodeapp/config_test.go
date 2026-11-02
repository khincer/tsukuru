package nodeapp

import (
	"encoding/json"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/fake"
)

// TestRunEffectiveConfigNeverCarriesASecret is the sentinel-secret test: every secret-bearing
// variable the Node or its providers read holds one sentinel, GET /node/config is answered
// through the real listener (and refused once without a credential), and the sentinel is in
// neither the body nor stderr, which carries the Node's whole log. It runs for each provider
// whose settings the endpoint reports; the provider itself is the fake, so no real CLI starts.
func TestRunEffectiveConfigNeverCarriesASecret(t *testing.T) {
	const sentinel = "S3NT1NELs3cr3t"
	token := sentinel + "_0123456789abcdefghijklmnop" // passes the TSUKURU_TOKEN format
	for _, prov := range []string{"opencode", "claude", "fake", ""} {
		t.Run("["+prov+"]", func(t *testing.T) {
			// Fakes named like the members TSUKURU_PROVIDER selects (both when unset).
			names := []string{prov}
			if prov == "" {
				names = []string{"claude", "opencode"}
			}
			swapMembers(t, func() ([]provider.Member, error) {
				var ms []provider.Member
				for _, name := range names {
					ms = append(ms, provider.Member{Name: name, P: fake.New()})
				}
				return ms, nil
			})
			db := filepath.Join(t.TempDir(), "dbdir-marker", "tsukuru.db")
			n := start(t, map[string]string{
				"TSUKURU_PROVIDER":               prov,
				"TSUKURU_TOKEN":                  token,
				"TSUKURU_DB_PATH":                db,
				"TSUKURU_OPENCODE_PASSWORD":      sentinel,
				"TSUKURU_OPENCODE_URL":           "http://opencode:" + sentinel + "@127.0.0.1:4096/" + sentinel + "?k=" + sentinel,
				"TSUKURU_CLAUDE_PERMISSION_MODE": "acceptEdits",
				"TSUKURU_CLAUDE_BIN":             filepath.Join(t.TempDir(), sentinel, "claude"),
				"CLAUDE_CONFIG_DIR":              filepath.Join(t.TempDir(), sentinel),
				"CLAUDE_CODE_OAUTH_TOKEN":        sentinel,
				"ANTHROPIC_API_KEY":              sentinel,
				"ANTHROPIC_AUTH_TOKEN":           sentinel,
			})
			base := strings.TrimSuffix(n.open(), "/")
			if code, _ := call(t, "GET", base+"/api/v1/node/config", "", ""); code != 401 {
				t.Errorf("without a credential: %d, want 401", code)
			}
			code, body := call(t, "GET", base+"/api/v1/node/config", token, "")
			n.cancel()
			if c := n.exit(); c != 0 {
				t.Errorf("exit %d, want 0", c)
			}
			if code != 200 {
				t.Fatalf("GET /node/config: %d %q", code, body)
			}
			out := n.out.String()
			if !strings.Contains(out, "/api/v1/node/config") {
				t.Errorf("stderr has no request line for the endpoint, so it proves nothing:\n%s", out)
			}
			for where, s := range map[string]string{"body": body, "stderr": out} {
				if strings.Contains(strings.ToLower(s), strings.ToLower(sentinel)) {
					t.Errorf("the sentinel reached the %s:\n%s", where, s)
				}
			}
			if strings.Contains(body, "dbdir-marker") {
				t.Errorf("the body carries the DB path: %s", body)
			}
			var m map[string]any
			if err := json.Unmarshal([]byte(body), &m); err != nil {
				t.Fatal(err)
			}
			_, port, _ := net.SplitHostPort(strings.TrimPrefix(base, "http://"))
			wantURL, wantMode := any(nil), any(nil)
			if slices.Contains(names, "opencode") {
				wantURL = "http://127.0.0.1:4096"
			}
			if slices.Contains(names, "claude") {
				wantMode = "acceptEdits"
			}
			if len(m) != 7 || m["listen_addr"] != "127.0.0.1:"+port || m["static_token"] != true || m["web_client"] != "none" ||
				m["public_url"] != nil || m["opencode_url"] != wantURL || m["claude_permission_mode"] != wantMode {
				t.Errorf("config = %v", m)
			}
		})
	}
}

// web_client names where the served client comes from: the embedder's FS, or TSUKURU_WEB_DIR.
func TestRunEffectiveConfigWebClient(t *testing.T) {
	read := func(n *node) any {
		t.Helper()
		base := strings.TrimSuffix(n.open(), "/")
		code, body := call(t, "GET", base+"/api/v1/node/config", n.tok, "")
		var m map[string]any
		if code != 200 || json.Unmarshal([]byte(body), &m) != nil {
			t.Fatalf("GET /node/config: %d %q", code, body)
		}
		return m["web_client"]
	}
	if got := read(begin(t, nil, func(o *Options) { o.Web = webMap() })); got != "embedded" {
		t.Errorf("with an embedded FS: web_client = %v, want embedded", got)
	}
	if got := read(start(t, map[string]string{"TSUKURU_WEB_DIR": webFixture(t)})); got != "directory" {
		t.Errorf("with TSUKURU_WEB_DIR: web_client = %v, want directory", got)
	}
}
