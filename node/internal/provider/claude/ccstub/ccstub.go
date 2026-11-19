// Package ccstub is a deterministic stand-in for the Claude Code CLI.
//
// A test binary re-execs itself as the stub: its TestMain calls RunIfHelper,
// and with CCSTUB_ACTIVE=1 the process speaks the stream-json and control
// protocol from a JSON script instead of running tests. No real Claude, no
// network; Windows and Linux. The variables use the CCSTUB_ prefix because
// the adapter strips every TSUKURU_* name from the child environment. Line
// shapes mirror the live-check samples (placeholder text and ids).
package ccstub

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"
)

const (
	EnvActive     = "CCSTUB_ACTIVE"     // "1" makes RunIfHelper take over the process
	EnvScript     = "CCSTUB_SCRIPT"     // path of the JSON script (see Script)
	EnvLog        = "CCSTUB_LOG"        // path of the JSON-lines log: argv, env NAMES, stdin
	EnvGrandchild = "CCSTUB_GRANDCHILD" // marks the process spawned by spawn_child

	// ExitMismatch is the exit code of an input that did not match the
	// script; the stderr text is fixed and never echoes the input.
	ExitMismatch  = 97
	exitBadScript = 96

	// RequestIDToken inside an emitted line is replaced by the request_id
	// of the last frame read by an expect step (a receipt echoes the id of
	// the interrupt the adapter minted).
	RequestIDToken = "${request_id}"

	defaultVersion = "2.1.312 (Claude Code)"
)

// What an expect step waits for.
const (
	ExpectUser            = "user"
	ExpectControlResponse = "control_response"
	ExpectInterrupt       = "interrupt"
	ExpectInitialize      = "initialize"
	ExpectEOF             = "eof"
)

// Script is the stub's program; with --version in argv it only prints Version and exits VersionExit.
type Script struct {
	Version     string `json:"version,omitempty"`
	VersionExit int    `json:"version_exit,omitempty"`
	Steps       []Step `json:"steps,omitempty"`
}

// Step is one instruction; exactly one field is set (use the constructors).
type Step struct {
	Expect     string   `json:"expect,omitempty"`
	Emit       []string `json:"emit,omitempty"`
	SleepMS    int      `json:"sleep_ms,omitempty"`
	Exit       *int     `json:"exit,omitempty"`
	Hang       bool     `json:"hang,omitempty"`
	BlockStdin bool     `json:"block_stdin,omitempty"`
	SpawnChild bool     `json:"spawn_child,omitempty"`
}

// Step constructors.
func Expect(kind string) Step   { return Step{Expect: kind} }     // read one frame, require its kind
func Emit(lines ...string) Step { return Step{Emit: lines} }      // write each line to stdout
func Sleep(ms int) Step         { return Step{SleepMS: ms} }      // pause
func Exit(code int) Step        { return Step{Exit: &code} }      // end the process
func Hang() Step                { return Step{Hang: true} }       // alive and silent, still reads and logs stdin
func BlockStdin() Step          { return Step{BlockStdin: true} } // alive, never reads stdin again (the pipe fills)

// SpawnChild starts a long-lived grandchild and emits its pid as
// {"type":"system","subtype":"ccstub_child","pid":N}.
func SpawnChild() Step { return Step{SpawnChild: true} }

// Encode returns the script as the JSON the stub reads from EnvScript.
func (s Script) Encode() ([]byte, error) { return json.Marshal(s) }

// Env returns the variables that activate the stub in a child process.
func Env(script, log string) []string {
	return []string{EnvActive + "=1", EnvScript + "=" + script, EnvLog + "=" + log}
}

// RunIfHelper (first call of TestMain) returns unless CCSTUB_ACTIVE=1, else runs the stub and exits.
func RunIfHelper() {
	if os.Getenv(EnvActive) != "1" {
		return
	}
	if os.Getenv(EnvGrandchild) == "1" {
		time.Sleep(2 * time.Minute) // safety net; tests kill it long before
		os.Exit(0)
	}
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	var sc Script
	raw, err := os.ReadFile(os.Getenv(EnvScript))
	if err == nil {
		err = json.Unmarshal(raw, &sc)
	}
	if err != nil {
		_, _ = io.WriteString(stderr, "ccstub: bad script\n")
		return exitBadScript
	}
	lg := logger(os.Getenv(EnvLog))
	lg(logEntry{K: "argv", Args: args})
	lg(logEntry{K: "env", Names: envNames()})
	if wd, err := os.Getwd(); err == nil {
		lg(logEntry{K: "dir", Line: wd})
	}

	for _, a := range args {
		if a == "--version" {
			v := sc.Version
			if v == "" {
				v = defaultVersion
			}
			_, _ = io.WriteString(stdout, v+"\n")
			return sc.VersionExit
		}
	}

	in := bufio.NewReader(stdin)
	lastReq := ""
	for _, st := range sc.Steps {
		switch {
		case st.Expect != "":
			line, eof := readLine(in)
			if st.Expect == ExpectEOF {
				if !eof {
					lg(logEntry{K: "stdin", Line: line})
					return mismatch(stderr)
				}
				continue
			}
			if eof {
				return mismatch(stderr)
			}
			lg(logEntry{K: "stdin", Line: line})
			req, ok := matches(st.Expect, line)
			if !ok {
				return mismatch(stderr)
			}
			lastReq = req
		case st.Emit != nil:
			for _, l := range st.Emit {
				_, _ = io.WriteString(stdout, strings.ReplaceAll(l, RequestIDToken, lastReq)+"\n")
			}
		case st.SleepMS > 0:
			time.Sleep(time.Duration(st.SleepMS) * time.Millisecond)
		case st.Exit != nil:
			return *st.Exit
		case st.Hang:
			for {
				line, eof := readLine(in)
				if eof {
					block()
				}
				lg(logEntry{K: "stdin", Line: line})
			}
		case st.BlockStdin:
			block()
		case st.SpawnChild:
			pid := spawnGrandchild()
			_, _ = io.WriteString(stdout, line(map[string]any{"type": "system", "subtype": "ccstub_child", "pid": pid})+"\n")
		}
	}
	return 0
}

// block parks the process for good. A bare `select {}` would trip Go's
// all-goroutines-asleep detector and exit 2, which is not a hang.
func block() {
	for {
		time.Sleep(time.Hour)
	}
}

func mismatch(stderr io.Writer) int {
	_, _ = io.WriteString(stderr, "ccstub: unexpected input\n")
	return ExitMismatch
}

// readLine returns the next non-blank stdin line; eof when none is left.
func readLine(in *bufio.Reader) (string, bool) {
	for {
		l, err := in.ReadString('\n')
		l = strings.TrimRight(l, "\r\n")
		if l != "" {
			return l, false
		}
		if err != nil {
			return "", true
		}
	}
}

// matches reports whether a frame is of the expected kind; it returns the request_id.
func matches(kind, l string) (string, bool) {
	var m struct {
		Type      string `json:"type"`
		RequestID string `json:"request_id"`
		Request   struct {
			Subtype string `json:"subtype"`
		} `json:"request"`
	}
	if json.Unmarshal([]byte(l), &m) != nil {
		return "", false
	}
	switch kind {
	case ExpectUser, ExpectControlResponse:
		return m.RequestID, m.Type == kind
	case ExpectInterrupt, ExpectInitialize:
		return m.RequestID, m.Type == "control_request" && m.Request.Subtype == kind
	}
	return "", false
}

func spawnGrandchild() int {
	exe, err := os.Executable()
	if err != nil {
		return 0
	}
	cmd := exec.Command(exe)
	cmd.Env = append(os.Environ(), EnvGrandchild+"=1")
	if cmd.Start() != nil {
		return 0
	}
	pid := cmd.Process.Pid
	_ = cmd.Process.Release()
	return pid
}

type logEntry struct {
	K     string   `json:"k"`
	Args  []string `json:"args,omitempty"`
	Names []string `json:"names,omitempty"`
	Line  string   `json:"line,omitempty"`
}

// Log is what the stub recorded. Environment VALUES are never recorded.
type Log struct {
	Args     []string
	EnvNames []string
	Stdin    []string
	Dir      string // the working directory the stub ran in
}

func logger(path string) func(logEntry) {
	if path == "" {
		return func(logEntry) {}
	}
	return func(e logEntry) {
		b, _ := json.Marshal(e)
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			return
		}
		defer f.Close()
		_, _ = f.Write(append(b, '\n'))
	}
}

func envNames() []string {
	var names []string
	for _, kv := range os.Environ() {
		if i := strings.IndexByte(kv, '='); i > 0 { // skip Windows "=C:" entries
			names = append(names, kv[:i])
		}
	}
	sort.Strings(names)
	return names
}

// ReadLog parses the file written through EnvLog (a half-written line is skipped).
func ReadLog(path string) (Log, error) {
	var lg Log
	raw, err := os.ReadFile(path)
	if err != nil {
		return lg, err
	}
	for _, l := range strings.Split(string(raw), "\n") {
		var e logEntry
		if json.Unmarshal([]byte(l), &e) != nil {
			continue
		}
		switch e.K {
		case "argv":
			lg.Args = e.Args
		case "env":
			lg.EnvNames = e.Names
		case "stdin":
			lg.Stdin = append(lg.Stdin, e.Line)
		case "dir":
			lg.Dir = e.Line
		}
	}
	return lg, nil
}

// Line builders: shapes per the live check (LC2).
func line(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

type obj = map[string]any

// Hook is a SessionStart hook line; real hooks print before any stdin.
func Hook(name string) string {
	return line(obj{"type": "system", "subtype": "hook_started", "hook_id": "hook-0001", "hook_name": name,
		"hook_event": "SessionStart", "session_id": "", "uuid": "uuid-stub"})
}

// Init is system/init: emitted after the first user frame and per turn.
func Init(sessionID string) string {
	return line(obj{"type": "system", "subtype": "init", "session_id": sessionID, "cwd": "/placeholder/project",
		"tools": []string{"Bash", "Read", "Edit"}, "mcp_servers": []string{}, "model": "placeholder-model",
		"permissionMode": "default", "claude_code_version": "2.1.312",
		"capabilities": []string{"placeholder_capability_a"}, "uuid": "uuid-stub"})
}

// Assistant is an assistant message with one text block.
func Assistant(text string) string {
	return line(obj{"type": "assistant", "message": obj{"id": "msg_STUB", "role": "assistant",
		"content": []obj{{"type": "text", "text": text}}}, "parent_tool_use_id": nil, "uuid": "uuid-stub"})
}

// AssistantToolUse is an assistant message with one tool_use block.
func AssistantToolUse(toolUseID, name string, input map[string]any) string {
	return line(obj{"type": "assistant", "message": obj{"id": "msg_STUB", "role": "assistant",
		"content": []obj{{"type": "tool_use", "id": toolUseID, "name": name, "input": input}}},
		"parent_tool_use_id": nil, "uuid": "uuid-stub"})
}

// Ask is a can_use_tool control_request. It carries no decision_reason.
func Ask(requestID, tool, toolUseID string, input map[string]any) string {
	return line(obj{"type": "control_request", "request_id": requestID, "request": obj{
		"subtype": "can_use_tool", "tool_name": tool, "input": input, "tool_use_id": toolUseID,
		"permission_suggestions": []obj{{"type": "addRules", "behavior": "allow", "destination": "localSettings",
			"rules": []obj{{"toolName": tool, "ruleContent": "placeholder"}}}},
		"blocked_path": "/placeholder/path", "description": "placeholder description", "display_name": tool}})
}

// ToolResult is the user message that carries a tool_result.
func ToolResult(toolUseID, text string, isError bool) string {
	return line(obj{"type": "user", "message": obj{"role": "user", "content": []obj{{
		"type": "tool_result", "tool_use_id": toolUseID, "content": text, "is_error": isError}}},
		"parent_tool_use_id": nil, "uuid": "uuid-stub"})
}

// Result is a successful result.
func Result(sessionID, text string) string {
	return line(obj{"type": "result", "subtype": "success", "is_error": false, "duration_ms": 1, "num_turns": 1,
		"result": text, "stop_reason": "end_turn", "terminal_reason": "completed", "session_id": sessionID,
		"uuid": "uuid-stub"})
}

// ResultErr is a result with is_error true (an API error is subtype
// "success" with terminal_reason "api_error").
func ResultErr(sessionID, subtype, terminalReason string) string {
	return line(obj{"type": "result", "subtype": subtype, "is_error": true, "duration_ms": 1, "num_turns": 1,
		"stop_reason": nil, "terminal_reason": terminalReason, "errors": []string{"placeholder error"},
		"session_id": sessionID, "uuid": "uuid-stub"})
}

// Interrupted is the result that ends a turn the CLI was interrupted in.
func Interrupted(sessionID string) string {
	return ResultErr(sessionID, "error_during_execution", "aborted_streaming")
}

// InterruptReceipt is the control_response to an interrupt request.
func InterruptReceipt(requestID string) string {
	return line(obj{"type": "control_response", "response": obj{"subtype": "success", "request_id": requestID,
		"response": obj{"still_queued": []string{}}}})
}

// CancelRequest is the control_cancel_request the CLI emits for a pending ask.
func CancelRequest(requestID string) string {
	return line(obj{"type": "control_cancel_request", "request_id": requestID})
}

// Malformed is a truncated JSON line.
func Malformed() string { return `{"type":"assistant","message":{"role":"assis` }
