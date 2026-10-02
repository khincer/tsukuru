package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"tsukuru/node/internal/api"
	"tsukuru/node/internal/events"
)

var pairRe = regexp.MustCompile(`(?m)^tsukuru: pair (http://\S+?)/#code=([A-Za-z0-9_-]{22})$`)

// pair waits for the pair line and returns the base URL and the code it carries.
func (n *node) pair() (base, code string) {
	var m []string
	eventually(n.t, func() bool { m = pairRe.FindStringSubmatch(n.out.String()); return m != nil })
	return m[1], m[2]
}

// exchange posts the code and returns the status, the body and the credential (when 201).
func exchange(t *testing.T, base, code string) (int, string, string) {
	t.Helper()
	st, body := call(t, "POST", base+"/api/v1/auth/exchange", "", fmt.Sprintf(`{"code":%q,"name":"t"}`, code))
	var r struct{ Credential string }
	if st == 201 {
		if err := json.Unmarshal([]byte(body), &r); err != nil || r.Credential == "" {
			t.Fatalf("exchange body %q: %v", body, err)
		}
	}
	return st, body, r.Credential
}

func headSeq(t *testing.T, path string) (n int64) {
	t.Helper()
	if err := rawDB(t, path).QueryRow(`SELECT coalesce(max(seq),0) FROM events`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestPairLineAndExchange(t *testing.T) {
	n := start(t, nil)
	base, code := n.pair()
	openBase, tok, ok := strings.Cut(n.url(), "/#token=")
	if !ok || openBase != base {
		t.Fatalf("open line %q lost its #token= or differs from the pair base %q", n.url(), base)
	}
	if st, _, cred := exchange(t, base, code); st != 201 {
		t.Fatalf("exchange: %d", st)
	} else if c, _ := call(t, "GET", base+"/api/v1/node", cred, ""); c != 200 {
		t.Errorf("credential: %d, want 200", c)
	}
	if st, body, _ := exchange(t, base, code); st != 401 || !strings.Contains(body, "invalid_code") {
		t.Errorf("reuse: %d %q, want 401 invalid_code", st, body)
	}
	if c, _ := call(t, "GET", base+"/api/v1/node", tok, ""); c != 200 {
		t.Errorf("generated token: %d, want 200", c)
	}
}

func TestRestartKeepsCredentialAndRenewsCode(t *testing.T) {
	const static = "aB_-aB_-aB_-aB_-aB_-aB_-aB_-aB_-"
	path := dbFile(t)
	a := start(t, map[string]string{"TSUKURU_DB_PATH": path})
	baseA, codeA := a.pair()
	_, _, cred := exchange(t, baseA, codeA)
	a.cancel()
	if c := a.exit(); c != 0 {
		t.Fatalf("A exit %d", c)
	}

	b := start(t, map[string]string{"TSUKURU_DB_PATH": path, "TSUKURU_TOKEN": static})
	baseB, codeB := b.pair()
	if codeB == codeA {
		t.Error("restart printed the same code")
	}
	if c, _ := call(t, "GET", baseB+"/api/v1/node", cred, ""); c != 200 {
		t.Errorf("credential after restart: %d, want 200", c)
	}
	if c, _ := call(t, "GET", baseB+"/api/v1/node", static, ""); c != 200 {
		t.Errorf("TSUKURU_TOKEN: %d, want 200", c)
	}
	if st, body, _ := exchange(t, baseB, codeA); st != 401 || !strings.Contains(body, "invalid_code") {
		t.Errorf("old code: %d %q, want 401 invalid_code", st, body)
	}
}

func TestRevokeSurvivesRestart(t *testing.T) {
	path := dbFile(t)
	a := start(t, map[string]string{"TSUKURU_DB_PATH": path})
	baseA, codeA := a.pair()
	_, bodyKeep, keep := exchange(t, baseA, codeA)
	if c, _ := call(t, "GET", baseA+"/api/v1/node", keep, ""); c != 200 {
		t.Fatalf("credential: %d", c)
	}
	// each Node start issues one code, so the second device pairs with the next Node
	var kept struct{ ID string }
	if err := json.Unmarshal([]byte(bodyKeep), &kept); err != nil {
		t.Fatal(err)
	}
	a.cancel()
	if c := a.exit(); c != 0 {
		t.Fatalf("A exit %d", c)
	}

	b := start(t, map[string]string{"TSUKURU_DB_PATH": path})
	baseB, codeB := b.pair()
	_, bodyGone, gone := exchange(t, baseB, codeB)
	var goneID struct{ ID string }
	if err := json.Unmarshal([]byte(bodyGone), &goneID); err != nil {
		t.Fatal(err)
	}
	if c, _ := call(t, "DELETE", baseB+"/api/v1/auth/devices/"+goneID.ID, keep, ""); c != 204 {
		t.Fatalf("revoke: %d, want 204", c)
	}
	if c, _ := call(t, "GET", baseB+"/api/v1/node", gone, ""); c != 401 {
		t.Fatalf("revoked, same run: %d, want 401", c)
	}
	b.cancel()
	if c := b.exit(); c != 0 {
		t.Fatalf("B exit %d", c)
	}

	c := start(t, map[string]string{"TSUKURU_DB_PATH": path})
	baseC, _ := c.pair()
	if st, _ := call(t, "GET", baseC+"/api/v1/node", gone, ""); st != 401 {
		t.Errorf("revoked credential after restart: %d, want 401", st)
	}
	if st, _ := call(t, "GET", baseC+"/api/v1/node", keep, ""); st != 200 {
		t.Errorf("surviving credential after restart: %d, want 200", st)
	}
	if st, body := call(t, "GET", baseC+"/api/v1/auth/devices", keep, ""); st != 200 || !strings.Contains(body, goneID.ID) || !strings.Contains(body, kept.ID) {
		t.Errorf("devices after restart: %d %s", st, body)
	}
}

func TestRefusedNodePrintsNoPairLine(t *testing.T) {
	path := dbFile(t)
	a := start(t, map[string]string{"TSUKURU_DB_PATH": path})
	a.pair()
	b := start(t, map[string]string{"TSUKURU_DB_PATH": path})
	if c := b.exit(); c != 3 {
		t.Fatalf("exit %d, want 3", c)
	}
	if s := b.out.String(); strings.Contains(s, "pair") || strings.Contains(s, "#code=") {
		t.Errorf("a refused Node printed a pair line:\n%s", s)
	}
}

func TestSecretsStayOffLogsEventsAndErrors(t *testing.T) {
	path := dbFile(t)
	n := start(t, map[string]string{"TSUKURU_DB_PATH": path})
	base, code := n.pair()
	api1 := base + "/api/v1"
	var errs strings.Builder
	st, body, cred := exchange(t, base, code)
	if st != 201 {
		t.Fatalf("exchange: %d", st)
	}
	_, wrong := call(t, "POST", api1+"/auth/exchange", "", `{"code":"nope"}`)
	_, bad := call(t, "POST", api1+"/auth/exchange", "", `{"code":`)
	_, used := call(t, "POST", api1+"/auth/exchange", "", fmt.Sprintf(`{"code":%q}`, code))
	_, unauth := call(t, "GET", api1+"/node", "", "")
	_, badTok := call(t, "GET", api1+"/node", cred+"x", "")
	errs.WriteString(wrong + bad + used + unauth + badTok)

	// Give the log rows to scan, then pin the head: an exchange appends nothing.
	if c, _ := call(t, "POST", api1+"/sessions/s1/prompt", cred, `{"text":"hi"}`); c != 202 {
		t.Fatalf("prompt: %d", c)
	}
	eventually(t, func() bool { return headSeq(t, path) > 0 })
	call(t, "GET", api1+"/approvals", cred, "")
	head := headSeq(t, path)
	exchange(t, base, code) // 401: must not append
	if h := headSeq(t, path); h != head {
		t.Errorf("head seq %d -> %d across an exchange", head, h)
	}

	var rows strings.Builder
	rs, err := rawDB(t, path).Query(`SELECT ts||type||coalesce(project_id,'')||coalesce(session_id,'')||coalesce(correlation_id,'')||payload FROM events`)
	if err != nil {
		t.Fatal(err)
	}
	for rs.Next() {
		var s string
		rs.Scan(&s)
		rows.WriteString(s)
	}
	rs.Close()
	if rows.Len() == 0 {
		t.Fatal("no event rows: the scan would be vacuous")
	}
	for name, hay := range map[string]string{"events": rows.String(), "error bodies": errs.String()} {
		if strings.Contains(hay, code) || strings.Contains(hay, cred) {
			t.Errorf("a secret reached the %s: %s", name, hay)
		}
	}
	if strings.Contains(body, code) {
		t.Errorf("the 201 body echoes the code: %s", body)
	}
	out := n.out.String()
	if c := strings.Count(out, code); c != 1 {
		t.Errorf("code appears %d times on stderr, want 1 (the pair line)", c)
	}
	if strings.Contains(out, cred) {
		t.Errorf("the credential reached stderr:\n%s", out)
	}
}

func TestConfigRenderingLeaksNoSecret(t *testing.T) {
	st, err := events.Open(dbFile2(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	c, err := api.NewCreds(t.Context(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	const tok = "aB_-aB_-aB_-aB_-aB_-aB_-aB_-aB_-"
	cfg := api.Config{Token: tok, Creds: c}
	for _, s := range []string{fmt.Sprintf("%v", cfg), fmt.Sprintf("%+v", cfg), fmt.Sprintf("%#v", cfg)} {
		if strings.Contains(s, tok) || strings.Contains(s, c.Code()) {
			t.Errorf("rendering leaks a secret: %s", s)
		}
	}
}

func dbFile2(t *testing.T) string { t.Helper(); return t.TempDir() + "/c.db" }
