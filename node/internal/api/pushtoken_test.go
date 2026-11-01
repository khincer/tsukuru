package api

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"tsukuru/node/internal/schematest"
)

const (
	pushPath = prefix + "/auth/push-token"
	tokOne   = "ExponentPushToken[abcdefghijklmnopqrstuv]"
	tokTwo   = "ExpoPushToken[zyxwvutsrqponmlkjihgfe]"
	jsonCT   = "Content-Type"
)

// pushRig is the exchange rig with a capturing handler logger, so a test can prove no push
// token reaches the log.
type pushRig struct {
	*exRig
	logs *bytes.Buffer
}

func newPushRig(t *testing.T) *pushRig {
	t.Helper()
	g := newRig(t)
	cr := newCredRig(t)
	logs := &bytes.Buffer{}
	c := cfg()
	c.Creds = cr.c
	c.Log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return &pushRig{&exRig{cr, New(c, g.svc, g.st, g.p)}, logs}
}

func (p *pushRig) put(token string, kv ...string) *httptest.ResponseRecorder {
	b, _ := json.Marshal(map[string]string{"token": token})
	return p.do("PUT", pushPath, string(b), append([]string{jsonCT, "application/json"}, kv...)...)
}

func (p *pushRig) stored(t *testing.T) []string {
	t.Helper()
	got, err := p.st.ActivePushTokens(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func (p *pushRig) noLeak(t *testing.T, rec *httptest.ResponseRecorder, secrets ...string) {
	t.Helper()
	for _, s := range secrets {
		if strings.Contains(rec.Body.String(), s) || strings.Contains(p.logs.String(), s) {
			t.Errorf("secret %q leaked into the response %q or the log %q", s, rec.Body, p.logs)
		}
	}
	if strings.Contains(p.logs.String(), "PushToken") {
		t.Errorf("log mentions a push token: %q", p.logs)
	}
}

func TestPutPushTokenRegisters(t *testing.T) {
	p := newPushRig(t)
	_, hdr := p.pair()
	rec := p.put(tokOne, hdr...)
	if rec.Code != 204 || rec.Body.Len() != 0 {
		t.Fatalf("%d %q, want a bodyless 204", rec.Code, rec.Body)
	}
	if got := p.stored(t); len(got) != 1 || got[0] != tokOne {
		t.Fatalf("stored %v", got)
	}
	if rec := p.put(tokTwo, hdr...); rec.Code != 204 { // replaces
		t.Fatalf("second put: %d", rec.Code)
	}
	if got := p.stored(t); len(got) != 1 || got[0] != tokTwo {
		t.Fatalf("stored after replace %v", got)
	}
	p.noLeak(t, rec, tokOne, tokTwo)
}

func TestPutPushTokenNeedsACredential(t *testing.T) {
	p := newPushRig(t)
	rec := p.put(tokOne, "Authorization", "Bearer "+tok) // the static token has no credential id
	if rec.Code != 403 || envelope(t, rec) != "credential_required" {
		t.Fatalf("static token: %d %q, want 403 credential_required", rec.Code, rec.Body)
	}
	if got := p.stored(t); len(got) != 0 {
		t.Fatalf("stored %v", got)
	}
	// the 403 wins over a bad body: nothing about the body is looked at
	b := p.do("PUT", pushPath, `nonsense`, "Authorization", "Bearer "+tok)
	if b.Code != 403 {
		t.Fatalf("static token with a bad body: %d", b.Code)
	}
	p.noLeak(t, rec, tokOne)
}

func TestPutPushTokenUnauthenticated(t *testing.T) {
	p := newPushRig(t)
	rec := p.put(tokOne)
	if rec.Code != 401 || envelope(t, rec) != "unauthorized" {
		t.Fatalf("%d %q", rec.Code, rec.Body)
	}
	if rec := p.do("DELETE", pushPath, ""); rec.Code != 401 {
		t.Fatalf("delete: %d", rec.Code)
	}
	if got := p.stored(t); len(got) != 0 {
		t.Fatalf("stored %v", got)
	}
}

func TestPutPushTokenRejectsBadShape(t *testing.T) {
	p := newPushRig(t)
	_, hdr := p.pair()
	for _, bad := range []string{
		"", "hello", "ExponentPushToken[]", "ExponentPushToken[a b]", "ExponentPushToken[abc",
		"xExponentPushToken[abc]", "ExponentPushToken[abc]\n", "OtherPushToken[abc]",
		"ExponentPushToken[" + strings.Repeat("a", 201) + "]",
	} {
		rec := p.put(bad, hdr...)
		if rec.Code != 400 || envelope(t, rec) != "bad_request" {
			t.Errorf("%q: %d %q, want 400 bad_request", bad, rec.Code, rec.Body)
		}
		if bad != "" {
			p.noLeak(t, rec, bad)
		}
	}
	for _, body := range []string{`{}`, `{"token":1}`, `{"token":"` + tokOne + `","x":1}`, `[]`} {
		rec := p.do("PUT", pushPath, body, append([]string{jsonCT, "application/json"}, hdr...)...)
		if rec.Code != 400 {
			t.Errorf("body %s: %d, want 400", body, rec.Code)
		}
		p.noLeak(t, rec)
	}
	if got := p.stored(t); len(got) != 0 {
		t.Fatalf("stored %v", got)
	}
}

func TestDeletePushTokenIsIdempotent(t *testing.T) {
	p := newPushRig(t)
	_, hdr := p.pair()
	p.put(tokOne, hdr...)
	for i := 0; i < 2; i++ {
		if rec := p.do("DELETE", pushPath, "", hdr...); rec.Code != 204 || rec.Body.Len() != 0 {
			t.Fatalf("delete #%d: %d %q", i, rec.Code, rec.Body)
		}
	}
	if got := p.stored(t); len(got) != 0 {
		t.Fatalf("stored %v", got)
	}
	if rec := p.do("DELETE", pushPath, "", "Authorization", "Bearer "+tok); rec.Code != 403 || envelope(t, rec) != "credential_required" {
		t.Fatalf("static token delete: %d %q", rec.Code, rec.Body)
	}
}

func TestPushTokenRevokedCredentialIsRejected(t *testing.T) {
	p := newPushRig(t)
	id, hdr := p.pair()
	p.put(tokOne, hdr...)
	if found, err := p.c.revoke(context.Background(), id); err != nil || !found {
		t.Fatalf("revoke: %v %v", found, err)
	}
	if got := p.stored(t); len(got) != 0 {
		t.Fatalf("revoke left %v", got)
	}
	if rec := p.put(tokTwo, hdr...); rec.Code != 401 {
		t.Fatalf("revoked credential put: %d, want 401", rec.Code)
	}
	if rec := p.do("DELETE", pushPath, "", hdr...); rec.Code != 401 {
		t.Fatalf("revoked credential delete: %d, want 401", rec.Code)
	}
	if got := p.stored(t); len(got) != 0 {
		t.Fatalf("stored %v", got)
	}
}

func TestPushTokenRoutesNeedCreds(t *testing.T) {
	g := newRig(t) // static token only, no Creds registry
	for _, m := range []string{"PUT", "DELETE"} {
		r := newReq(m, base+pushPath, "Authorization", "Bearer "+tok, jsonCT, "application/json")
		rec := httptest.NewRecorder()
		g.srv.ServeHTTP(rec, r)
		if rec.Code != 404 {
			t.Errorf("%s without Creds: %d, want 404", m, rec.Code)
		}
	}
}

func TestDevicesReportPushWithoutToken(t *testing.T) {
	p := newPushRig(t)
	a, ha := p.pair()
	b, _ := p.addCred("B")
	p.put(tokOne, ha...)
	rec := p.do("GET", devicesPath, "", ha...)
	var rows []struct {
		ID   string `json:"id"`
		Push *bool  `json:"push"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil || len(rows) != 2 {
		t.Fatalf("%d %v %s", rec.Code, err, rec.Body)
	}
	for _, r := range rows {
		if r.Push == nil || *r.Push != (r.ID == a) {
			t.Errorf("push on %s (a=%s b=%s) = %v", r.ID, a, b, r.Push)
		}
	}
	p.noLeak(t, rec, tokOne, "PushToken")
}

// the push-token operations are documented with bearer security and the 403 credential_required;
// Device carries a required push boolean and nothing that could hold the token (S-DC-4)
func TestPushTokenDocumented(t *testing.T) {
	doc := schematest.Doc(t)
	item, _ := doc["paths"].(map[string]any)["/api/v1/auth/push-token"].(map[string]any)
	for _, c := range []struct {
		method, id string
		codes      []string
	}{
		{"put", "registerPushToken", []string{"204", "400", "401", "403", "413", "415", "500"}},
		{"delete", "unregisterPushToken", []string{"204", "401", "403", "500"}},
	} {
		op, _ := item[c.method].(map[string]any)
		if op["operationId"] != c.id {
			t.Fatalf("%s: operationId = %v, want %s", c.method, op["operationId"], c.id)
		}
		if sec, _ := op["security"].([]any); len(sec) != 1 || sec[0].(map[string]any)["bearer"] == nil {
			t.Errorf("%s security = %v, want bearer", c.id, op["security"])
		}
		resp, _ := op["responses"].(map[string]any)
		for _, code := range c.codes {
			if resp[code] == nil {
				t.Errorf("%s has no %s response", c.id, code)
			}
		}
	}
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	enum := schemas["Error"].(map[string]any)["properties"].(map[string]any)["error"].(map[string]any)["properties"].(map[string]any)["code"].(map[string]any)["enum"].([]any)
	if !slices.Contains(enum, any("credential_required")) {
		t.Errorf("Error code enum lacks credential_required: %v", enum)
	}
	dev, _ := schemas["Device"].(map[string]any)
	props, _ := dev["properties"].(map[string]any)
	push, _ := props["push"].(map[string]any)
	if push["type"] != "boolean" || !slices.Contains(dev["required"].([]any), any("push")) {
		t.Errorf("Device.push = %v, required %v", push, dev["required"])
	}
	for k := range props {
		if strings.Contains(strings.ToLower(k), "token") {
			t.Errorf("Device has a field that could carry the token: %s", k)
		}
	}
	req, _ := schemas["PushTokenRequest"].(map[string]any)
	if req["additionalProperties"] != false || !slices.Equal(req["required"].([]any), []any{"token"}) {
		t.Errorf("PushTokenRequest = %v", req)
	}
}
