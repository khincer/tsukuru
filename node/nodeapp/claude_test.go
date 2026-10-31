package nodeapp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"tsukuru/node/internal/provider/claude/ccstub"
)

// The Node binary's tests double as the Claude stub: a child started with CCSTUB_ACTIVE=1 is
// this very test binary answering as `claude` (see ccstub).
func TestMain(m *testing.M) {
	ccstub.RunIfHelper()
	os.Exit(m.Run())
}

const claudeRefusal = "Claude Code version not supported; Tsukuru needs >= 2.1.310, < 3.0.0 (check TSUKURU_CLAUDE_BIN)"

// stubBin activates the ccstub for children of this test and returns the binary to name in
// TSUKURU_CLAUDE_BIN (this test binary) and the stub's log path.
func stubBin(t *testing.T, sc ccstub.Script) (bin, log string) {
	t.Helper()
	dir := t.TempDir()
	raw, err := sc.Encode()
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "script.json")
	if err := os.WriteFile(script, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	log = filepath.Join(dir, "log.jsonl")
	for _, kv := range ccstub.Env(script, log) {
		k, v, _ := strings.Cut(kv, "=")
		t.Setenv(k, v)
	}
	return os.Args[0], log
}

// claudeEnv selects the claude provider over bin, with an empty Claude config dir so no test
// ever reads the real ~/.claude.
func claudeEnv(t *testing.T, bin string, over map[string]string) map[string]string {
	t.Helper()
	env := map[string]string{
		"TSUKURU_PROVIDER": "claude", "TSUKURU_CLAUDE_BIN": bin, "CLAUDE_CONFIG_DIR": t.TempDir(),
	}
	for k, v := range over {
		env[k] = v
	}
	return env
}

// requireClaudeChild skips a test that starts a real Claude child: the provider owns the
// child's process tree with a Job Object, so it runs only on Windows (D-WIN).
func requireClaudeChild(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "windows" {
		t.Skip("the Claude provider runs only on Windows")
	}
}

// childDir is the working directory of a stub child. run returns as soon as its context ends
// while the adapter is still waiting out the child's shutdown grace, and Windows will not
// delete a directory a live process runs in, so the removal retries instead of failing the test.
func childDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "tsukuru-claude-cwd-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for end := time.Now().Add(15 * time.Second); os.RemoveAll(dir) != nil && time.Now().Before(end); {
			time.Sleep(100 * time.Millisecond)
		}
	})
	return dir
}

// TSUKURU_PROVIDER=claude selects the adapter: /node names it and reports that its
// permissions die with the process.
func TestRunClaudeSelectedReportsNonDurableOnNode(t *testing.T) {
	bin, _ := stubBin(t, ccstub.Script{})
	m := nodeInfo(t, start(t, claudeEnv(t, bin, nil)))
	p, _ := m["provider"].(map[string]any)
	caps, _ := p["capabilities"].(map[string]any)
	want := map[string]any{
		"start_session": false, "always_reply": false, "permissions_durable": false,
		"transcripts": true, "queued_prompts": true, "usage": false,
	}
	if p["name"] != "claude" || len(caps) != len(want) {
		t.Fatalf("provider = %v", m["provider"])
	}
	for k, v := range want {
		if caps[k] != v {
			t.Errorf("capabilities.%s = %v, want %v", k, caps[k], v)
		}
	}
}

// A version outside the range is a Connect refusal: exit 1 before anything binds, with the one
// refusal text, no token and no pairing line, and without the version it rejected.
func TestRunClaudeVersionRefusalExit1BeforeBind(t *testing.T) {
	bin, _ := stubBin(t, ccstub.Script{Version: "2.1.309 (Claude Code)"})
	addr := freeAddr(t)
	n := start(t, claudeEnv(t, bin, map[string]string{"TSUKURU_ADDR": addr}))
	if code := n.exit(); code != 1 {
		t.Fatalf("exit %d, want 1; stderr:\n%s", code, n.out)
	}
	out := n.out.String()
	if !strings.Contains(out, claudeRefusal) {
		t.Errorf("the refusal text is missing:\n%s", out)
	}
	for _, bad := range []string{"2.1.309", "tsukuru: open", "tsukuru: pair", "#code=", fixedToken} {
		if strings.Contains(out, bad) {
			t.Errorf("output contains %q:\n%s", bad, out)
		}
	}
	if !refused(addr) {
		t.Error("something listens on the chosen port")
	}
}

// A .cmd shim is refused before any process is started: the stub's log is never created, so not
// even the version probe ran. The text names npm's shim and never the path it was given.
func TestRunClaudeShimRefusedBeforeSpawn(t *testing.T) {
	_, log := stubBin(t, ccstub.Script{})
	dir := t.TempDir()
	shim := filepath.Join(dir, "claude.CMD")
	addr := freeAddr(t)
	n := start(t, claudeEnv(t, shim, map[string]string{"TSUKURU_ADDR": addr}))
	if code := n.exit(); code != 1 {
		t.Fatalf("exit %d, want 1; stderr:\n%s", code, n.out)
	}
	out := n.out.String()
	if !strings.Contains(out, "claude.cmd") || strings.Contains(out, dir) {
		t.Errorf("the refusal must name npm's claude.cmd and no path:\n%s", out)
	}
	for _, bad := range []string{"tsukuru: open", "tsukuru: pair", "#code=", fixedToken} {
		if strings.Contains(out, bad) {
			t.Errorf("output contains %q:\n%s", bad, out)
		}
	}
	if _, err := os.Stat(log); err == nil {
		t.Error("the stub ran: a shim must be refused before any spawn")
	}
	if !refused(addr) {
		t.Error("something listens on the chosen port")
	}
}

// TSUKURU_CLAUDE_BIN is the binary a session is driven with: a prompt for a session found on
// disk starts the stub with --resume and the configured permission mode, and its text reaches stdin.
func TestClaudeBinOverrideSpawnsStub(t *testing.T) {
	requireClaudeChild(t)
	const sid = "00000000-0000-4000-8000-0000000000aa"
	bin, log := stubBin(t, ccstub.Script{Steps: []ccstub.Step{
		ccstub.Expect(ccstub.ExpectUser), ccstub.Emit(ccstub.Init(sid), ccstub.Result(sid, "done")), ccstub.Hang(),
	}})
	cfg, cwd := t.TempDir(), childDir(t)
	entry, err := json.Marshal(map[string]any{
		"type": "user", "sessionId": sid, "cwd": cwd,
		"message": map[string]any{"role": "user", "content": "earlier"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(cfg, "projects", "p"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg, "projects", "p", sid+".jsonl"), append(entry, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	n := start(t, claudeEnv(t, bin, map[string]string{"CLAUDE_CONFIG_DIR": cfg, "TSUKURU_CLAUDE_PERMISSION_MODE": "acceptEdits"}))
	base, tok, _ := strings.Cut(n.url(), "/#token=")
	if code, body := call(t, "POST", base+"/api/v1/sessions/"+sid+"/prompt", tok, `{"text":"hello stub"}`); code != 202 {
		t.Fatalf("POST prompt: %d %s", code, body)
	}
	n.eventually(func() bool {
		lg, err := ccstub.ReadLog(log)
		return err == nil && len(lg.Stdin) > 0
	})
	lg, err := ccstub.ReadLog(log)
	if err != nil {
		t.Fatal(err)
	}
	argv := strings.Join(lg.Args, " ")
	if !strings.Contains(argv, "--resume "+sid) || strings.Contains(argv, "hello stub") {
		t.Errorf("argv = %q, want --resume %s and no prompt text", argv, sid)
	}
	if !strings.Contains(argv, "--permission-mode acceptEdits") {
		t.Errorf("argv = %q, want the configured permission mode", argv)
	}
	if !strings.Contains(lg.Stdin[0], "hello stub") {
		t.Errorf("the prompt did not reach the child's stdin: %q", lg.Stdin[0])
	}
}
