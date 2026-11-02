package nodeapp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"
	"testing"

	"tsukuru/node/internal/api"
	"tsukuru/node/internal/commands"
	"tsukuru/node/internal/events"
	"tsukuru/node/internal/provider"
)

var pairRe = regexp.MustCompile(`(?m)^tsukuru: pair (https?://\S+?)/#code=([A-HJKMNP-TV-Z2-9]{8})$`)

// pair waits for the pair line and returns the base URL and the code it carries.
func (n *node) pair() (base, code string) {
	var m []string
	n.eventually(func() bool { m = pairRe.FindStringSubmatch(n.out.String()); return m != nil })
	return m[1], m[2]
}

// remint waits until want pair lines have been printed and returns the last one.
func (n *node) remint(want int) (base, code string) {
	n.t.Helper()
	var all [][]string
	n.eventually(func() bool {
		all = pairRe.FindAllStringSubmatch(n.out.String(), -1)
		return len(all) >= want
	})
	last := all[len(all)-1]
	return last[1], last[2]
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
	if open := n.open(); open != base+"/" {
		t.Fatalf("open line %q differs from the pair base %q", open, base)
	}
	if st, _, cred := exchange(t, base, code); st != 201 {
		t.Fatalf("exchange: %d", st)
	} else if c, _ := call(t, "GET", base+"/api/v1/node", cred, ""); c != 200 {
		t.Errorf("credential: %d, want 200", c)
	}
	if st, body, _ := exchange(t, base, code); st != 401 || !strings.Contains(body, "invalid_code") {
		t.Errorf("reuse: %d %q, want 401 invalid_code", st, body)
	}
	if c, _ := call(t, "GET", base+"/api/v1/node", n.tok, ""); c != 200 {
		t.Errorf("static token: %d, want 200", c)
	}
}

// TestPairRemint: S5.1, S5.3 and S5.4 in one node. A line whose TrimSpace is
// exactly "pair" re-mints; PAIR, "pair now" and an empty line are silent; and a
// cap-killed code is replaced by one with a full budget.
func TestPairRemint(t *testing.T) {
	n := start(t, nil)
	base, c0 := n.pair()

	if _, err := io.WriteString(n.in, "PAIR\npair now\n\n  pair  \n"); err != nil {
		t.Fatalf("write stdin: %v", err)
	}
	_, c1 := n.remint(2)
	if c1 == c0 {
		t.Error("re-mint printed the same code")
	}
	if got := len(pairRe.FindAllString(n.out.String(), -1)); got != 2 {
		t.Errorf("%d pair lines after one padded pair, want exactly 2 (PAIR, pair now and an empty line must be silent)", got)
	}
	if st, body, _ := exchange(t, base, c0); st != 401 || !strings.Contains(body, "invalid_code") {
		t.Errorf("old code after re-mint: %d %q, want 401 invalid_code", st, body)
	}
	if st, _, _ := exchange(t, base, c1); st != 201 {
		t.Errorf("re-minted code: %d, want 201", st)
	}

	if _, err := io.WriteString(n.in, "pair\n"); err != nil {
		t.Fatalf("write stdin: %v", err)
	}
	_, c2 := n.remint(3)
	for i := range 10 {
		if st, _, _ := exchange(t, base, "AAAAAAAA"); st != 401 {
			t.Fatalf("wrong attempt %d on the new code: %d, want 401", i+1, st)
		}
	}
	if st, _, _ := exchange(t, base, c2); st != 401 {
		t.Errorf("capped code: %d, want 401", st)
	}
	if _, err := io.WriteString(n.in, "pair\n"); err != nil {
		t.Fatalf("write stdin: %v", err)
	}
	_, c3 := n.remint(4)
	if c3 == c2 {
		t.Error("re-mint after the cap printed the same code")
	}
	if st, _, _ := exchange(t, base, c3); st != 201 {
		t.Errorf("re-minted code after the cap: %d, want 201 (a fresh code gets a full budget)", st)
	}
	if got := len(pairRe.FindAllString(n.out.String(), -1)); got != 4 {
		t.Errorf("%d pair lines, want 4 (each mint prints exactly one)", got)
	}
}

// TestPairRemintPublicOrigin: S5.2. With TSUKURU_PUBLIC_URL the re-mint prints exactly
// the pair line for that origin and nothing else — no second open line.
func TestPairRemintPublicOrigin(t *testing.T) {
	const public = "https://box.ts.net"
	n := start(t, map[string]string{"TSUKURU_PUBLIC_URL": public})
	base, c0 := n.pair()
	if base != public {
		t.Fatalf("startup pair base %q, want %q", base, public)
	}
	before := n.out.String()

	if _, err := io.WriteString(n.in, "pair\n"); err != nil {
		t.Fatalf("write stdin: %v", err)
	}
	_, c1 := n.remint(2)
	if c1 == c0 {
		t.Error("re-mint printed the same code")
	}
	want := "tsukuru: pair " + public + "/#code=" + c1
	if got := strings.TrimSpace(strings.TrimPrefix(n.out.String(), before)); got != want {
		t.Errorf("re-mint printed %q, want exactly %q", got, want)
	}
	if got := strings.Count(n.out.String(), "tsukuru: open "); got != 2 {
		t.Errorf("%d open lines, want the 2 startup ones only; stderr:\n%s", got, n.out)
	}
}

// TestPairStdinEOF: S5.5. Stdin closed before any input ends the reader only: the
// startup code still pairs, the Node keeps serving and shuts down cleanly.
func TestPairStdinEOF(t *testing.T) {
	n := start(t, nil)
	base, code := n.pair()
	if err := n.in.Close(); err != nil {
		t.Fatalf("close stdin: %v", err)
	}
	if st, _, _ := exchange(t, base, code); st != 201 {
		t.Errorf("startup code after stdin EOF: %d, want 201", st)
	}
	if c, _ := call(t, "GET", base+"/api/v1/node", n.tok, ""); c != 200 {
		t.Errorf("node after stdin EOF: %d, want 200", c)
	}
	n.cancel()
	if c := n.exit(); c != 0 {
		t.Errorf("exit %d after stdin EOF and cancel, want 0; stderr:\n%s", c, n.out)
	}
	if got := len(pairRe.FindAllString(n.out.String(), -1)); got != 1 {
		t.Errorf("%d pair lines, want the startup one only", got)
	}
}

// TestRemintedCodeScrubbed: S5.6. A re-minted code appended through AddSecret is
// scrubbed from a permission.asked payload before it reaches the log.
func TestRemintedCodeScrubbed(t *testing.T) {
	var svc *commands.Service
	old := newService
	newService = func(st *events.Store, p provider.Provider, creds *api.Creds) *commands.Service {
		svc = old(st, p, creds)
		return svc
	}
	t.Cleanup(func() { newService = old })

	n := start(t, nil)
	base, c0 := n.pair()
	if _, err := io.WriteString(n.in, "pair\n"); err != nil {
		t.Fatalf("write stdin: %v", err)
	}
	_, code := n.remint(2)
	if code == c0 {
		t.Fatal("no re-mint")
	}
	raw, err := json.Marshal(map[string]string{"command": "echo " + code})
	if err != nil {
		t.Fatal(err)
	}
	// Reading stderr through syncBuf is also what orders the captured svc before this call.
	if err := svc.Ingest(context.Background(), provider.Event{Type: provider.PermissionAsked, SessionID: "s9", PermissionID: "p9", Raw: raw}); err != nil {
		t.Fatal(err)
	}
	_, body := call(t, "GET", base+"/api/v1/events?from_seq=0", n.tok, "")
	if strings.Contains(body, code) {
		t.Errorf("the re-minted code reached the log: %s", body)
	}
	if !strings.Contains(body, "[scrubbed]") {
		t.Errorf("the re-minted code was not scrubbed: %s", body)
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
	sessions(t, base, cred)
	if c, _ := call(t, "POST", api1+"/sessions/ses_demo/prompt", cred, `{"text":"hi"}`); c != 202 {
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
