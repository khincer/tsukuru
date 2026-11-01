package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

const devicesPath = prefix + "/auth/devices"

// addCred stores and caches one more credential (the rig's exchange only gives one).
func (e *exRig) addCred(name string) (id, cred string) {
	e.t.Helper()
	cred = randToken(32)
	row, err := e.st.CreateCredential(context.Background(), name, hashOf(cred))
	if err != nil {
		e.t.Fatal(err)
	}
	e.c.mu.Lock()
	e.c.byHash[row.Hash] = &credEntry{id: row.ID}
	e.c.mu.Unlock()
	return row.ID, cred
}

// pair returns credential A (through the real exchange) as id and bearer header.
func (e *exRig) pair() (id string, hdr []string) {
	e.t.Helper()
	var m map[string]string
	if err := json.Unmarshal(e.valid("A").Body.Bytes(), &m); err != nil {
		e.t.Fatal(err)
	}
	return m["id"], []string{"Authorization", "Bearer " + m["credential"]}
}

func bearerOf(c string) []string { return []string{"Authorization", "Bearer " + c} }

func TestListDevices(t *testing.T) {
	e := newExRig(t)
	a, ha := e.pair()
	b, _ := e.addCred("B")
	if _, err := e.st.RevokeCredential(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		who string
		hdr []string
		cur string // the id that must be current; "" for none
	}{{"credential", ha, a}, {"static", bearerOf(tok), ""}} {
		rec := e.do("GET", devicesPath, "", c.hdr...)
		raw := rec.Body.String()
		if rec.Code != 200 || rec.Header().Get("Content-Type") != "application/json" || !strings.HasPrefix(raw, "[") {
			t.Fatalf("%s: %d %q", c.who, rec.Code, raw)
		}
		var rows []map[string]any
		if err := json.Unmarshal([]byte(raw), &rows); err != nil || len(rows) != 2 {
			t.Fatalf("%s: %v %q", c.who, err, raw)
		}
		for _, r := range rows {
			if len(r) != 7 {
				t.Fatalf("%s: keys %v, want exactly id,name,created_at,last_used_at,revoked_at,current,push", c.who, r)
			}
			for _, k := range []string{"id", "name", "created_at", "last_used_at", "revoked_at", "current", "push"} {
				if _, ok := r[k]; !ok {
					t.Fatalf("%s: missing %s in %v", c.who, k, r)
				}
			}
			id := r["id"].(string)
			if r["current"] != (id == c.cur) {
				t.Errorf("%s: current on %s = %v", c.who, id, r["current"])
			}
			if (id == b) != (r["revoked_at"] != nil) {
				t.Errorf("%s: revoked_at on %s = %v", c.who, id, r["revoked_at"])
			}
		}
		if strings.Contains(raw, "hash") || strings.Contains(raw, ha[1][len("Bearer "):]) {
			t.Errorf("%s: secret in %q", c.who, raw)
		}
	}
}

func TestRevokeDevice(t *testing.T) {
	e := newExRig(t)
	a, ha := e.pair()
	b, cb := e.addCred("B")
	head := func() int64 { s, _ := e.st.Head(context.Background()); return s }
	h0 := head()
	del := func(id string, kv []string) int { return e.do("DELETE", devicesPath+"/"+id, "", kv...).Code }

	if got := del(b, ha); got != 204 {
		t.Fatalf("revoke B: %d", got)
	}
	if got := e.do("GET", prefix+"/node", "", bearerOf(cb)...).Code; got != 401 {
		t.Fatalf("B after revoke: %d", got)
	}
	if got := e.do("GET", prefix+"/node", "", ha...).Code; got != 200 {
		t.Fatalf("A after revoking B: %d", got)
	}
	if got := del(b, ha); got != 204 {
		t.Fatalf("repeat revoke: %d", got)
	}
	if rec := e.do("DELETE", devicesPath+"/nope", "", ha...); rec.Code != 404 || envelope(t, rec) != "not_found" {
		t.Fatalf("unknown id: %d", rec.Code)
	}
	if rows, _ := e.st.ListCredentials(context.Background()); len(rows) != 2 || rows[0].RevokedAt == nil && rows[1].RevokedAt == nil {
		t.Fatalf("revoke must keep the row and set revoked_at: %+v", rows)
	}
	if head() != h0 {
		t.Fatalf("head moved %d -> %d", h0, head())
	}
	if got := del(a, ha); got != 204 { // self revoke
		t.Fatalf("self revoke: %d", got)
	}
	for _, p := range []string{"/node", "/approvals", "/auth/devices"} {
		if got := e.do("GET", prefix+p, "", ha...).Code; got != 401 {
			t.Errorf("A after self revoke on %s: %d", p, got)
		}
	}
}

// wsRev serves the rig with Creds over a real listener; dial takes a bearer credential.
func wsRev(t *testing.T) (*exRig, *wsSrv, func(cred string) *websocket.Conn) {
	t.Helper()
	g := newRig(t)
	e := &exRig{credRig: newCredRig(t)}
	s := g.wsServe(func(c *Config) { c.Creds = e.c })
	return e, s, func(cred string) *websocket.Conn {
		return s.mustDial(t, "", func(o *websocket.DialOptions) { o.Subprotocols = []string{"tsukuru.v1", "bearer." + cred} })
	}
}

// stays reports whether the socket is still open: a read must time out, not end.
func stays(c *websocket.Conn) bool {
	rc, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	_, _, err := c.Read(rc)
	return errors.Is(err, context.DeadlineExceeded)
}

func wantRevoked(t *testing.T, c *websocket.Conn, who string) {
	t.Helper()
	rc, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _, err := c.Read(rc)
	var ce websocket.CloseError
	if !errors.As(err, &ce) || ce.Code != websocket.StatusPolicyViolation || ce.Reason != "revoked" {
		t.Fatalf("%s: %v, want close 1008 \"revoked\"", who, err)
	}
}

func TestRevokeClosesOnlyThatCredentialsSockets(t *testing.T) {
	e, _, dial := wsRev(t)
	a, ca := e.addCred("A")
	_, cb := e.addCred("B")
	a1, a2, b1, st1 := dial(ca), dial(ca), dial(cb), dial(tok)
	if found, err := e.c.revoke(context.Background(), a); !found || err != nil {
		t.Fatal(found, err)
	}
	wantRevoked(t, a1, "A socket 1")
	wantRevoked(t, a2, "A socket 2")
	if !stays(b1) {
		t.Error("B's socket must stay open")
	}
	if !stays(st1) {
		t.Error("the static-token socket must stay open")
	}
}

func TestWatchAfterRevokeReportsRevoked(t *testing.T) {
	e := newExRig(t)
	a, _ := e.addCred("A")
	if _, err := e.c.revoke(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	called := false
	stop, revoked := e.c.watch(a, func() { called = true })
	stop()
	if !revoked || called {
		t.Fatalf("revoked=%v called=%v, want revoked=true and no registration", revoked, called)
	}
	b, _ := e.addCred("B")
	stop, revoked = e.c.watch(b, func() {})
	stop()
	if revoked {
		t.Error("an active credential must not be reported revoked")
	}
}

// The handshake passes auth, then the credential is revoked before the socket registers:
// the handler must still close it. A static bearer plus an injected id reproduces that
// state (the injected id is what the chain would have set).
func TestHandshakeRevokeRaceClosesSocket(t *testing.T) {
	g := newRig(t)
	e := &exRig{credRig: newCredRig(t)}
	a, _ := e.addCred("A")
	if _, err := e.c.revoke(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	s := g.wsServe(func(c *Config) { c.Creds = e.c })
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Host = s.addr // hostOK expects the configured port, not this front server's
		s.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), credKey{}, a)))
	}))
	t.Cleanup(ts.Close)
	c, _, err := websocket.Dial(ctx, "ws://"+ts.Listener.Addr().String()+"/api/v1/ws", &websocket.DialOptions{Subprotocols: []string{"tsukuru.v1", "bearer." + tok}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	wantRevoked(t, c, "raced socket")
}

func TestRevokeDBFailureKeepsTheCredential(t *testing.T) {
	e := newExRig(t)
	a, ha := e.pair()
	e.st.Close()
	if rec := e.do("DELETE", devicesPath+"/"+a, "", ha...); rec.Code != 500 || envelope(t, rec) != "internal" {
		t.Fatalf("revoke on a dead store: %d", rec.Code)
	}
	if got := e.do("GET", prefix+"/node", "", ha...).Code; got != 200 {
		t.Fatalf("credential after a failed revoke: %d, want 200 (DB first)", got)
	}
}
