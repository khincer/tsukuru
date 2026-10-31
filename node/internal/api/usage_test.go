package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/fake"
	"tsukuru/node/internal/schematest"
)

const usagePath = "/api/v1/sessions/{session_id}/usage"

func i64(v int64) *int64     { return &v }
func f64(v float64) *float64 { return &v }

// usageBody is the 200 body; usage stays nil when the key is absent.
type usageBody struct {
	Supported bool                       `json:"supported"`
	Usage     map[string]json.RawMessage `json:"usage"`
}

func (g *rig) usageOf(path string) (usageBody, string) {
	g.t.Helper()
	rec := g.call("GET", path, "")
	g.want(rec, 200, "SessionUsage")
	var b usageBody
	decode(g.t, rec, &b)
	return b, rec.Body.String()
}

// usageProv wraps the fake with a switchable capability and a counted Usage.
type usageProv struct {
	*fake.Fake
	on    bool
	u     *provider.Usage
	err   error
	calls atomic.Int32
}

func (o *usageProv) Capabilities() provider.Capabilities {
	c := o.Fake.Capabilities()
	c.Usage = o.on
	return c
}

func (o *usageProv) Usage(context.Context, string) (*provider.Usage, error) {
	o.calls.Add(1)
	return o.u, o.err
}

func TestUsageReturnsSeededFields(t *testing.T) {
	g := newRig(t)
	g.f.SeedUsage("s1", &provider.Usage{Source: "session_total", InputTokens: i64(1200), OutputTokens: i64(0),
		CacheReadTokens: i64(5000), CostUSD: f64(0.42), Partial: true})
	b, raw := g.usageOf("/sessions/s1/usage")
	if !b.Supported || b.Usage == nil {
		t.Fatalf("body %s", raw)
	}
	for k, want := range map[string]string{"source": `"session_total"`, "input_tokens": "1200", "output_tokens": "0",
		"cache_read_tokens": "5000", "cost_usd": "0.42", "partial": "true"} {
		if got := string(b.Usage[k]); got != want {
			t.Errorf("usage.%s = %s, want %s", k, got, want)
		}
	}
	for _, k := range []string{"reasoning_tokens", "cache_write_tokens"} {
		if _, ok := b.Usage[k]; ok {
			t.Errorf("usage.%s present but the provider did not report it: %s", k, raw)
		}
	}
}

func TestUsageUnknownSession404(t *testing.T) {
	g := newRig(t)
	rec := g.call("GET", "/sessions/nope/usage", "")
	g.wantErr(rec, 404, "not_found")
	if !strings.Contains(rec.Body.String(), "no such session") {
		t.Fatalf("body %s", rec.Body)
	}
}

func TestUsageProviderErrorIs502FixedMessage(t *testing.T) {
	g := newRig(t)
	g.f.SeedUsage("s1", nil)
	for _, e := range []error{errors.New("LEAK-TEXT " + tok), context.DeadlineExceeded, context.Canceled, provider.ErrAlreadyResolved} {
		g.f.UsageErr = e
		rec := g.call("GET", "/sessions/s1/usage", "")
		g.wantErr(rec, 502, "provider_error")
		if b := rec.Body.String(); strings.Contains(b, "LEAK-TEXT") || strings.Contains(b, "deadline") ||
			strings.Contains(b, "canceled") || !strings.Contains(b, "provider call failed") {
			t.Fatalf("%v: body %s", e, b)
		}
	}
	g.f.UsageErr = fmt.Errorf("%w: wrapped", provider.ErrSessionNotFound)
	if rec := g.call("GET", "/sessions/s1/usage", ""); rec.Code != 404 {
		t.Fatalf("wrapped ErrSessionNotFound: status %d, want 404", rec.Code)
	}
}

func TestUsageCapabilityOffReturnsSupportedFalseWithoutCalling(t *testing.T) {
	var op *usageProv
	g := newRig(t, func(f *fake.Fake) provider.Provider {
		op = &usageProv{Fake: f, on: false, err: errors.New("must not be called")}
		return op
	})
	b, raw := g.usageOf("/sessions/anything/usage") // the session is not even checked
	if b.Supported || b.Usage != nil || raw != "{\"supported\":false}\n" {
		t.Fatalf("body %q", raw)
	}
	if n := op.calls.Load(); n != 0 {
		t.Fatalf("Usage ran %d times with the capability off", n)
	}
}

func TestUsageErrUnsupportedMapsToSupportedFalse(t *testing.T) {
	g := newRig(t, func(f *fake.Fake) provider.Provider {
		return &usageProv{Fake: f, on: true, err: fmt.Errorf("opencode: usage: %w", errors.ErrUnsupported)}
	})
	b, raw := g.usageOf("/sessions/s1/usage")
	if b.Supported || b.Usage != nil || strings.Contains(raw, "opencode") {
		t.Fatalf("body %s", raw)
	}
}

func TestUsageNoDataIsSupportedTrueWithoutUsage(t *testing.T) {
	g := newRig(t)
	g.f.SeedUsage("s1", nil)
	b, raw := g.usageOf("/sessions/s1/usage")
	if !b.Supported || b.Usage != nil || strings.Contains(raw, `"usage"`) {
		t.Fatalf("body %s", raw)
	}
}

func TestUsageAuthEnvelopeMatchesSibling(t *testing.T) {
	var op *usageProv
	g := newRig(t, func(f *fake.Fake) provider.Provider {
		op = &usageProv{Fake: f, on: true, err: errors.New("must not be called")}
		return op
	})
	bearer := []string{"Authorization", "Bearer " + tok}
	for _, tc := range []struct {
		name   string
		kv     []string
		status int
		code   string
	}{
		{"no token", nil, 401, "unauthorized"},
		{"wrong token", []string{"Authorization", "Bearer " + tok[:len(tok)-1] + "X"}, 401, "unauthorized"},
		{"bad host", append([]string{"Host", "evil.com:7878"}, bearer...), 403, "host_forbidden"},
		{"foreign origin", append([]string{"Origin", "http://evil.com"}, bearer...), 403, "origin_forbidden"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			do := func(path string) *httptest.ResponseRecorder {
				rec := httptest.NewRecorder()
				g.srv.ServeHTTP(rec, newReq("GET", base+"/api/v1"+path, tc.kv...))
				return rec
			}
			rec, sib := do("/sessions/s1/usage"), do("/sessions/s1/messages")
			raw, sibRaw := rec.Body.String(), sib.Body.String() // envelope() drains the body
			if rec.Code != tc.status || envelope(t, rec) != tc.code {
				t.Fatalf("%d %s, want %d %s", rec.Code, raw, tc.status, tc.code)
			}
			if raw != sibRaw || rec.Header().Get("WWW-Authenticate") != sib.Header().Get("WWW-Authenticate") {
				t.Fatalf("envelope differs from the sibling route: %q vs %q", raw, sibRaw)
			}
		})
	}
	if n := op.calls.Load(); n != 0 {
		t.Fatalf("Usage ran %d times for rejected requests", n)
	}
}

func TestUsageDoesNotAppendToLog(t *testing.T) {
	g := newRig(t)
	g.seed(2) // a non-empty log, so "unchanged" means something
	g.f.SeedUsage("s1", &provider.Usage{Source: "session_total", InputTokens: i64(1)})
	head := func() int64 {
		h, err := g.st.Head(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	before, rows := head(), len(g.log())
	g.call("GET", "/sessions/s1/usage", "")
	g.call("GET", "/sessions/nope/usage", "")
	g.f.UsageErr = errors.New("boom")
	g.call("GET", "/sessions/s1/usage", "")
	g.call("GET", "/sessions/s1/usage", "", "Authorization", "")
	if after := head(); after != before || len(g.log()) != rows {
		t.Fatalf("log moved: head %d -> %d, rows %d -> %d", before, after, rows, len(g.log()))
	}
}

// neither the response nor any log record carries provider error text or transcript text
func TestUsageErrorTextWithSecretNeverEchoed(t *testing.T) {
	var buf bytes.Buffer
	g := newRig(t)
	g.addSecrets()
	g.plantAll() // transcript text the provider holds
	g.f.SeedUsage("s1", &provider.Usage{Source: "session_total", InputTokens: i64(7)})
	c := cfg()
	c.Log = slog.New(slog.NewTextHandler(&buf, nil))
	srv := New(c, g.svc, g.st, g.p)
	var bodies strings.Builder
	for _, e := range []error{nil, errors.New("LEAK-TEXT " + tok + " " + ocPassword), context.DeadlineExceeded} {
		g.f.UsageErr = e
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, newReq("GET", base+"/api/v1/sessions/s1/usage", "Authorization", "Bearer "+tok))
		bodies.WriteString(rec.Body.String())
	}
	out := buf.String() + bodies.String()
	for _, s := range append(planted, "LEAK-TEXT", "deadline", "thinking", "curl", "hello") {
		if strings.Contains(out, s) {
			t.Fatalf("response or log leaks %q:\n%s", s, out)
		}
	}
	if !strings.Contains(buf.String(), "status=502") {
		t.Fatalf("log:\n%s", buf.String())
	}
}

func TestUsageResponseKeysSubsetOfContract(t *testing.T) {
	g := newRig(t)
	g.f.SeedUsage("s1", &provider.Usage{Source: "message_sum", InputTokens: i64(1), OutputTokens: i64(2), ReasoningTokens: i64(3),
		CacheReadTokens: i64(4), CacheWriteTokens: i64(5), CostUSD: f64(0.1), Partial: true})
	var top map[string]json.RawMessage
	_, raw := g.usageOf("/sessions/s1/usage")
	if err := json.Unmarshal([]byte(raw), &top); err != nil {
		t.Fatal(err)
	}
	var u map[string]json.RawMessage
	if err := json.Unmarshal(top["usage"], &u); err != nil {
		t.Fatal(err)
	}
	allowed := []string{"source", "input_tokens", "output_tokens", "reasoning_tokens", "cache_read_tokens", "cache_write_tokens", "cost_usd", "partial"}
	for k := range u {
		if !slices.Contains(allowed, k) {
			t.Errorf("usage key %q is outside the contract", k)
		}
	}
	for k := range top {
		if k != "supported" && k != "usage" {
			t.Errorf("top-level key %q is outside the contract", k)
		}
	}
}

func TestUsageOpenAPIDocumentsPath(t *testing.T) {
	doc := schematest.Doc(t)
	if op := dig(doc, "paths", usagePath, "get"); op == nil || op["security"] == nil {
		t.Fatalf("GET %s is not documented with security", usagePath)
	}
	for _, name := range []string{"SessionUsage", "Usage"} {
		if s := dig(doc, "components", "schemas", name); s == nil || s["additionalProperties"] != false {
			t.Errorf("%s: %v, want additionalProperties false", name, s)
		}
	}
	req, _ := dig(doc, "components", "schemas", "SessionUsage")["required"].([]any)
	if !slices.Equal(req, []any{"supported"}) {
		t.Errorf("SessionUsage.required = %v, want [supported]", req)
	}
	caps, _ := dig(doc, "components", "schemas", "Capabilities")["required"].([]any)
	if !slices.Contains(caps, any("usage")) {
		t.Errorf("Capabilities.required = %v, want usage in it", caps)
	}
}

// the route documents exactly the statuses it can emit: no 400 (no parameters), no 500 (no store)
func TestUsageAllDocumentedStatusesEmitted(t *testing.T) {
	g := newRig(t)
	g.f.SeedUsage("s1", &provider.Usage{Source: "session_total"})
	emit := map[string]func() *httptest.ResponseRecorder{
		"200": func() *httptest.ResponseRecorder { return g.call("GET", "/sessions/s1/usage", "") },
		"401": func() *httptest.ResponseRecorder { return g.call("GET", "/sessions/s1/usage", "", "Authorization", "") },
		"403": func() *httptest.ResponseRecorder {
			return g.call("GET", "/sessions/s1/usage", "", "Origin", "http://evil.com")
		},
		"404": func() *httptest.ResponseRecorder { return g.call("GET", "/sessions/nope/usage", "") },
		"502": func() *httptest.ResponseRecorder {
			g.f.UsageErr = fmt.Errorf("boom")
			defer func() { g.f.UsageErr = nil }()
			return g.call("GET", "/sessions/s1/usage", "")
		},
	}
	documented := dig(schematest.Doc(t), "paths", usagePath, "get", "responses")
	for status, do := range emit {
		if documented[status] == nil {
			t.Errorf("status %s is emitted but not documented", status)
		}
		if got := fmt.Sprint(do().Code); got != status {
			t.Errorf("driving the route for %s answered %s", status, got)
		}
	}
	for status := range documented {
		if emit[status] == nil {
			t.Errorf("status %s is documented but never emitted", status)
		}
	}
}
