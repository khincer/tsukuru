package ccstub

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"tsukuru/node/internal/provider/claude"
)

func TestMain(m *testing.M) {
	RunIfHelper()
	os.Exit(m.Run())
}

const sid = "00000000-0000-4000-8000-000000000001"

// stub is one running re-exec of the test binary as the fake Claude.
type stub struct {
	t      *testing.T
	cmd    *exec.Cmd
	in     io.WriteCloser
	lines  chan string
	stderr *bytes.Buffer
	log    string
	reads  sync.WaitGroup
}

func start(t *testing.T, sc Script, extraEnv []string, args ...string) *stub {
	t.Helper()
	dir := t.TempDir()
	data, err := sc.Encode()
	script := filepath.Join(dir, "script.json")
	if err == nil {
		err = os.WriteFile(script, data, 0o600)
	}
	s := &stub{t: t, lines: make(chan string, 256), stderr: &bytes.Buffer{}, log: filepath.Join(dir, "log.jsonl")}
	s.cmd = exec.Command(os.Args[0], args...)
	s.cmd.Env = append(append(os.Environ(), Env(script, s.log)...), extraEnv...)
	s.cmd.Stderr = s.stderr
	var out io.Reader
	if err == nil {
		if s.in, err = s.cmd.StdinPipe(); err == nil {
			if out, err = s.cmd.StdoutPipe(); err == nil {
				err = s.cmd.Start()
			}
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.cmd.Process.Kill(); _ = s.cmd.Wait() })
	s.reads.Add(1)
	go func() {
		defer s.reads.Done()
		defer close(s.lines)
		r := bufio.NewReader(out)
		for {
			l, err := r.ReadString('\n')
			if l != "" {
				s.lines <- strings.TrimRight(l, "\r\n")
			}
			if err != nil {
				return
			}
		}
	}()
	return s
}

func (s *stub) line() string {
	s.t.Helper()
	select {
	case l, ok := <-s.lines:
		if !ok {
			s.t.Fatal("stdout closed, wanted a line")
		}
		return l
	case <-time.After(10 * time.Second):
		s.t.Fatal("timed out waiting for a stub line")
	}
	return ""
}

func (s *stub) send(l string) {
	s.t.Helper()
	if _, err := io.WriteString(s.in, l+"\n"); err != nil {
		s.t.Fatalf("write to stub: %v", err)
	}
}

// wait returns the exit code once the stub ended on its own.
func (s *stub) wait() int {
	s.t.Helper()
	done := make(chan struct{})
	go func() { s.reads.Wait(); _ = s.cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		s.t.Fatal("stub did not exit")
	}
	return s.cmd.ProcessState.ExitCode()
}

func typeOf(t *testing.T, l string) string {
	t.Helper()
	var m struct {
		Type    string `json:"type"`
		Subtype string `json:"subtype"`
	}
	if err := json.Unmarshal([]byte(l), &m); err != nil {
		t.Fatalf("not JSON: %v", err)
	}
	if m.Subtype != "" {
		return m.Type + "/" + m.Subtype
	}
	return m.Type
}

func userFrame(text string) string {
	return `{"type":"user","session_id":"` + sid + `","message":{"role":"user","content":[{"type":"text","text":"` + text + `"}]},"parent_tool_use_id":null}`
}

const allow = `{"type":"control_response","response":{"subtype":"success","request_id":"req-0001","response":{"behavior":"allow"}}}`

func TestStubVarsHaveNoTsukuruPrefix(t *testing.T) {
	for _, n := range []string{EnvActive, EnvScript, EnvLog, EnvGrandchild} {
		if strings.HasPrefix(n, "TSUKURU_") || !strings.HasPrefix(n, "CCSTUB_") {
			t.Errorf("%q must use the CCSTUB_ prefix, never TSUKURU_ (the child env filter strips TSUKURU_*)", n)
		}
	}
}

func TestStubLogsEnvNamesOnly(t *testing.T) {
	s := start(t, Script{Steps: []Step{Exit(0)}}, []string{"CCSTUB_PROBE_SECRET=hunter2-value"}, "-p", "--resume", sid)
	if code := s.wait(); code != 0 {
		t.Fatalf("exit %d", code)
	}
	raw, err := os.ReadFile(s.log)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("hunter2-value")) {
		t.Fatal("the stub log holds an env VALUE")
	}
	lg, err := ReadLog(s.log)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, n := range lg.EnvNames {
		names[n] = true
	}
	for _, want := range []string{EnvActive, EnvScript, EnvLog, "CCSTUB_PROBE_SECRET"} {
		if !names[want] {
			t.Errorf("env names miss %q: %v", want, lg.EnvNames)
		}
	}
	if got := strings.Join(lg.Args, " "); got != "-p --resume "+sid {
		t.Errorf("argv = %q", got)
	}
}

func TestStubVersionReply(t *testing.T) {
	for _, tt := range []struct {
		name string
		sc   Script
		out  string
		code int
	}{
		{"default", Script{}, "2.1.312 (Claude Code)", 0},
		{"custom", Script{Version: "3.0.0 (Claude Code)"}, "3.0.0 (Claude Code)", 0},
		{"failing", Script{Version: "boom", VersionExit: 7}, "boom", 7},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := start(t, tt.sc, nil, "--version")
			if got := s.line(); got != tt.out {
				t.Errorf("version line = %q, want %q", got, tt.out)
			}
			if code := s.wait(); code != tt.code {
				t.Errorf("exit = %d, want %d", code, tt.code)
			}
		})
	}
}

func TestStubScriptedPermissionTurn(t *testing.T) {
	input := map[string]any{"command": "echo placeholder"}
	s := start(t, Script{Steps: []Step{
		Emit(Hook("SessionStart:placeholder")),
		Expect(ExpectUser),
		Emit(Init(sid), Assistant("placeholder text"), AssistantToolUse("toolu_P1", "Bash", input),
			Ask("req-0001", "Bash", "toolu_P1", input)),
		Expect(ExpectControlResponse),
		Emit(ToolResult("toolu_P1", "placeholder output", false), Result(sid, "done")),
		Expect(ExpectEOF),
	}}, nil)

	if got := typeOf(t, s.line()); got != "system/hook_started" {
		t.Fatalf("first line %q: hook lines must precede any stdin", got)
	}
	s.send(userFrame("hi"))
	var got []string
	for i := 0; i < 4; i++ {
		got = append(got, typeOf(t, s.line()))
	}
	want := []string{"system/init", "assistant", "assistant", "control_request"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("after the first user frame got %v, want %v", got, want)
	}
	s.send(allow)
	if got := typeOf(t, s.line()); got != "user" {
		t.Errorf("tool result type = %q", got)
	}
	if got := typeOf(t, s.line()); got != "result/success" {
		t.Errorf("result type = %q", got)
	}
	_ = s.in.Close()
	if code := s.wait(); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, s.stderr.String())
	}
	lg, err := ReadLog(s.log)
	if err != nil {
		t.Fatal(err)
	}
	if len(lg.Stdin) != 2 || typeOf(t, lg.Stdin[0]) != "user" || typeOf(t, lg.Stdin[1]) != "control_response" {
		t.Errorf("logged stdin = %v", lg.Stdin)
	}
}

func TestStubExpectMismatchExits97FixedStderr(t *testing.T) {
	s := start(t, Script{Steps: []Step{Expect(ExpectUser)}}, nil)
	s.send(`{"type":"control_response","note":"leak-me-please"}`)
	if code := s.wait(); code != 97 {
		t.Fatalf("exit = %d, want 97", code)
	}
	if got := s.stderr.String(); got != "ccstub: unexpected input\n" {
		t.Errorf("stderr = %q, want the fixed text only", got)
	}
}

func TestStubMalformedLine(t *testing.T) {
	s := start(t, Script{Steps: []Step{Emit(Assistant("a"), Malformed(), Result(sid, "b")), Exit(0)}}, nil)
	first, bad, last := s.line(), s.line(), s.line()
	if !json.Valid([]byte(first)) || !json.Valid([]byte(last)) {
		t.Error("the neighbors of the malformed line must stay valid")
	}
	if json.Valid([]byte(bad)) {
		t.Errorf("Malformed() is valid JSON: %q", bad)
	}
	if code := s.wait(); code != 0 {
		t.Errorf("exit %d", code)
	}
}

func TestStubExitCode(t *testing.T) {
	for _, code := range []int{0, 3, 42} {
		s := start(t, Script{Steps: []Step{Emit(Assistant("x")), Exit(code)}}, nil)
		s.line()
		if got := s.wait(); got != code {
			t.Errorf("exit = %d, want %d", got, code)
		}
	}
}

func TestStubHang(t *testing.T) {
	s := start(t, Script{Steps: []Step{Emit(Assistant("x")), Hang()}}, nil)
	s.line()
	time.Sleep(300 * time.Millisecond)
	if s.cmd.ProcessState != nil {
		t.Fatal("a hanging stub exited")
	}
	s.send(userFrame("still read"))
	for i := 0; i < 250; i++ {
		if lg, _ := ReadLog(s.log); len(lg.Stdin) == 1 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("a hanging stub must keep reading and logging stdin")
}

func TestStubBlockStdin(t *testing.T) {
	s := start(t, Script{Steps: []Step{Emit(Assistant("x")), BlockStdin()}}, nil)
	s.line()
	wrote := make(chan struct{})
	go func() { // far more than any pipe buffer: a stub that reads would drain it
		_, _ = s.in.Write(bytes.Repeat([]byte("x"), 8<<20))
		close(wrote)
	}()
	select {
	case <-wrote:
		t.Fatal("the write completed: the stub is still reading stdin")
	case <-time.After(500 * time.Millisecond):
	}
	_ = s.cmd.Process.Kill() // the pending write then fails and its goroutine ends
}

func TestStubSpawnChild(t *testing.T) {
	s := start(t, Script{Steps: []Step{SpawnChild(), Hang()}}, nil)
	var m struct {
		PID int `json:"pid"`
	}
	l := s.line()
	if typeOf(t, l) != "system/ccstub_child" {
		t.Fatalf("first line %q", l)
	}
	if err := json.Unmarshal([]byte(l), &m); err != nil || m.PID <= 0 || m.PID == s.cmd.Process.Pid {
		t.Fatalf("child pid = %d (%v), stub pid %d", m.PID, err, s.cmd.Process.Pid)
	}
	p, err := os.FindProcess(m.PID)
	if err != nil {
		t.Fatal(err)
	}
	// The grandchild outlives its parent until somebody kills the tree.
	_ = s.cmd.Process.Kill()
	_, _ = s.cmd.Process.Wait()
	if err := p.Kill(); err != nil {
		t.Fatalf("the grandchild is not alive after its parent died: %v", err)
	}
}

func TestStubQueuedPromptsAndInterrupt(t *testing.T) {
	s := start(t, Script{Steps: []Step{
		Expect(ExpectUser), Expect(ExpectUser),
		Emit(Init(sid), Ask("req-0001", "Bash", "toolu_P1", map[string]any{"command": "ls"})),
		Expect(ExpectInterrupt),
		Emit(InterruptReceipt(RequestIDToken), CancelRequest("req-0001"), Interrupted(sid), Init(sid), Result(sid, "second")),
		Expect(ExpectEOF),
	}}, nil)
	s.send(userFrame("one"))
	s.send(userFrame("two"))
	if got := typeOf(t, s.line()); got != "system/init" {
		t.Fatalf("got %q", got)
	}
	if got := typeOf(t, s.line()); got != "control_request" {
		t.Fatalf("got %q", got)
	}
	s.send(`{"type":"control_request","request_id":"tsk_9","request":{"subtype":"interrupt"}}`)
	receipt := s.line()
	var r struct {
		Response struct {
			Subtype   string `json:"subtype"`
			RequestID string `json:"request_id"`
		} `json:"response"`
	}
	if err := json.Unmarshal([]byte(receipt), &r); err != nil || r.Response.Subtype != "success" || r.Response.RequestID != "tsk_9" {
		t.Fatalf("receipt %q must echo the interrupt's request_id", receipt)
	}
	want := []string{"control_cancel_request", "result/error_during_execution", "system/init", "result/success"}
	for _, w := range want {
		if got := typeOf(t, s.line()); got != w {
			t.Fatalf("got %q, want %q", got, w)
		}
	}
	_ = s.in.Close()
	if code := s.wait(); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, s.stderr.String())
	}
}

func TestStubDelayedEvents(t *testing.T) {
	s := start(t, Script{Steps: []Step{Emit(Assistant("a")), Sleep(250), Emit(Assistant("b")), Exit(0)}}, nil)
	s.line()
	t0 := time.Now()
	s.line()
	if gap := time.Since(t0); gap < 150*time.Millisecond {
		t.Errorf("second event arrived %v after the first, want a delay", gap)
	}
	s.wait()
}

// TestBuildersDecodeWithS1aDecoder pins every builder to the S1a decoder, so
// a stub line cannot drift from what the adapter will parse.
func TestBuildersDecodeWithS1aDecoder(t *testing.T) {
	var sb strings.Builder
	lines := []string{Hook("h"), Init(sid), Assistant("t"), AssistantToolUse("t1", "Bash", nil), Ask("r1", "Bash", "t1", nil),
		ToolResult("t1", "o", true), Result(sid, "r"), ResultErr(sid, "error_max_turns", "x"), Interrupted(sid),
		InterruptReceipt("tsk_1"), CancelRequest("r1")}
	for _, l := range lines {
		sb.WriteString(l + "\n")
	}
	d := claude.NewDecoder(strings.NewReader(sb.String()))
	n := 0
	for _, err := d.Next(); err == nil; _, err = d.Next() {
		n++
	}
	if n != len(lines) || d.Skipped() != 0 || d.Unknown() != 0 {
		t.Errorf("decoded %d of %d builder lines (skipped %d, unknown %d)", n, len(lines), d.Skipped(), d.Unknown())
	}
	m, _ := claude.NewDecoder(strings.NewReader(Ask("r1", "Bash", "t1", nil) + "\n")).Next()
	if c, ok := m.CanUseTool(); !ok || c.BlockedPath == "" || c.DisplayName == "" || c.Description == "" || len(c.PermissionSuggestions) == 0 {
		t.Errorf("Ask lost a live-check field: %+v", c)
	}
}

// The log records the working directory the stub ran in, so a test can check the folder a
// session child was started in.
func TestLogRecordsDir(t *testing.T) {
	dir := t.TempDir()
	data, err := Script{Steps: []Step{Exit(0)}}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	script, logPath := filepath.Join(t.TempDir(), "script.json"), filepath.Join(t.TempDir(), "log.jsonl")
	if err := os.WriteFile(script, data, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0])
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), Env(script, logPath)...)
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	lg, err := ReadLog(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if lg.Dir != dir {
		t.Fatalf("logged dir = %q, want %q", lg.Dir, dir)
	}
}
