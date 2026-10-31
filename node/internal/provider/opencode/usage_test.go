package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/opencode/ocstub"
)

// usageBackend serves status and body for every request and records the request URIs.
func usageBackend(t *testing.T, status int, ctype, body string) (v2, *[]string) {
	t.Helper()
	var uris []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		uris = append(uris, r.Method+" "+r.URL.RequestURI())
		w.Header().Set("Content-Type", ctype)
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	return v2{newClient(srv.URL, "")}, &uris
}

func sessionBody(cost, tokens string) string {
	return `{"data":{"id":"ses_1","projectID":"prj","cost":` + cost + `,"tokens":` + tokens + `,"time":{"created":1,"updated":2},"location":{"directory":"/d"}}}`
}

const fullTokens = `{"input":1000,"output":200,"reasoning":50,"cache":{"read":300,"write":40}}`

func i64(v *int64) string {
	if v == nil {
		return "absent"
	}
	return fmt.Sprint(*v)
}

func TestOpenCodeV2UsageMapsSessionInfo(t *testing.T) {
	b, uris := usageBackend(t, 200, "application/json", sessionBody("0.42", fullTokens))
	u, err := b.usage(bg, "ses_1")
	if err != nil || u == nil {
		t.Fatalf("usage = %+v, %v", u, err)
	}
	if u.Source != "session_total" || u.Partial {
		t.Errorf("source %q partial %v, want session_total and false", u.Source, u.Partial)
	}
	got := []string{i64(u.InputTokens), i64(u.OutputTokens), i64(u.ReasoningTokens), i64(u.CacheReadTokens), i64(u.CacheWriteTokens)}
	if want := []string{"1000", "200", "50", "300", "40"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("tokens = %v, want %v", got, want)
	}
	if u.CostUSD == nil || *u.CostUSD != 0.42 {
		t.Errorf("cost = %v, want 0.42", u.CostUSD)
	}
	if want := []string{"GET /api/session/ses_1"}; strings.Join(*uris, "|") != strings.Join(want, "|") {
		t.Errorf("requests = %v, want %v", *uris, want)
	}
}

// A reported 0 stays 0: the stub's all-zero session answers zeros, never absent fields.
func TestOpenCodeV2UsageZerosAreReported(t *testing.T) {
	stub := ocstub.NewV2("")
	defer stub.Close()
	stub.AddSession("ses_1")
	a := probeAdapter(t, stub.URL(), "")
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	if _, err := a.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	u, err := a.Usage(bg, "ses_1")
	if err != nil || u == nil {
		t.Fatalf("Usage = %+v, %v", u, err)
	}
	for name, p := range map[string]*int64{"input": u.InputTokens, "output": u.OutputTokens, "reasoning": u.ReasoningTokens, "cache_read": u.CacheReadTokens, "cache_write": u.CacheWriteTokens} {
		if p == nil || *p != 0 {
			t.Errorf("%s = %s, want a reported 0", name, i64(p))
		}
	}
	if u.CostUSD == nil || *u.CostUSD != 0 {
		t.Errorf("cost = %v, want a reported 0", u.CostUSD)
	}
	// The stub's seeded values come through the real adapter path as well.
	stub.SeedUsage("ses_1", 0.42, 1000, 200, 50, 300, 40)
	if u, err = a.Usage(bg, "ses_1"); err != nil || u == nil || u.CostUSD == nil || *u.CostUSD != 0.42 || i64(u.CacheWriteTokens) != "40" {
		t.Errorf("seeded Usage = %+v, %v", u, err)
	}
}

func TestOpenCodeV2UsageMissingCacheDegradesToAbsent(t *testing.T) {
	b, _ := usageBackend(t, 200, "application/json", sessionBody("1.5", `{"input":7,"output":8,"reasoning":9}`))
	u, err := b.usage(bg, "ses_1")
	if err != nil || u == nil {
		t.Fatalf("usage = %+v, %v", u, err)
	}
	if u.CacheReadTokens != nil || u.CacheWriteTokens != nil {
		t.Errorf("cache = %s/%s, want absent", i64(u.CacheReadTokens), i64(u.CacheWriteTokens))
	}
	if i64(u.InputTokens) != "7" || i64(u.OutputTokens) != "8" || i64(u.ReasoningTokens) != "9" || u.CostUSD == nil || *u.CostUSD != 1.5 {
		t.Errorf("other fields lost: %+v", u)
	}
	// Per-field: a wrong-typed, negative or absent value is absent, its neighbours are kept.
	b, _ = usageBackend(t, 200, "application/json", sessionBody("1.5", `{"input":"12","output":-3,"cache":{"read":5}}`))
	u, err = b.usage(bg, "ses_1")
	if err != nil || u == nil || u.InputTokens != nil || u.OutputTokens != nil || u.ReasoningTokens != nil || i64(u.CacheReadTokens) != "5" || u.CacheWriteTokens != nil {
		t.Errorf("bad token shapes = %+v, %v", u, err)
	}
}

func TestOpenCodeV2UsageStringOrNullCostIsAbsent(t *testing.T) {
	for _, cost := range []string{`"0.42"`, `null`, `[1]`, `-1`} {
		b, _ := usageBackend(t, 200, "application/json", sessionBody(cost, fullTokens))
		u, err := b.usage(bg, "ses_1")
		if err != nil || u == nil || u.CostUSD != nil || i64(u.InputTokens) != "1000" {
			t.Errorf("cost %s: usage = %+v, %v; want cost absent, tokens kept, no error", cost, u, err)
		}
	}
}

func TestOpenCodeV2UsageNotFoundMapsToErrSessionNotFound(t *testing.T) {
	b, _ := usageBackend(t, 404, "application/json", `{"_tag":"SessionNotFoundError","sessionID":"ses_1","message":"session not found"}`)
	u, err := b.usage(bg, "ses_1")
	if u != nil || !errors.Is(err, provider.ErrSessionNotFound) {
		t.Fatalf("usage = %+v, %v; want nil and ErrSessionNotFound", u, err)
	}
	// Through the stub: an unknown session is the same error.
	stub := ocstub.NewV2("")
	defer stub.Close()
	if _, err := (v2{newClient(stub.URL(), "")}).usage(bg, "ses_none"); !errors.Is(err, provider.ErrSessionNotFound) {
		t.Errorf("stub unknown session: %v", err)
	}
}

func TestOpenCodeV2Usage500AndHTMLAreNonNotFoundErrors(t *testing.T) {
	cases := map[string]struct {
		status int
		ctype  string
		body   string
	}{
		"500":              {500, "application/json", `{"_tag":"Defect"}`},
		"401":              {401, "text/plain", ``},
		"404 other tag":    {404, "application/json", `{"_tag":"LocationNotFoundError","message":"x"}`},
		"404 untagged":     {404, "text/html", `<html>nope</html>`},
		"200 html":         {200, "text/html", `<html>OpenCode secret-html</html>`},
		"200 wrong shape":  {200, "application/json", `{"data":[]}`},
		"200 not an Info":  {200, "application/json", `[]`},
		"200 no data key":  {200, "application/json", `{}`},
		"200 null data":    {200, "application/json", `{"data":null}`},
		"200 empty body":   {200, "application/json", ``},
		"200 data string":  {200, "application/json", `{"data":"x"}`},
		"200 tokens array": {200, "application/json", `{"data":{"id":"ses_1","tokens":[1]}}`},
	}
	for name, c := range cases {
		b, _ := usageBackend(t, c.status, c.ctype, c.body)
		u, err := b.usage(bg, "ses_1")
		if name == "200 tokens array" {
			// A wrong-typed tokens object degrades to absent fields; it is not a failure.
			if err != nil || u == nil || u.InputTokens != nil {
				t.Errorf("%s: usage = %+v, %v", name, u, err)
			}
			continue
		}
		if u != nil || err == nil || errors.Is(err, provider.ErrSessionNotFound) {
			t.Errorf("%s: usage = %+v, %v; want nil and a non-NotFound error", name, u, err)
		}
		if err != nil && strings.Contains(err.Error(), "secret-html") {
			t.Errorf("%s: error echoes the body: %v", name, err)
		}
	}
}

func TestOpenCodeV2UsageOversizeBodyErrors(t *testing.T) {
	pad := strings.Repeat("x", 2<<20)
	body := `{"data":{"id":"ses_1","title":"` + pad + `","cost":1,"tokens":` + fullTokens + `,"time":{"created":1,"updated":2},"location":{"directory":"/d"}}}`
	b, _ := usageBackend(t, 200, "application/json", body)
	u, err := b.usage(bg, "ses_1")
	if u != nil || err == nil || errors.Is(err, provider.ErrSessionNotFound) {
		t.Fatalf("usage = %+v, %v; want nil and an error", u, err)
	}
	if strings.Contains(err.Error(), "xxxx") {
		t.Errorf("error echoes the body: %.80s", err)
	}
}

// Only the cost and token keys are decoded: a session full of text fields yields numbers only,
// and neither the value nor any error carries that text.
func TestOpenCodeV2UsageReadsOnlyUsageKeys(t *testing.T) {
	const planted = "PLANTED-PROMPT-TEXT"
	body := `{"data":{"id":"ses_1","title":"` + planted + `","metadata":{"prompt":"` + planted + `"},` +
		`"revert":{"messageID":"msg_1","files":[{"file":"` + planted + `","patch":"` + planted + `"}]},` +
		`"permissions":[{"action":"` + planted + `","resource":"*","effect":"ask"}],` +
		`"cost":0.5,"tokens":` + fullTokens + `,"time":{"created":1,"updated":2},"location":{"directory":"/` + planted + `"}}}`
	b, _ := usageBackend(t, 200, "application/json", body)
	u, err := b.usage(bg, "ses_1")
	if err != nil || u == nil {
		t.Fatalf("usage = %+v, %v", u, err)
	}
	if out, _ := json.Marshal(u); strings.Contains(string(out), planted) {
		t.Errorf("value carries planted text: %s", out)
	}
	// Failure paths: a truncated body and a mistyped one both hide the text.
	for name, bad := range map[string]string{
		"truncated": `{"data":{"title":"` + planted + `","cost":`,
		"mistyped":  `{"data":{"title":"` + planted + `","tokens":"` + planted + `"}}`,
		"html":      `<html>` + planted + `</html>`,
	} {
		bb, _ := usageBackend(t, 200, "application/json", bad)
		_, err := bb.usage(bg, "ses_1")
		if err != nil && strings.Contains(err.Error(), planted) {
			t.Errorf("%s: error carries planted text: %v", name, err)
		}
	}
	bb, _ := usageBackend(t, 500, "application/json", `{"_tag":"Defect","message":"`+planted+`"}`)
	if _, err := bb.usage(bg, "ses_1"); err == nil || strings.Contains(err.Error(), planted) {
		t.Errorf("500 error = %v, want one without the body text", err)
	}
}

func TestOpenCodeV1UsageErrUnsupportedWithoutRequest(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer srv.Close()
	u, err := (v1{newClient(srv.URL, "")}).usage(bg, "ses_1")
	if u != nil || !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("v1.usage = %+v, %v; want nil and ErrUnsupported", u, err)
	}
	// Through the adapter (v1 until Connect selects, and after a v1 Connect).
	a := probeAdapter(t, srv.URL, "")
	if u, err = a.Usage(bg, "ses_1"); u != nil || !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("Adapter.Usage = %+v, %v; want nil and ErrUnsupported", u, err)
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("%d requests, want none", n)
	}
	stub := ocstub.New("")
	defer stub.Close()
	a = probeAdapter(t, stub.URL(), "")
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	if _, err := a.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	if u, err = a.Usage(bg, "ses_1"); u != nil || !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("v1 connected Usage = %+v, %v; want nil and ErrUnsupported", u, err)
	}
}
