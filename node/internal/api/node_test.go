package api

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/schematest"
)

// nodeRig is newRig with the identity fields set, so the endpoint has something to say.
func nodeRig(t *testing.T) (*rig, time.Time) {
	t.Helper()
	g := newRig(t)
	started := time.Date(2026, 10, 2, 12, 30, 0, 0, time.UTC)
	c := cfg()
	c.NodeID, c.Version, c.StartedAt, c.ProviderName = "node-abc", "1.2.3", started, "fake"
	g.srv = New(c, g.svc, g.st, g.p)
	return g, started
}

func TestNodeEndpoint(t *testing.T) {
	g, started := nodeRig(t)
	rec := g.call("GET", "/node", "")
	g.want(rec, 200, "NodeInfo")
	var m map[string]any
	decode(t, rec, &m)
	if len(m) != 4 || m["node_id"] != "node-abc" || m["version"] != "1.2.3" || m["started_at"] != started.Format(time.RFC3339) {
		t.Fatalf("body = %v", m)
	}
	// a body carrying a pid is not a NodeInfo
	if schematest.Valid(t, "NodeInfo", []byte(`{"node_id":"a","version":"v","started_at":"2026-10-02T12:30:00Z","pid":7}`)) == nil {
		t.Error("NodeInfo accepted an extra pid field")
	}
	if rec2 := g.call("GET", "/node", ""); rec2.Body.String() != rec.Body.String() {
		t.Errorf("started_at changed between calls: %q vs %q", rec.Body, rec2.Body)
	}
}

func TestNodeEndpointAuthAndHost(t *testing.T) {
	g, _ := nodeRig(t)
	for _, kv := range [][]string{{"Authorization", ""}, {"Authorization", "Bearer wrong"}} {
		rec := g.call("GET", "/node", "", kv...)
		g.wantErr(rec, 401, "unauthorized")
		if strings.Contains(rec.Body.String(), "node-abc") {
			t.Error("a 401 body leaks the node id")
		}
	}
	rec := httptest.NewRequest("GET", "http://evil.example/api/v1/node", nil)
	rec.Header.Set("Authorization", "Bearer "+tok)
	w := httptest.NewRecorder()
	g.srv.ServeHTTP(w, rec)
	g.wantErr(w, 403, "host_forbidden")
	g.wantErr(g.call("GET", "/node", "", "Origin", "http://evil.example"), 403, "origin_forbidden")
	g.wantErr(g.call("POST", "/node", "{}"), 405, "method_not_allowed")
}

func TestNodeEndpointIsPure(t *testing.T) {
	g, _ := nodeRig(t)
	g.seed(2)
	before, _ := g.st.Head(ctx)
	changed := g.st.Changed()
	for range 3 {
		g.want(g.call("GET", "/node", ""), 200, "NodeInfo")
	}
	if after, _ := g.st.Head(ctx); after != before {
		t.Errorf("head %d -> %d: the endpoint wrote a row", before, after)
	}
	select {
	case <-changed:
		t.Error("Changed fired")
	default:
	}
}

func TestNodeInfoDocumented(t *testing.T) {
	doc := schematest.Doc(t)
	s, _ := doc["components"].(map[string]any)["schemas"].(map[string]any)["NodeInfo"].(map[string]any)
	if s["additionalProperties"] != false || len(s["required"].([]any)) != 4 || len(s["properties"].(map[string]any)) != 4 {
		t.Errorf("NodeInfo = %v, want 4 required properties and additionalProperties false", s)
	}
	op := doc["paths"].(map[string]any)["/api/v1/node"].(map[string]any)["get"].(map[string]any)
	if op["security"] == nil || op["responses"].(map[string]any)["200"] == nil {
		t.Errorf("getNode = %v", op)
	}
}

func TestNodeInfoIncludesProvider(t *testing.T) {
	g, _ := nodeRig(t)
	rec := g.call("GET", "/node", "")
	g.want(rec, 200, "NodeInfo")
	var body struct {
		Provider map[string]json.RawMessage `json:"provider"`
	}
	decode(t, rec, &body)
	if string(body.Provider["name"]) != `"fake"` || len(body.Provider) != 2 {
		t.Fatalf("provider = %v, want name fake and capabilities only", body.Provider)
	}
	var caps map[string]bool
	if err := json.Unmarshal(body.Provider["capabilities"], &caps); err != nil {
		t.Fatalf("capabilities: %v", err)
	}
	// the fake's defaults: session creation, durable permissions, transcripts, queued prompts and usage
	want := map[string]bool{"start_session": true, "always_reply": false, "permissions_durable": true, "transcripts": true, "queued_prompts": true, "usage": true}
	if len(caps) != len(want) {
		t.Fatalf("capabilities = %v, want exactly six booleans", caps)
	}
	for k, v := range want {
		if got, ok := caps[k]; !ok || got != v {
			t.Errorf("capabilities[%s] = %v (present %v), want %v", k, got, ok, v)
		}
	}
}

// S3.2: GET /node reports the usage flag of the live provider, on and off, schema-valid either way
func TestNodeReportsUsageCapability(t *testing.T) {
	for _, on := range []bool{true, false} {
		g, _ := nodeRig(t)
		g.f.SetCapabilities(provider.Capabilities{Transcripts: true, Usage: on})
		rec := g.call("GET", "/node", "")
		g.want(rec, 200, "NodeInfo")
		var body struct {
			Provider struct {
				Caps map[string]bool `json:"capabilities"`
			} `json:"provider"`
		}
		decode(t, rec, &body)
		if got, ok := body.Provider.Caps["usage"]; !ok || got != on {
			t.Errorf("usage = %v (present %v), want %v", got, ok, on)
		}
	}
}

func TestNodeInfoReportsOverriddenCapabilities(t *testing.T) {
	g, _ := nodeRig(t)
	g.f.SetCapabilities(provider.Capabilities{PermissionsDurable: false, Transcripts: true})
	var body struct {
		Provider struct {
			Name string          `json:"name"`
			Caps map[string]bool `json:"capabilities"`
		} `json:"provider"`
	}
	decode(t, g.call("GET", "/node", ""), &body)
	if body.Provider.Caps["permissions_durable"] || body.Provider.Caps["queued_prompts"] || !body.Provider.Caps["transcripts"] {
		t.Errorf("capabilities = %v, want the live provider's values", body.Provider.Caps)
	}
}

func TestNodeInfoMissingProviderFailsResponseValidation(t *testing.T) {
	base := `"node_id":"a","version":"v","started_at":"2026-10-02T12:30:00Z"`
	if schematest.Valid(t, "NodeInfo", []byte(`{`+base+`}`)) == nil {
		t.Error("NodeInfo accepted a body without provider")
	}
	const caps = `"start_session":false,"always_reply":false,"permissions_durable":true,"transcripts":true,"queued_prompts":true`
	full := `{` + base + `,"provider":{"name":"fake","capabilities":{` + caps + `,"usage":true}}}`
	if err := schematest.Valid(t, "NodeInfo", []byte(full)); err != nil {
		t.Errorf("a complete NodeInfo was refused: %v", err)
	}
	// A Node with no provider available at startup names none.
	none := `{` + base + `,"provider":{"name":"","capabilities":{` + caps + `,"usage":true}}}`
	if err := schematest.Valid(t, "NodeInfo", []byte(none)); err != nil {
		t.Errorf("a NodeInfo naming no provider was refused: %v", err)
	}
	for name, bad := range map[string]string{
		"missing capability": `{` + base + `,"provider":{"name":"fake","capabilities":{"start_session":false}}}`,
		"missing usage":      `{` + base + `,"provider":{"name":"fake","capabilities":{` + caps + `}}}`,
		"extra capability":   `{` + base + `,"provider":{"name":"fake","capabilities":{` + caps + `,"usage":true,"x":true}}}`,
		"extra provider key": `{` + base + `,"provider":{"name":"fake","version":"1","capabilities":{` + caps + `,"usage":true}}}`,
	} {
		if schematest.Valid(t, "NodeInfo", []byte(bad)) == nil {
			t.Errorf("%s: NodeInfo accepted it", name)
		}
	}
}

func TestNodeInfoUnauthenticated401NoProvider(t *testing.T) {
	g, _ := nodeRig(t)
	for _, kv := range [][]string{{"Authorization", ""}, {"Authorization", "Bearer wrong"}} {
		rec := g.call("GET", "/node", "", kv...)
		g.wantErr(rec, 401, "unauthorized")
		for _, leak := range []string{"provider", "capabilities", "fake", "permissions_durable"} {
			if strings.Contains(rec.Body.String(), leak) {
				t.Errorf("a 401 body carries %q: %s", leak, rec.Body)
			}
		}
	}
}
