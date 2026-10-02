package api

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"tsukuru/node/internal/schematest"
)

// nodeRig is newRig with the identity fields set, so the endpoint has something to say.
func nodeRig(t *testing.T) (*rig, time.Time) {
	t.Helper()
	g := newRig(t)
	started := time.Date(2026, 10, 2, 12, 30, 0, 0, time.UTC)
	c := cfg()
	c.NodeID, c.Version, c.StartedAt = "node-abc", "1.2.3", started
	g.srv = New(c, g.svc, g.st, g.p)
	return g, started
}

func TestNodeEndpoint(t *testing.T) {
	g, started := nodeRig(t)
	rec := g.call("GET", "/node", "")
	g.want(rec, 200, "NodeInfo")
	var m map[string]any
	decode(t, rec, &m)
	if len(m) != 3 || m["node_id"] != "node-abc" || m["version"] != "1.2.3" || m["started_at"] != started.Format(time.RFC3339) {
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
	if s["additionalProperties"] != false || len(s["required"].([]any)) != 3 || len(s["properties"].(map[string]any)) != 3 {
		t.Errorf("NodeInfo = %v, want 3 required properties and additionalProperties false", s)
	}
	op := doc["paths"].(map[string]any)["/api/v1/node"].(map[string]any)["get"].(map[string]any)
	if op["security"] == nil || op["responses"].(map[string]any)["200"] == nil {
		t.Errorf("getNode = %v", op)
	}
}
