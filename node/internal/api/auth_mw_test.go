package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// mwRig serves a probe route that echoes the credential id from the request context.
func mwRig(t *testing.T, withCreds bool) (srv http.Handler, g *credRig, cred, credId string) {
	t.Helper()
	g = newCredRig(t)
	c := cfg()
	if withCreds {
		c.Creds = g.c
	}
	m := testMux().(*http.ServeMux)
	route(m, "GET", "/api/v1/probe", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("id=" + credID(r.Context()))) })
	id, cr, ok := g.exchange(g.c.Code())
	if !ok {
		t.Fatal("exchange failed")
	}
	return newServer(c, m), g, cr, id
}

func get(h http.Handler, target string, kv ...string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, newReq("GET", base+target, kv...))
	return rec
}

func TestAuthAcceptsStoredCredential(t *testing.T) {
	h, _, cred, id := mwRig(t, true)
	bearer := func(v string) string { return "Bearer " + v }

	if rec := get(h, "/api/v1/probe", "Authorization", bearer(cred)); rec.Code != 200 || rec.Body.String() != "id="+id {
		t.Fatalf("credential: %d %q, want 200 id=%s", rec.Code, rec.Body, id)
	}
	if rec := get(h, "/api/v1/probe", "Authorization", bearer(tok)); rec.Code != 200 || rec.Body.String() != "id=" {
		t.Fatalf("static token: %d %q, want 200 id=", rec.Code, rec.Body)
	}
	for name, kv := range map[string][]string{
		"unknown bearer":    {"Authorization", bearer("nope")},
		"prefix of cred":    {"Authorization", bearer(cred[:20])},
		"cred plus suffix":  {"Authorization", bearer(cred + "x")},
		"no header":         nil,
		"credential in URL": nil,
	} {
		target := "/api/v1/probe"
		if name == "credential in URL" {
			target += "?token=" + cred
		}
		rec := get(h, target, kv...)
		if rec.Code != 401 || envelope(t, rec) != "unauthorized" {
			t.Fatalf("%s: %d, want 401 unauthorized", name, rec.Code)
		}
	}
	// the WS subprotocol carries the same credentials
	if rec := get(h, "/api/v1/probe", "Sec-WebSocket-Protocol", "tsukuru.v1, bearer."+cred); rec.Code != 200 || rec.Body.String() != "id="+id {
		t.Fatalf("subprotocol credential: %d %q", rec.Code, rec.Body)
	}
}

func TestAuthTouchesStoredCredential(t *testing.T) {
	h, g, cred, _ := mwRig(t, true)
	get(h, "/api/v1/probe", "Authorization", "Bearer "+cred)
	if a := g.active(); len(a) != 1 || a[0].LastUsedAt == nil {
		t.Fatalf("last_used_at not written after an authenticated request: %+v", a)
	}
}

func TestNilCredsAcceptsOnlyStaticToken(t *testing.T) {
	h, _, cred, _ := mwRig(t, false)
	if rec := get(h, "/api/v1/probe", "Authorization", "Bearer "+cred); rec.Code != 401 {
		t.Fatalf("credential with nil Creds: %d, want 401", rec.Code)
	}
	if rec := get(h, "/api/v1/probe", "Authorization", "Bearer "+tok); rec.Code != 200 {
		t.Fatalf("static token with nil Creds: %d, want 200", rec.Code)
	}
}

func TestConfigRenderingHidesCreds(t *testing.T) {
	g := newCredRig(t)
	c := cfg()
	c.Creds = g.c
	for _, s := range []string{c.String(), c.GoString(), c.LogValue().String()} {
		if strings.Contains(s, g.c.Code()) || strings.Contains(s, "Creds") {
			t.Fatalf("Config rendering exposes Creds: %s", s)
		}
	}
}
