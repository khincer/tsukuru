package api

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/schematest"
)

const pairingPath = prefix + "/auth/pairing-code"

// mintRig is the real server with a Creds registry over the rig's service, so a test can
// prove the minted code reaches the scrub list, and a capturing handler log.
type mintRig struct {
	*rig
	ex   *exRig
	logs *bytes.Buffer
}

func newMintRig(t *testing.T, public string) *mintRig {
	t.Helper()
	g := newRig(t)
	cr := newCredRig(t)
	logs := &bytes.Buffer{}
	c := cfg()
	c.Creds = cr.c
	c.PublicOrigin = public
	c.Log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	g.srv = New(c, g.svc, g.st, g.p)
	return &mintRig{g, &exRig{cr, g.srv}, logs}
}

type pairingBody struct {
	Code      string  `json:"code"`
	ExpiresAt string  `json:"expires_at"`
	PairURL   *string `json:"pair_url"`
}

func (m *mintRig) mint(kv ...string) (*httptest.ResponseRecorder, pairingBody) {
	m.t.Helper()
	if len(kv) == 0 {
		kv = []string{"Authorization", "Bearer " + tok}
	}
	rec := m.ex.do("POST", pairingPath, "", kv...)
	var b pairingBody
	if rec.Code == 201 {
		if err := json.Unmarshal(rec.Body.Bytes(), &b); err != nil {
			m.t.Fatalf("body %q: %v", rec.Body, err)
		}
	}
	return rec, b
}

func (m *mintRig) exchange(code string) int {
	m.t.Helper()
	b, _ := json.Marshal(map[string]string{"code": code, "name": "Phone"})
	return m.ex.post(string(b)).Code
}

func TestPairingCodeMints(t *testing.T) {
	m := newMintRig(t, "")
	rec, b := m.mint()
	if rec.Code != 201 || rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("%d %v %q", rec.Code, rec.Header(), rec.Body)
	}
	if err := schematest.Valid(t, "PairingCode", rec.Body.Bytes()); err != nil {
		t.Fatalf("live response does not validate: %v\n%s", err, rec.Body)
	}
	if len(b.Code) != 8 || b.Code != m.ex.c.Code() {
		t.Fatalf("code %q is not the live code", b.Code)
	}
	exp, err := time.Parse(time.RFC3339, b.ExpiresAt)
	want := time.UnixMilli(m.ex.clk.Load()).Add(codeTTL)
	if err != nil || !exp.Equal(want.Truncate(time.Second)) {
		t.Fatalf("expires_at %q (%v), want %v", b.ExpiresAt, err, want)
	}
	if b.PairURL != nil || !strings.Contains(rec.Body.String(), `"pair_url":null`) {
		t.Fatalf("pair_url without a public origin: %s", rec.Body)
	}
}

func TestPairingCodeWorksOnce(t *testing.T) {
	m := newMintRig(t, "")
	_, b := m.mint()
	if c := m.exchange(b.Code); c != 201 {
		t.Fatalf("first exchange: %d", c)
	}
	if c := m.exchange(b.Code); c != 401 {
		t.Fatalf("second exchange: %d, want 401", c)
	}
}

func TestPairingCodeSecondMintInvalidatesFirst(t *testing.T) {
	m := newMintRig(t, "")
	_, first := m.mint()
	_, second := m.mint()
	if first.Code == second.Code {
		t.Fatal("two mints returned the same code")
	}
	if c := m.exchange(first.Code); c != 401 {
		t.Fatalf("replaced code: %d, want 401", c)
	}
	if c := m.exchange(second.Code); c != 201 {
		t.Fatalf("live code: %d, want 201", c)
	}
}

func TestPairingCodePublicURL(t *testing.T) {
	m := newMintRig(t, "https://box.ts.net")
	rec, b := m.mint()
	if b.PairURL == nil || *b.PairURL != "https://box.ts.net/#code="+b.Code {
		t.Fatalf("pair_url = %v, body %s", b.PairURL, rec.Body)
	}
	if err := schematest.Valid(t, "PairingCode", rec.Body.Bytes()); err != nil {
		t.Fatalf("live response does not validate: %v", err)
	}
}

// the minted code joins the scrub list before the response is written, and is never logged
func TestPairingCodeIsScrubListed(t *testing.T) {
	m := newMintRig(t, "")
	_, b := m.mint()
	m.f.SetMessages("s1", []provider.Message{{ID: "m1", Role: "assistant", Time: 1, Parts: []provider.Part{
		{Type: "text", Text: "the code is " + b.Code}}}})
	_, raw := m.transcript("/sessions/s1/messages")
	if strings.Contains(raw, b.Code) {
		t.Fatalf("the minted code reached a transcript: %s", raw)
	}
	if strings.Contains(m.logs.String(), b.Code) || strings.Contains(m.ex.logs.String(), b.Code) {
		t.Fatalf("the minted code reached a log: %q %q", m.logs, m.ex.logs)
	}
}

func TestPairingCodeCredentialMayMint(t *testing.T) {
	m := newMintRig(t, "")
	_, hdr := m.ex.pair()
	rec, b := m.mint(hdr...)
	if rec.Code != 201 || b.Code == "" {
		t.Fatalf("credential mint: %d %s", rec.Code, rec.Body)
	}
}

func TestPairingCodeUnauthenticated(t *testing.T) {
	m := newMintRig(t, "")
	before := m.ex.c.Code()
	rec := m.ex.do("POST", pairingPath, "")
	if rec.Code != 401 || envelope(t, rec) != "unauthorized" {
		t.Fatalf("%d %q", rec.Code, rec.Body)
	}
	if m.ex.c.Code() != before {
		t.Fatal("an unauthenticated request minted a code")
	}
}

func TestPairingCodeRouteNeedsCreds(t *testing.T) {
	g := newRig(t) // static token only, no Creds registry
	rec := g.call("POST", "/auth/pairing-code", "")
	if rec.Code != 404 {
		t.Fatalf("without Creds: %d, want 404", rec.Code)
	}
}

func TestPairingCodeDocumented(t *testing.T) {
	doc := schematest.Doc(t)
	item, _ := doc["paths"].(map[string]any)["/api/v1/auth/pairing-code"].(map[string]any)
	op, _ := item["post"].(map[string]any)
	if len(item) != 1 || op["operationId"] != "mintPairingCode" {
		t.Fatalf("item = %v", item)
	}
	if sec, _ := op["security"].([]any); len(sec) != 1 || sec[0].(map[string]any)["bearer"] == nil {
		t.Errorf("security = %v, want bearer", op["security"])
	}
	resp, _ := op["responses"].(map[string]any)
	for _, code := range []string{"201", "401", "403", "500"} {
		if resp[code] == nil {
			t.Errorf("mintPairingCode has no %s response", code)
		}
	}
	extra := `{"code":"ABCDEFGH","expires_at":"2026-01-01T00:15:00Z","pair_url":null,"x":1}`
	if schematest.Valid(t, "PairingCode", []byte(extra)) == nil {
		t.Error("PairingCode accepted an extra field")
	}
}
