package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/fake"
)

type partBody struct {
	Type      string `json:"type"`
	Text      string `json:"text"`
	Truncated bool   `json:"truncated"`
	Tool      *struct{ Name, Status, Input, Output string }
}

type messagesBody struct {
	Messages []struct {
		ID, Role string
		Time     int64
		Parts    []partBody
	}
	Truncated bool
}

// msgs seeds n text messages m000.. for sid and lists the session.
func (g *rig) msgs(sid string, n int) {
	g.t.Helper()
	ms := make([]provider.Message, n)
	for i := range ms {
		ms[i] = provider.Message{ID: fmt.Sprintf("m%03d", i), Role: "user", Time: int64(i),
			Parts: []provider.Part{{Type: "text", Text: fmt.Sprintf("hello %d", i)}}}
	}
	g.f.SetMessages(sid, ms)
}

// one seeds a single message holding the given parts.
func (g *rig) one(parts ...provider.Part) {
	g.t.Helper()
	g.f.SetMessages("s1", []provider.Message{{ID: "m1", Role: "assistant", Time: 1, Parts: parts}})
}

func (g *rig) transcript(path string) (messagesBody, string) {
	g.t.Helper()
	rec := g.call("GET", path, "")
	if rec.Code != 200 {
		g.t.Fatalf("GET %s: %d %s", path, rec.Code, rec.Body)
	}
	var b messagesBody
	decode(g.t, rec, &b)
	return b, rec.Body.String()
}

func TestMessagesDefault50Newest(t *testing.T) {
	g := newRig(t)
	g.msgs("s1", 60)
	b, _ := g.transcript("/sessions/s1/messages")
	if len(b.Messages) != 50 || b.Messages[0].ID != "m010" || b.Messages[49].ID != "m059" || !b.Truncated {
		t.Fatalf("got %d messages, first %q, truncated %v", len(b.Messages), b.Messages[0].ID, b.Truncated)
	}
}

func TestMessagesClampTo200(t *testing.T) {
	g := newRig(t)
	g.msgs("s1", 250)
	b, _ := g.transcript("/sessions/s1/messages?limit=500")
	if len(b.Messages) != 200 || b.Messages[0].ID != "m050" || !b.Truncated {
		t.Fatalf("got %d messages, first %q, truncated %v", len(b.Messages), b.Messages[0].ID, b.Truncated)
	}
}

func TestMessagesExactFitNotTruncated(t *testing.T) {
	g := newRig(t)
	g.msgs("s1", 50)
	b, _ := g.transcript("/sessions/s1/messages")
	if len(b.Messages) != 50 || b.Truncated {
		t.Fatalf("got %d messages, truncated %v", len(b.Messages), b.Truncated)
	}
	b, _ = g.transcript("/sessions/s1/messages?limit=3")
	if len(b.Messages) != 3 || b.Messages[0].ID != "m047" || !b.Truncated {
		t.Fatalf("limit=3: got %d, first %q, truncated %v", len(b.Messages), b.Messages[0].ID, b.Truncated)
	}
}

func TestMessagesKnownEmptySessionIsEmptyArray(t *testing.T) {
	g := newRig(t)
	g.f.SetMessages("s1", nil)
	rec := g.call("GET", "/sessions/s1/messages", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"messages":[]`) || !strings.Contains(rec.Body.String(), `"truncated":false`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestMessagesLimitInvalid400(t *testing.T) {
	g := newRig(t)
	g.msgs("s1", 3)
	for _, q := range []string{"0", "-1", "abc", "", "1.5", "99999999999999999999"} {
		g.wantErr(g.call("GET", "/sessions/s1/messages?limit="+q, ""), 400, "bad_request")
	}
}

func TestMessagesUnknownSession404(t *testing.T) {
	g := newRig(t)
	rec := g.call("GET", "/sessions/nope/messages", "")
	g.wantErr(rec, 404, "not_found")
	if !strings.Contains(rec.Body.String(), "no such session") {
		t.Fatalf("body %s", rec.Body)
	}
}

func TestMessagesUnknownRoleAndTypeBecomeOther(t *testing.T) {
	g := newRig(t)
	g.f.SetMessages("s1", []provider.Message{
		{ID: "m1", Role: "tool-bot", Time: 5, Parts: []provider.Part{
			{Type: "file", Text: "https://x.example/a.png?sig=1", Tool: &provider.ToolCall{Name: "n", Input: "i"}},
			{Type: "tool"}, // a tool part with no tool payload carries nothing to show
			{Type: "text", Text: "t", Tool: &provider.ToolCall{Name: "leaky"}},
			{Type: "reasoning", Text: "r"},
		}},
		{ID: "m2", Role: "system"},
	})
	b, raw := g.transcript("/sessions/s1/messages")
	m := b.Messages[0]
	if m.Role != "other" || b.Messages[1].Role != "system" {
		t.Fatalf("roles %q %q", m.Role, b.Messages[1].Role)
	}
	if p := m.Parts[0]; p.Type != "other" || p.Text != "" || p.Tool != nil {
		t.Fatalf("unknown type kept payload: %+v", p)
	}
	if p := m.Parts[1]; p.Type != "other" || p.Tool != nil {
		t.Fatalf("empty tool part: %+v", p)
	}
	if p := m.Parts[2]; p.Type != "text" || p.Text != "t" || p.Tool != nil {
		t.Fatalf("text part kept a tool: %+v", p)
	}
	if p := m.Parts[3]; p.Type != "reasoning" || p.Text != "r" {
		t.Fatalf("reasoning part: %+v", p)
	}
	if strings.Contains(raw, "x.example") || strings.Contains(raw, "leaky") {
		t.Fatalf("dropped payload leaked: %s", raw)
	}
	if !strings.Contains(raw, `"parts":[]`) {
		t.Fatalf("a message with no parts must serialize [] not null: %s", raw)
	}
}

func TestMessagesLabelCap256(t *testing.T) {
	g := newRig(t)
	long := strings.Repeat("é", 200) // 400 bytes, 2 bytes a rune
	g.f.SetMessages("s1", []provider.Message{{ID: long, Role: "user", Parts: []provider.Part{
		{Type: "tool", Tool: &provider.ToolCall{Name: long, Status: long, Input: "i", Output: "o"}}}}})
	b, _ := g.transcript("/sessions/s1/messages")
	tl := b.Messages[0].Parts[0].Tool
	for _, s := range []string{b.Messages[0].ID, tl.Name, tl.Status} {
		if len(s) != 256 || strings.ToValidUTF8(s, "") != s {
			t.Fatalf("label %d bytes, valid=%v", len(s), strings.ToValidUTF8(s, "") == s)
		}
	}
}

// ID, tool name and tool status are scrubbed as well as capped (a secret can ride in a name).
func TestMessagesLabelsAreScrubbed(t *testing.T) {
	g := newRig(t)
	g.svc.AddSecret("label-secret-value")
	g.f.SetMessages("s1", []provider.Message{{ID: "id-sk-planted12345", Role: "user", Parts: []provider.Part{
		{Type: "tool", Tool: &provider.ToolCall{Name: "label-secret-value", Status: "token=planted-st"}}}}})
	_, raw := g.transcript("/sessions/s1/messages")
	for _, bad := range []string{"planted12345", "label-secret-value", "planted-st"} {
		if strings.Contains(raw, bad) {
			t.Fatalf("label leak %q: %s", bad, raw)
		}
	}
}

func TestMessagesPartCap60KiB(t *testing.T) {
	g := newRig(t)
	line := strings.Repeat("a", 99) + "\n"
	g.one(provider.Part{Type: "text", Text: strings.Repeat(line, 600)},
		provider.Part{Type: "reasoning", Text: strings.Repeat("b", 60<<10)}, // one line, no cut point
		provider.Part{Type: "text", Text: "short"})
	b, _ := g.transcript("/sessions/s1/messages")
	for i, p := range b.Messages[0].Parts[:2] {
		if len(p.Text) > 50<<10 || !p.Truncated {
			t.Fatalf("part %d: %d bytes truncated=%v", i, len(p.Text), p.Truncated)
		}
	}
	if p := b.Messages[0].Parts[2]; p.Truncated || p.Text != "short" {
		t.Fatalf("an uncut part was marked: %+v", p)
	}
	if !b.Truncated {
		t.Fatal("response truncated must be true when a part was cut")
	}
}

func TestMessagesPartCap600Lines(t *testing.T) {
	g := newRig(t)
	g.one(provider.Part{Type: "text", Text: strings.Repeat("l\n", 600)})
	b, _ := g.transcript("/sessions/s1/messages")
	p := b.Messages[0].Parts[0]
	if n := strings.Count(p.Text, "\n") + 1; n > 500 || !p.Truncated || !b.Truncated {
		t.Fatalf("%d lines, part truncated=%v, response truncated=%v", n, p.Truncated, b.Truncated)
	}
}

func TestMessagesToolInputOutputCapped(t *testing.T) {
	g := newRig(t)
	big := strings.Repeat("c", 60<<10)
	g.one(provider.Part{Type: "tool", Tool: &provider.ToolCall{Name: "bash", Status: "completed", Input: big, Output: big}},
		provider.Part{Type: "tool", Tool: &provider.ToolCall{Name: "ls", Status: "completed", Input: "{}", Output: "ok"}})
	b, _ := g.transcript("/sessions/s1/messages")
	if p := b.Messages[0].Parts[0]; len(p.Tool.Input) > 50<<10 || len(p.Tool.Output) > 50<<10 || !p.Truncated {
		t.Fatalf("input %d output %d truncated %v", len(p.Tool.Input), len(p.Tool.Output), p.Truncated)
	}
	if p := b.Messages[0].Parts[1]; p.Truncated || p.Tool.Input != "{}" || p.Tool.Output != "ok" {
		t.Fatalf("an uncut tool part was changed: %+v", p)
	}
}

const (
	ocPassword = "oc-server-password-0123"
	pairCode   = "pair-code-0123456789"
)

// every sentinel the node knows or an agent plants, none of which may reach the client or a log
var planted = []string{tok, ocPassword, pairCode, "sk-live-planted-9876", "hunter2-planted", "planted-api-1", "planted-flag-2"}

func (g *rig) addSecrets() {
	for _, s := range []string{tok, ocPassword, pairCode} {
		g.svc.AddSecret(s)
	}
}

func (g *rig) plantAll() {
	g.one(
		provider.Part{Type: "text", Text: "token " + tok + " and " + ocPassword + "\nsk-live-planted-9876"},
		provider.Part{Type: "reasoning", Text: "thinking " + pairCode + " Bearer abc.def.ghi"},
		provider.Part{Type: "tool", Tool: &provider.ToolCall{Name: "bash", Status: "completed",
			Input:  `{"password":"hunter2-planted","opts":[{"Api_Key":"planted-api-1"}],"cmd":"curl --token=planted-flag-2"}`,
			Output: "out " + tok + " sk-live-planted-9876 " + ocPassword}})
}

func TestMessagesRawBodyHasNoSecrets(t *testing.T) {
	g := newRig(t)
	g.addSecrets()
	g.plantAll()
	_, raw := g.transcript("/sessions/s1/messages")
	for _, s := range planted {
		if strings.Contains(raw, s) {
			t.Fatalf("response leaks %q:\n%s", s, raw)
		}
	}
	if !strings.Contains(raw, "[scrubbed]") {
		t.Fatalf("nothing was scrubbed:\n%s", raw)
	}
}

func TestMessagesRawBodyHasNoJSONPassword(t *testing.T) {
	g := newRig(t)
	g.one(provider.Part{Type: "tool", Tool: &provider.ToolCall{Name: "x", Input: `{"password":"hunter2-planted","a":"keep"}`}})
	b, raw := g.transcript("/sessions/s1/messages")
	if strings.Contains(raw, "hunter2-planted") || b.Messages[0].Parts[0].Tool.Input != `{"a":"keep","password":"[scrubbed]"}` {
		t.Fatalf("input %q", b.Messages[0].Parts[0].Tool.Input)
	}
}

func TestMessagesTextReasoningScrubbed(t *testing.T) {
	g := newRig(t)
	g.addSecrets()
	g.one(provider.Part{Type: "text", Text: "a " + tok}, provider.Part{Type: "reasoning", Text: "b " + ocPassword + " password=planted-flag-2"})
	_, raw := g.transcript("/sessions/s1/messages")
	for _, s := range []string{tok, ocPassword, "planted-flag-2"} {
		if strings.Contains(raw, s) {
			t.Fatalf("leak %q: %s", s, raw)
		}
	}
}

// Scrubbing runs on the whole part before the cap: a secret the cut would split is never half-shown.
func TestMessagesSecretStraddlingCutIsFullyRedacted(t *testing.T) {
	g := newRig(t)
	const secret = "STRADDLE-FIRST-HALF\nSTRADDLE-SECOND-HALF"
	g.svc.AddSecret(secret)
	// the last newline before byte 50 KiB is the one inside the secret, so a cap-then-scrub order would
	// keep its first half
	text := "pad\n" + strings.Repeat("b", 50<<10-4-30) + secret + strings.Repeat("c", 2<<10)
	g.one(provider.Part{Type: "text", Text: text},
		provider.Part{Type: "tool", Tool: &provider.ToolCall{Name: "x", Output: text}})
	_, raw := g.transcript("/sessions/s1/messages")
	for _, bad := range []string{"STRADDLE-FIRST", "STRADDLE-SECOND"} {
		if strings.Contains(raw, bad) {
			t.Fatalf("a fragment of the secret survived the cut: %q", bad)
		}
	}
}

// R6b: the secret value sits before and after the cut; both are gone whether or not the part is truncated.
func TestMessagesSecretPastCapAbsent(t *testing.T) {
	g := newRig(t)
	pad := strings.Repeat("p", 60<<10)
	g.one(
		provider.Part{Type: "tool", Tool: &provider.ToolCall{Name: "x", Input: `{"password":"hunter2-planted","pad":"` + pad + `"}`}},
		provider.Part{Type: "tool", Tool: &provider.ToolCall{Name: "x", Input: `{"pad":"` + pad + `","token":"planted-api-1"}`}})
	b, raw := g.transcript("/sessions/s1/messages")
	for _, bad := range []string{"hunter2-planted", "planted-api-1"} {
		if strings.Contains(raw, bad) {
			t.Fatalf("leak %q", bad)
		}
	}
	for i, p := range b.Messages[0].Parts {
		if !p.Truncated || len(p.Tool.Input) > 50<<10 {
			t.Fatalf("part %d: %d bytes truncated=%v", i, len(p.Tool.Input), p.Truncated)
		}
	}
}

func TestMessagesProviderError502NoLeak(t *testing.T) {
	g := newRig(t)
	g.msgs("s1", 1)
	g.f.MessagesErr = errors.New("LEAK-TEXT " + tok)
	rec := g.call("GET", "/sessions/s1/messages", "")
	g.wantErr(rec, 502, "provider_error")
	if b := rec.Body.String(); strings.Contains(b, "LEAK-TEXT") || strings.Contains(b, tok) || !strings.Contains(b, "provider call failed") {
		t.Fatalf("body %s", b)
	}
}

func TestMessagesProviderTimeout502(t *testing.T) {
	g := newRig(t)
	g.msgs("s1", 1)
	g.f.MessagesErr = context.DeadlineExceeded // a live request ctx: the provider's own timeout
	rec := g.call("GET", "/sessions/s1/messages", "")
	g.wantErr(rec, 502, "provider_error")
	if b := rec.Body.String(); strings.Contains(b, "deadline") || !strings.Contains(b, "provider call failed") {
		t.Fatalf("body %s", b)
	}
}

func TestMessagesCtxCancelled(t *testing.T) {
	g := newRig(t)
	g.msgs("s1", 1)
	c, cancel := context.WithCancel(ctx)
	cancel()
	r := httptest.NewRequestWithContext(c, "GET", base+"/api/v1/sessions/s1/messages", nil)
	r.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	g.srv.ServeHTTP(rec, r)
	g.wantErr(rec, 502, "provider_error")
	if strings.Contains(rec.Body.String(), "canceled") {
		t.Fatalf("body %s", rec.Body)
	}
}

// ownProv is a Provider whose Messages answers err (the shape of the adapter before the 1.x mapping).
type ownProv struct {
	*fake.Fake
	err   error
	calls atomic.Int32
}

func (o *ownProv) Messages(context.Context, string, int) ([]provider.Message, error) {
	o.calls.Add(1)
	return nil, o.err
}

func TestMessagesAdapterPlaceholder502(t *testing.T) {
	g := newRig(t, func(f *fake.Fake) provider.Provider {
		return &ownProv{Fake: f, err: fmt.Errorf("opencode: messages: %w", errors.ErrUnsupported)}
	})
	rec := g.call("GET", "/sessions/s1/messages", "")
	g.wantErr(rec, 502, "provider_error")
	if strings.Contains(rec.Body.String(), "unsupported") {
		t.Fatalf("body %s", rec.Body)
	}
}

// only 200, 400, 401, 403, 404 and 502 are possible: no path of this handler reaches the store.
func TestMessagesNeverAnswers500(t *testing.T) {
	g := newRig(t)
	g.msgs("s1", 1)
	for _, e := range []error{errors.New("x"), context.DeadlineExceeded, context.Canceled, provider.ErrAlreadyResolved, errors.ErrUnsupported} {
		g.f.MessagesErr = e
		if rec := g.call("GET", "/sessions/s1/messages", ""); rec.Code != 502 {
			t.Fatalf("%v: status %d, want 502", e, rec.Code)
		}
	}
	g.f.MessagesErr = fmt.Errorf("%w: wrapped", provider.ErrSessionNotFound)
	if rec := g.call("GET", "/sessions/s1/messages", ""); rec.Code != 404 {
		t.Fatalf("wrapped ErrSessionNotFound: status %d, want 404", rec.Code)
	}
}

func TestMessagesAuthChain(t *testing.T) {
	var op *ownProv
	g := newRig(t, func(f *fake.Fake) provider.Provider {
		op = &ownProv{Fake: f, err: errors.New("must not be called")}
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
			rec, sib := do("/sessions/s1/messages"), do("/sessions/s1/commands")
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
		t.Fatalf("Messages ran %d times for rejected requests", n)
	}
}

func TestMessagesNoLogAppend(t *testing.T) {
	g := newRig(t)
	g.addSecrets()
	g.plantAll()
	g.seed(2) // a non-empty log, so "unchanged" means something
	head := func() int64 {
		h, err := g.st.Head(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	before, rows := head(), len(g.log())
	g.call("GET", "/sessions/s1/messages", "")
	g.call("GET", "/sessions/s1/messages?limit=0", "")
	g.call("GET", "/sessions/nope/messages", "")
	g.f.MessagesErr = errors.New("boom")
	g.call("GET", "/sessions/s1/messages", "")
	if after := head(); after != before || len(g.log()) != rows {
		t.Fatalf("log moved: head %d -> %d, rows %d -> %d", before, after, rows, len(g.log()))
	}
	for _, e := range g.log() {
		if s := string(e.Payload); strings.Contains(s, "hunter2") || strings.Contains(s, "thinking") || strings.Contains(s, "curl") {
			t.Fatalf("transcript text in a log record: %s", s)
		}
	}
}

// the request log line and the failure log line never carry transcript text or a secret
func TestMessagesLogsCarryNoTranscript(t *testing.T) {
	var buf bytes.Buffer
	g := newRig(t)
	g.addSecrets()
	g.plantAll()
	c := cfg()
	c.Log = slog.New(slog.NewTextHandler(&buf, nil))
	srv := New(c, g.svc, g.st, g.p)
	for _, f := range []func(){func() {}, func() { g.f.MessagesErr = errors.New("provider down") }} {
		f()
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, newReq("GET", base+"/api/v1/sessions/s1/messages", "Authorization", "Bearer "+tok))
	}
	out := buf.String()
	for _, s := range append(planted, "thinking", "curl", "hello") {
		if strings.Contains(out, s) {
			t.Fatalf("log leaks %q:\n%s", s, out)
		}
	}
	if !strings.Contains(out, "status=200") || !strings.Contains(out, "status=502") {
		t.Fatalf("log:\n%s", out)
	}
}

var _ http.Handler = (*Server)(nil)
