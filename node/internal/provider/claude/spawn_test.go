package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/claude/ccstub"
)

const sidA = "11111111-2222-4333-8444-555555555555"

// spawnStub starts a stdioSession whose child is the ccstub running sc.
func spawnStub(t *testing.T, sc ccstub.Script) (*stdioSession, string) {
	t.Helper()
	requireTreeOwnership(t)
	bin, logPath := stubBin(t, sc)
	s, err := newStdioSession(spawnConfig{Bin: bin, Dir: t.TempDir(), SessionID: sidA})
	if err != nil {
		t.Fatalf("newStdioSession: %v", err)
	}
	t.Cleanup(s.kill)
	return s, logPath
}

// waitExit waits for the child to end without a fixed sleep.
func waitExit(t *testing.T, s *stdioSession) int {
	t.Helper()
	got := make(chan int, 1)
	go func() { got <- s.wait() }()
	select {
	case c := <-got:
		return c
	case <-time.After(30 * time.Second):
		t.Fatal("the child did not end")
		return 0
	}
}

func readLog(t *testing.T, path string) ccstub.Log {
	t.Helper()
	lg, err := ccstub.ReadLog(path)
	if err != nil {
		t.Fatalf("ReadLog: %v", err)
	}
	return lg
}

var wantArgv = func(mode string) []string {
	return []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
		"--resume", sidA, "--permission-mode", mode, "--permission-prompt-tool", "stdio"}
}

func TestArgvGolden(t *testing.T) {
	got, err := buildArgv(sidA, "")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, wantArgv("default")) {
		t.Fatalf("argv = %q\nwant   %q", got, wantArgv("default"))
	}
	t.Run("the spawned child receives exactly that argv", func(t *testing.T) {
		s, logPath := spawnStub(t, ccstub.Script{Steps: []ccstub.Step{ccstub.Exit(0)}})
		waitExit(t, s)
		if lg := readLog(t, logPath); !reflect.DeepEqual(lg.Args, wantArgv("default")) {
			t.Fatalf("child argv = %q, want %q", lg.Args, wantArgv("default"))
		}
	})
}

// A new session has the resume argv without --resume and its id; an empty id is refused for
// a resume, so only an explicit new spawn can start without one.
func TestArgvNewSession(t *testing.T) {
	got, err := buildNewArgv("acceptEdits")
	want := []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
		"--permission-mode", "acceptEdits", "--permission-prompt-tool", "stdio"}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("argv = %q, %v\nwant   %q", got, err, want)
	}
	if _, err := buildNewArgv("bypassPermissions"); !errors.Is(err, errMode) {
		t.Fatalf("bypass mode: %v, want errMode", err)
	}
	if _, err := buildArgv("", ""); !errors.Is(err, provider.ErrSessionNotFound) {
		t.Fatalf("empty resume id: %v, want ErrSessionNotFound", err)
	}
	if _, err := newStdioSession(spawnConfig{Bin: "x", Dir: t.TempDir()}); !errors.Is(err, provider.ErrSessionNotFound) {
		t.Fatalf("a spawn without an id that is not New: %v, want ErrSessionNotFound", err)
	}
}

func TestArgvNeverBareNeverBypass(t *testing.T) {
	forbidden := []string{"--bare", "dangerously-skip", "bypassPermissions", "--allowedTools", "--continue", "--fork-session", "--mcp-config"}
	for _, mode := range []string{"", "default", "acceptEdits"} {
		argv, err := buildArgv(sidA, mode)
		if err != nil {
			t.Fatalf("mode %q: %v", mode, err)
		}
		for _, a := range argv {
			for _, f := range forbidden {
				if strings.Contains(a, f) {
					t.Errorf("mode %q: argv carries %q", mode, a)
				}
			}
		}
	}
	for _, mode := range []string{"bypassPermissions", "plan", "auto", "dontAsk", "garbage", "default --bare", "acceptedits"} {
		if argv, err := buildArgv(sidA, mode); err == nil {
			t.Errorf("mode %q accepted: %q", mode, argv)
		}
	}
}

func TestPromptAbsentFromArgv(t *testing.T) {
	const prompt = "secret plan text"
	s, logPath := spawnStub(t, ccstub.Script{Steps: []ccstub.Step{ccstub.Expect(ccstub.ExpectUser), ccstub.Exit(0)}})
	if err := s.sendUser(context.Background(), prompt); err != nil {
		t.Fatal(err)
	}
	if code := waitExit(t, s); code != 0 {
		t.Fatalf("exit code %d, want 0", code)
	}
	lg := readLog(t, logPath)
	for _, a := range lg.Args {
		if strings.Contains(a, "secret") || strings.Contains(a, "plan") {
			t.Errorf("the prompt reached argv: %q", a)
		}
	}
	if len(lg.Stdin) != 1 || !strings.Contains(lg.Stdin[0], prompt) {
		t.Fatalf("the prompt must travel on stdin; stdin = %q", lg.Stdin)
	}
}

func TestArgvRefusesNonUUIDSession(t *testing.T) {
	bin, logPath := stubBin(t, ccstub.Script{})
	for _, sid := range []string{"", "--dangerously-skip-permissions", "--bare", "../x", sidA + " --bare", "1111", "zzzzzzzz-2222-4333-8444-555555555555", sidA + "\n"} {
		if _, err := buildArgv(sid, ""); !errors.Is(err, provider.ErrSessionNotFound) {
			t.Errorf("buildArgv(%q) err = %v, want ErrSessionNotFound", sid, err)
		}
		s, err := newStdioSession(spawnConfig{Bin: bin, Dir: t.TempDir(), SessionID: sid})
		if !errors.Is(err, provider.ErrSessionNotFound) || s != nil {
			t.Errorf("newStdioSession(%q) = %v, %v; want ErrSessionNotFound and no session", sid, s, err)
		}
	}
	if _, err := os.Stat(logPath); err == nil {
		t.Fatal("a process was spawned for a refused session id")
	}
}

func TestPermissionModeFlagDefaultAndAcceptEdits(t *testing.T) {
	for mode, want := range map[string]string{"": "default", "default": "default", "acceptEdits": "acceptEdits"} {
		argv, err := buildArgv(sidA, mode)
		if err != nil {
			t.Fatal(err)
		}
		i := indexOf(argv, "--permission-mode")
		if i < 0 || argv[i+1] != want {
			t.Errorf("mode %q: argv = %q, want --permission-mode %s", mode, argv, want)
		}
		if j := indexOf(argv, "--permission-prompt-tool"); j < 0 || argv[j+1] != "stdio" {
			t.Errorf("mode %q: no --permission-prompt-tool stdio in %q", mode, argv)
		}
	}
}

func indexOf(s []string, v string) int {
	for i, x := range s {
		if x == v {
			return i
		}
	}
	return -1
}

func TestNoInitializeFrameSent(t *testing.T) {
	s, logPath := spawnStub(t, ccstub.Script{Steps: []ccstub.Step{
		ccstub.Expect(ccstub.ExpectUser),
		ccstub.Emit(ccstub.Init(sidA), ccstub.Result(sidA, "ok")),
		ccstub.Expect(ccstub.ExpectEOF),
	}})
	if err := s.sendUser(context.Background(), "hello"); err != nil {
		t.Fatal(err)
	}
	s.closeInput()
	if code := waitExit(t, s); code != 0 {
		t.Fatalf("exit code %d: the stub saw a frame other than one user frame", code)
	}
	lg := readLog(t, logPath)
	if len(lg.Stdin) != 1 {
		t.Fatalf("stdin has %d frames, want exactly the user frame: %q", len(lg.Stdin), lg.Stdin)
	}
	if strings.Contains(lg.Stdin[0], "initialize") {
		t.Fatalf("an initialize frame was sent: %s", lg.Stdin[0])
	}
}

func TestUserFrameShape(t *testing.T) {
	s, logPath := spawnStub(t, ccstub.Script{Steps: []ccstub.Step{ccstub.Expect(ccstub.ExpectUser), ccstub.Exit(0)}})
	if err := s.sendUser(context.Background(), "line one\n\"quoted\" 日本"); err != nil {
		t.Fatal(err)
	}
	waitExit(t, s)
	lg := readLog(t, logPath)
	var f struct {
		Type    string `json:"type"`
		Session string `json:"session_id"`
		Message struct {
			Role    string `json:"role"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"message"`
	}
	if len(lg.Stdin) != 1 || json.Unmarshal([]byte(lg.Stdin[0]), &f) != nil {
		t.Fatalf("stdin = %q", lg.Stdin)
	}
	var keys map[string]json.RawMessage
	_ = json.Unmarshal([]byte(lg.Stdin[0]), &keys)
	if string(keys["parent_tool_use_id"]) != "null" || len(keys) != 4 {
		t.Errorf("frame keys = %v, want type, session_id, message, parent_tool_use_id:null", keys)
	}
	if f.Type != "user" || f.Session != sidA || f.Message.Role != "user" ||
		len(f.Message.Content) != 1 || f.Message.Content[0].Type != "text" ||
		f.Message.Content[0].Text != "line one\n\"quoted\" 日本" {
		t.Errorf("frame = %+v", f)
	}
}

func TestChildEnvStripsTsukuruPrefix(t *testing.T) {
	in := []string{"TSUKURU_TOKEN=" + envSecret, "tsukuru_lower=" + envSecret, "Tsukuru_Mixed=x", "TSUKURUX=keep", "PATH=/bin", "=C:=C:\\x"}
	got := childEnv(in)
	want := []string{"TSUKURUX=keep", "PATH=/bin", "=C:=C:\\x"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("childEnv = %q, want %q", got, want)
	}
	t.Run("the stub sees no TSUKURU name", func(t *testing.T) {
		t.Setenv("TSUKURU_TOKEN", envSecret)
		t.Setenv("TSUKURU_OPENCODE_PASSWORD", envSecret)
		s, logPath := spawnStub(t, ccstub.Script{Steps: []ccstub.Step{ccstub.Exit(0)}})
		waitExit(t, s)
		for _, n := range readLog(t, logPath).EnvNames {
			if strings.HasPrefix(strings.ToUpper(n), "TSUKURU_") {
				t.Errorf("the child inherited %s", n)
			}
		}
	})
}

var hostSessionNames = []string{"CLAUDECODE", "CLAUDE_PID", "CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_HOST_SESSION_ID",
	"CLAUDE_CODE_CHILD_SESSION", "CLAUDE_CODE_ENTRYPOINT", "CLAUDE_CODE_SESSION_ATTENDED",
	"CLAUDE_CODE_MESSAGING_SOCKET", "CLAUDE_CODE_MESSAGING_TOKEN"}

func TestChildEnvDropsHostSessionVars(t *testing.T) {
	var in []string
	for _, n := range hostSessionNames {
		in = append(in, n+"=v", strings.ToLower(n)+"=v")
	}
	passes := []string{"CLAUDE_CONFIG_DIR=/c", "ANTHROPIC_API_KEY=k", "CLAUDE_CODE_USE_BEDROCK=1", "PATH=/bin", "HOME=/h"}
	got := childEnv(append(in, passes...))
	if !reflect.DeepEqual(got, passes) {
		t.Fatalf("childEnv = %q, want only %q", got, passes)
	}
	t.Run("the stub sees none of them", func(t *testing.T) {
		for _, n := range hostSessionNames {
			t.Setenv(n, envSecret)
		}
		t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
		s, logPath := spawnStub(t, ccstub.Script{Steps: []ccstub.Step{ccstub.Exit(0)}})
		waitExit(t, s)
		names := readLog(t, logPath).EnvNames
		for _, n := range names {
			for _, h := range hostSessionNames {
				if strings.EqualFold(n, h) {
					t.Errorf("the child inherited host-session variable %s", n)
				}
			}
		}
		if indexOf(names, "CLAUDE_CONFIG_DIR") < 0 {
			t.Errorf("CLAUDE_CONFIG_DIR must pass: %v", names)
		}
	})
}

// The user settings that pass even inside a Claude host.
var nestedKeeps = []string{"CLAUDE_CODE_USE_BEDROCK=1", "claude_code_use_vertex=1", "CLAUDE_CODE_USE_FOUNDRY=1",
	"CLAUDE_CODE_SKIP_BEDROCK_AUTH=1", "Claude_Code_Skip_Vertex_Auth=1", "CLAUDE_CODE_MAX_OUTPUT_TOKENS=8000",
	"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "claude_code_disable_terminal_title=1",
	"CLAUDE_CODE_OAUTH_TOKEN=t", "ANTHROPIC_API_KEY=k", "ANTHROPIC_BASE_URL=u", "anthropic_model=m", "CLAUDE_CONFIG_DIR=/c", "PATH=/bin"}

// Host settings a Claude desktop host was seen passing (names only), plus the
// extra names of the nested rule.
var nestedDrops = []string{"CLAUDE_CODE_OAUTH_SCOPES=v", "CLAUDE_CODE_SDK_HAS_HOST_AUTH_REFRESH=v",
	"CLAUDE_CODE_ACCOUNT_UUID=v", "claude_code_user_email=v", "CLAUDE_CODE_EXECPATH=v", "CLAUDE_CODE_SIMPLE=v",
	"CLAUDE_CODE_FUTURE_HOST_NAME=v", "CLAUDE_CODE_SKIP_AUTH=v", "CLAUDE_AGENT_SDK_VERSION=v",
	"claude_agent_sdk_mcp_no_prefix=v", "CLAUDE_PID=v", "AI_AGENT=v", "Claude_Effort=v"}

func TestChildEnvNestedDropsHostSettingsKeepsUserSettings(t *testing.T) {
	in := append(append([]string{"ClaudeCode=1"}, nestedDrops...), nestedKeeps...)
	if got := childEnv(in); !reflect.DeepEqual(got, nestedKeeps) {
		t.Fatalf("nested childEnv = %q\nwant %q", got, nestedKeeps)
	}
	t.Run("the stub sees none of them", func(t *testing.T) {
		t.Setenv("CLAUDECODE", "1")
		t.Setenv("CLAUDE_CODE_FUTURE_HOST_NAME", envSecret)
		t.Setenv("CLAUDE_AGENT_SDK_VERSION", envSecret)
		t.Setenv("CLAUDE_CODE_USE_BEDROCK", "1")
		s, logPath := spawnStub(t, ccstub.Script{Steps: []ccstub.Step{ccstub.Exit(0)}})
		waitExit(t, s)
		names := readLog(t, logPath).EnvNames
		for _, n := range names {
			if u := strings.ToUpper(n); u == "CLAUDE_CODE_FUTURE_HOST_NAME" || u == "CLAUDE_AGENT_SDK_VERSION" {
				t.Errorf("the child inherited host setting %s", n)
			}
		}
		if indexOf(names, "CLAUDE_CODE_USE_BEDROCK") < 0 {
			t.Errorf("CLAUDE_CODE_USE_BEDROCK must pass: %v", names)
		}
	})
}

func TestChildEnvNotNestedLeavesClaudeSettingsAlone(t *testing.T) {
	// Without CLAUDECODE the Node runs from a terminal: only the TSUKURU_* names and
	// the fixed host-session list (CLAUDE_PID among them) are dropped.
	in := append(append([]string(nil), nestedDrops...), nestedKeeps...)
	var want []string
	for _, kv := range in {
		if !strings.EqualFold(kv, "CLAUDE_PID=v") {
			want = append(want, kv)
		}
	}
	if got := childEnv(in); !reflect.DeepEqual(got, want) {
		t.Fatalf("childEnv = %q\nwant %q", got, want)
	}
}

// TestStubActivatesThroughChildEnvFilter (n1): the stub's CCSTUB_* names are not TSUKURU_* and survive.
func TestStubActivatesThroughChildEnvFilter(t *testing.T) {
	s, logPath := spawnStub(t, ccstub.Script{Steps: []ccstub.Step{ccstub.Expect(ccstub.ExpectUser), ccstub.Exit(0)}})
	if err := s.sendUser(context.Background(), "hi"); err != nil {
		t.Fatal(err)
	}
	if code := waitExit(t, s); code != 0 {
		t.Fatalf("exit code %d: the stub did not run its script", code)
	}
	names := readLog(t, logPath).EnvNames
	for _, n := range []string{ccstub.EnvActive, ccstub.EnvScript, ccstub.EnvLog} {
		if indexOf(names, n) < 0 {
			t.Errorf("%s did not reach the child: %v", n, names)
		}
	}
	if len(childEnv([]string{ccstub.EnvActive + "=1", ccstub.EnvScript + "=s", ccstub.EnvLog + "=l"})) != 3 {
		t.Error("childEnv drops a CCSTUB_* name")
	}
}

func TestChildEnvNamesAndValuesNeverLogged(t *testing.T) {
	var logBuf bytes.Buffer
	oldLog, oldSlog := log.Writer(), slog.Default()
	log.SetOutput(&logBuf)
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, nil)))
	t.Cleanup(func() { log.SetOutput(oldLog); slog.SetDefault(oldSlog) })

	t.Setenv("ANTHROPIC_API_KEY", envSecret)
	t.Setenv("TSUKURU_TOKEN", envSecret)
	t.Setenv("CLAUDE_CODE_SESSION_ID", envSecret)
	t.Setenv("CLAUDECODE", "1") // nested: the prefix rule runs too
	t.Setenv("CLAUDE_CODE_FUTURE_HOST_NAME", envSecret)
	var errTexts []string

	// A child that fails to start, one that exits non-zero, one whose write times out.
	_, err := newStdioSession(spawnConfig{Bin: filepath.Join(t.TempDir(), "no-such-claude"), Dir: t.TempDir(), SessionID: sidA})
	errTexts = append(errTexts, errString(err))
	s, _ := spawnStub(t, ccstub.Script{Steps: []ccstub.Step{ccstub.Exit(7)}})
	waitExit(t, s)
	errTexts = append(errTexts, errString(s.sendUser(context.Background(), "p")))

	all := logBuf.String() + strings.Join(errTexts, "\n")
	for _, leak := range []string{envSecret, "ANTHROPIC_API_KEY", "TSUKURU_TOKEN", "CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_FUTURE_HOST_NAME", "no-such-claude"} {
		if strings.Contains(all, leak) {
			t.Errorf("%q leaked into a log line or error: %q", leak, all)
		}
	}
	if err == nil {
		t.Fatal("a missing binary must fail to start")
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func TestSpawnFailureFixedText(t *testing.T) {
	_, err := newStdioSession(spawnConfig{Bin: filepath.Join(t.TempDir(), "no-such-claude"), Dir: t.TempDir(), SessionID: sidA})
	if err == nil || err.Error() != "cannot start the Claude process" {
		t.Fatalf("err = %v, want the fixed start text", err)
	}
}

func TestStderrDrainedNeverInErrors(t *testing.T) {
	// The stub writes "ccstub: unexpected input" to stderr and exits 97 when a
	// frame does not match its script.
	s, _ := spawnStub(t, ccstub.Script{Steps: []ccstub.Step{ccstub.Expect(ccstub.ExpectInterrupt)}})
	sendErr := s.sendUser(context.Background(), "p")
	if code := s.wait(); code != ccstub.ExitMismatch {
		t.Fatalf("exit code %d, want %d", code, ccstub.ExitMismatch)
	}
	if sendErr != nil && (strings.Contains(sendErr.Error(), "ccstub") || strings.Contains(sendErr.Error(), "unexpected")) {
		t.Errorf("stderr text reached an error: %v", sendErr)
	}
	if later := s.sendUser(context.Background(), "p2"); later == nil || strings.Contains(later.Error(), "ccstub") {
		t.Errorf("send after the exit: err = %v, want a fixed error", later)
	}
	for m := range s.recv() { // stdout stays decodable and closes; stderr is not on it
		_ = m
	}
}

func TestSessionDirGoneFixedError(t *testing.T) {
	bin, logPath := stubBin(t, ccstub.Script{})
	gone := filepath.Join(t.TempDir(), "secret-project-dir")
	s, err := newStdioSession(spawnConfig{Bin: bin, Dir: gone, SessionID: sidA})
	if s != nil || err == nil || err.Error() != "session directory is gone" {
		t.Fatalf("got %v, %v; want the fixed text", s, err)
	}
	if strings.Contains(err.Error(), "secret-project-dir") {
		t.Error("the directory path is echoed")
	}
	if _, statErr := os.Stat(logPath); statErr == nil {
		t.Error("a process was spawned although the directory is gone")
	}
	file := filepath.Join(t.TempDir(), "afile")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := newStdioSession(spawnConfig{Bin: bin, Dir: file, SessionID: sidA}); err == nil || err.Error() != "session directory is gone" {
		t.Errorf("a file as directory: err = %v, want the fixed text", err)
	}
}

func TestRecvDecodesStubOutput(t *testing.T) {
	s, _ := spawnStub(t, ccstub.Script{Steps: []ccstub.Step{
		ccstub.Emit(ccstub.Hook("h"), ccstub.Malformed()),
		ccstub.Expect(ccstub.ExpectUser),
		ccstub.Emit(ccstub.Init(sidA), ccstub.Result(sidA, "done")),
	}})
	if err := s.sendUser(context.Background(), "go"); err != nil {
		t.Fatal(err)
	}
	var kinds []Kind
	for m := range s.recv() {
		kinds = append(kinds, m.Kind)
	}
	if want := []Kind{KindSystem, KindSystemInit, KindResult}; !reflect.DeepEqual(kinds, want) {
		t.Fatalf("kinds = %v, want %v", kinds, want)
	}
	if code := s.wait(); code != 0 {
		t.Fatalf("wait = %d, want 0", code)
	}
}
