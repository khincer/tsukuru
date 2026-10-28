package claude

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const secretLine = "SECRET-TOKEN-do-not-leak"

// sample returns the raw lines of a hand-built live-shaped sample file.
func sample(t *testing.T, name string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "live", name))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		if l != "" {
			out = append(out, l)
		}
	}
	return out
}

// decodeAll drains a decoder built with the given cap (0 = default cap).
func decodeAll(t *testing.T, r io.Reader, max int) ([]Message, *Decoder) {
	t.Helper()
	d := NewDecoder(r)
	if max > 0 {
		d = newDecoder(r, max)
	}
	var out []Message
	for {
		m, err := d.Next()
		if err == io.EOF {
			return out, d
		}
		if err != nil {
			t.Fatalf("Next returned %v, want only io.EOF at the end", err)
		}
		out = append(out, m)
	}
}

func decodeOne(t *testing.T, line string) Message {
	t.Helper()
	msgs, _ := decodeAll(t, strings.NewReader(line+"\n"), 0)
	if len(msgs) != 1 {
		t.Fatalf("decoded %d messages from %q, want 1", len(msgs), line)
	}
	return msgs[0]
}

func TestDecodeTable(t *testing.T) {
	const sid = "00000000-0000-4000-8000-000000000001"
	cases := []struct {
		name  string
		file  string
		line  int // 1-based
		check func(t *testing.T, m Message)
	}{
		{"system init", "turn_permission.jsonl", 3, func(t *testing.T, m Message) {
			if m.Kind != KindSystemInit || m.Type != "system" || m.Subtype != "init" {
				t.Fatalf("kind/type/subtype = %v %q %q", m.Kind, m.Type, m.Subtype)
			}
			if m.SessionID != sid || m.ClaudeCodeVersion != "2.1.312" {
				t.Fatalf("session %q version %q", m.SessionID, m.ClaudeCodeVersion)
			}
			if got := strings.Join(m.Capabilities, ","); got != "placeholder_capability_a,placeholder_capability_b" {
				t.Fatalf("capabilities = %q", got)
			}
		}},
		{"stream_event", "turn_permission.jsonl", 4, func(t *testing.T, m Message) {
			if m.Kind != KindStreamEvent || m.SessionID != sid {
				t.Fatalf("got %v session %q", m.Kind, m.SessionID)
			}
		}},
		{"assistant", "turn_permission.jsonl", 5, func(t *testing.T, m Message) {
			if m.Kind != KindAssistant || m.SessionID != sid {
				t.Fatalf("got %v session %q", m.Kind, m.SessionID)
			}
		}},
		{"control_request can_use_tool", "turn_permission.jsonl", 6, func(t *testing.T, m Message) {
			if m.Kind != KindControlRequest || m.RequestID != "req-0001" {
				t.Fatalf("got %v request_id %q", m.Kind, m.RequestID)
			}
			if m.ControlSubtype() != "can_use_tool" {
				t.Fatalf("control subtype %q", m.ControlSubtype())
			}
			c, ok := m.CanUseTool()
			if !ok {
				t.Fatal("CanUseTool not ok")
			}
			if c.ToolName != "Bash" || c.ToolUseID != "toolu_PLACEHOLDER01" || c.BlockedPath != "/placeholder/path" ||
				c.Description != "placeholder description" || c.DisplayName != "Bash" {
				t.Fatalf("native fields = %+v", c)
			}
			var in struct{ Command string }
			if err := json.Unmarshal(c.Input, &in); err != nil || in.Command != "echo placeholder" {
				t.Fatalf("input = %s (%v)", c.Input, err)
			}
			if !bytes.Contains(c.PermissionSuggestions, []byte("addRules")) {
				t.Fatalf("permission_suggestions = %s", c.PermissionSuggestions)
			}
		}},
		{"user tool_result", "turn_permission.jsonl", 7, func(t *testing.T, m Message) {
			if m.Kind != KindUser || m.SessionID != sid {
				t.Fatalf("got %v session %q", m.Kind, m.SessionID)
			}
		}},
		{"result success", "turn_permission.jsonl", 8, func(t *testing.T, m Message) {
			if m.Kind != KindResult || m.Subtype != "success" || m.IsError || m.Failed() {
				t.Fatalf("got %v %q is_error=%v failed=%v", m.Kind, m.Subtype, m.IsError, m.Failed())
			}
			if m.StopReason != "end_turn" || m.TerminalReason != "completed" || m.NumTurns != 2 || m.Result != "placeholder result" {
				t.Fatalf("stop %q terminal %q turns %d result %q", m.StopReason, m.TerminalReason, m.NumTurns, m.Result)
			}
		}},
		{"control_response success", "interrupt.jsonl", 1, func(t *testing.T, m Message) {
			if m.Kind != KindControlResponse || m.RequestID != "tsk_1" {
				t.Fatalf("got %v request_id %q (taken from response.request_id)", m.Kind, m.RequestID)
			}
			if !bytes.Contains(m.Response, []byte("still_queued")) {
				t.Fatalf("response = %s", m.Response)
			}
		}},
		{"control_cancel_request", "interrupt.jsonl", 2, func(t *testing.T, m Message) {
			if m.Kind != KindControlCancel || m.RequestID != "req-0001" {
				t.Fatalf("got %v request_id %q", m.Kind, m.RequestID)
			}
		}},
		{"result error_during_execution", "interrupt.jsonl", 4, func(t *testing.T, m Message) {
			if m.Kind != KindResult || m.Subtype != "error_during_execution" || !m.IsError || !m.Failed() {
				t.Fatalf("got %v %q is_error=%v failed=%v", m.Kind, m.Subtype, m.IsError, m.Failed())
			}
			if m.TerminalReason != "aborted_streaming" || m.StopReason != "" || m.ErrorCount != 1 {
				t.Fatalf("terminal %q stop %q errors %d", m.TerminalReason, m.StopReason, m.ErrorCount)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.check(t, decodeOne(t, sample(t, tc.file)[tc.line-1]))
		})
	}
}

func TestDecodeWholeSamplesInOrder(t *testing.T) {
	msgs, d := decodeAll(t, strings.NewReader(strings.Join(sample(t, "turn_permission.jsonl"), "\n")+"\n"), 0)
	want := []Kind{KindSystem, KindSystem, KindSystemInit, KindStreamEvent, KindAssistant, KindControlRequest, KindUser, KindResult}
	if len(msgs) != len(want) {
		t.Fatalf("decoded %d messages, want %d", len(msgs), len(want))
	}
	for i, k := range want {
		if msgs[i].Kind != k {
			t.Fatalf("message %d kind %v, want %v", i, msgs[i].Kind, k)
		}
	}
	if d.Skipped() != 0 || d.Unknown() != 0 {
		t.Fatalf("skipped=%d unknown=%d, want 0 0", d.Skipped(), d.Unknown())
	}
}

// LC1: an API error is subtype success with is_error=true; the outcome
// is decided by is_error and terminal_reason, never by subtype alone.
func TestDecodeApiErrorIsSuccessSubtypeWithIsError(t *testing.T) {
	msgs, _ := decodeAll(t, strings.NewReader(strings.Join(sample(t, "api_error.jsonl"), "\n")+"\n"), 0)
	if len(msgs) != 2 || msgs[0].Kind != KindRateLimit || msgs[1].Kind != KindResult {
		t.Fatalf("decoded %+v, want rate_limit_event then result", msgs)
	}
	r := msgs[1]
	if r.Subtype != "success" || !r.IsError || r.TerminalReason != "api_error" {
		t.Fatalf("subtype %q is_error %v terminal %q", r.Subtype, r.IsError, r.TerminalReason)
	}
	if !r.Failed() {
		t.Fatal("a success-subtype result with is_error=true must read as failed")
	}
	// the converse: subtype error_* alone also fails, even if is_error is absent.
	if m := decodeOne(t, `{"type":"result","subtype":"error_max_turns"}`); !m.Failed() {
		t.Fatal("error_max_turns without is_error must read as failed")
	}
	if m := decodeOne(t, `{"type":"result","subtype":"success","is_error":false,"terminal_reason":"completed"}`); m.Failed() {
		t.Fatal("a clean success must not read as failed")
	}
}

// LC1: the extra system subtypes decode as system and are never init.
func TestDecodeSystemSubtypesTolerated(t *testing.T) {
	lines := sample(t, "system_subtypes.jsonl")
	msgs, d := decodeAll(t, strings.NewReader(strings.Join(lines, "\n")+"\n"), 0)
	subs := []string{"hook_started", "hook_response", "hook_progress", "commands_changed", "informational", "thinking_tokens", "task_started", "task_notification"}
	if len(msgs) != len(subs)+1 {
		t.Fatalf("decoded %d messages, want %d", len(msgs), len(subs)+1)
	}
	for i, s := range subs {
		if msgs[i].Kind != KindSystem || msgs[i].Subtype != s {
			t.Fatalf("message %d = %v %q, want KindSystem %q", i, msgs[i].Kind, msgs[i].Subtype, s)
		}
	}
	// init repeats per turn: a second init is a header, decoded like the first.
	if last := msgs[len(subs)]; last.Kind != KindSystemInit {
		t.Fatalf("repeated init kind %v", last.Kind)
	}
	if d.Unknown() != 0 || d.Skipped() != 0 {
		t.Fatalf("unknown=%d skipped=%d, want 0 0", d.Unknown(), d.Skipped())
	}
}

func TestDecodeUnknownTypeIgnored(t *testing.T) {
	in := `{"type":"future_thing","payload":{"a":1}}` + "\n" +
		`{"type":"result","subtype":"success"}` + "\n" +
		`{"no_type_at_all":true}` + "\n" +
		`null` + "\n"
	msgs, d := decodeAll(t, strings.NewReader(in), 0)
	if len(msgs) != 1 || msgs[0].Kind != KindResult {
		t.Fatalf("decoded %+v, want only the result", msgs)
	}
	if d.Unknown() != 3 {
		t.Fatalf("Unknown() = %d, want 3", d.Unknown())
	}
	if d.Skipped() != 0 {
		t.Fatalf("Skipped() = %d, unknown types are not malformed", d.Skipped())
	}
}

func TestDecodeUnknownFieldKeepsKnownFields(t *testing.T) {
	m := decodeOne(t, `{"type":"result","brand_new":{"x":[1,2]},"subtype":"error_max_turns","is_error":true,"future":"y","session_id":"s1","terminal_reason":"completed"}`)
	if m.Kind != KindResult || m.Subtype != "error_max_turns" || !m.IsError || m.SessionID != "s1" || m.TerminalReason != "completed" {
		t.Fatalf("known fields lost: %+v", m)
	}
}

// A field whose type is not the expected one must cost only that field.
func TestDecodeWrongFieldTypesDoNotDropTheMessage(t *testing.T) {
	m := decodeOne(t, `{"type":"result","subtype":"success","is_error":"yes","num_turns":"two","stop_reason":7,"capabilities":"nope","session_id":"s1"}`)
	if m.Kind != KindResult || m.Subtype != "success" || m.SessionID != "s1" {
		t.Fatalf("message dropped or fields lost: %+v", m)
	}
	if m.IsError || m.NumTurns != 0 || m.StopReason != "" || m.Capabilities != nil {
		t.Fatalf("mistyped fields must read as zero: %+v", m)
	}
}

func TestDecodeRequestIDNumberAndString(t *testing.T) {
	if m := decodeOne(t, `{"type":"control_cancel_request","request_id":"abc"}`); m.RequestID != "abc" {
		t.Fatalf("string request_id = %q", m.RequestID)
	}
	if m := decodeOne(t, `{"type":"control_cancel_request","request_id":42}`); m.RequestID != "42" {
		t.Fatalf("numeric request_id = %q", m.RequestID)
	}
}

func TestDecodeControlRequestOtherSubtypeIsNotCanUseTool(t *testing.T) {
	m := decodeOne(t, `{"type":"control_request","request_id":"r1","request":{"subtype":"hook_callback"}}`)
	if m.Kind != KindControlRequest || m.ControlSubtype() != "hook_callback" {
		t.Fatalf("got %v %q", m.Kind, m.ControlSubtype())
	}
	if _, ok := m.CanUseTool(); ok {
		t.Fatal("CanUseTool must be false for another subtype")
	}
	m = decodeOne(t, `{"type":"control_request","request_id":"r2"}`)
	if m.ControlSubtype() != "" {
		t.Fatalf("missing request must give empty subtype, got %q", m.ControlSubtype())
	}
}

func TestDecodeBlankLinesAndCRLFTolerated(t *testing.T) {
	in := "\n\r\n" +
		`{"type":"system","subtype":"init","session_id":"s1"}` + "\r\n" +
		"   \t \n" +
		`{"type":"result","subtype":"success"}` + "\r\n" +
		"\n"
	msgs, d := decodeAll(t, strings.NewReader(in), 0)
	if len(msgs) != 2 || msgs[0].Kind != KindSystemInit || msgs[1].Kind != KindResult {
		t.Fatalf("decoded %+v", msgs)
	}
	if msgs[0].SessionID != "s1" {
		t.Fatalf("session %q", msgs[0].SessionID)
	}
	if d.Skipped() != 0 {
		t.Fatalf("blank lines are not malformed; Skipped() = %d", d.Skipped())
	}
}

func TestDecodeLastLineWithoutNewline(t *testing.T) {
	msgs, _ := decodeAll(t, strings.NewReader(`{"type":"result","subtype":"success"}`), 0)
	if len(msgs) != 1 || msgs[0].Kind != KindResult {
		t.Fatalf("decoded %+v, want the unterminated last line", msgs)
	}
}

func TestDecodeMalformedSkippedAndCounted(t *testing.T) {
	in := `{"type":"system","subtype":"init","session_id":"first"}` + "\n" +
		`{"type":"assistant","message":"` + secretLine + "\n" + // truncated JSON
		`[1,2,3]` + "\n" + // valid JSON, not an object
		`not json ` + secretLine + "\n" +
		`{"type":"result","subtype":"success","session_id":"last"}` + "\n"
	msgs, d := decodeAll(t, strings.NewReader(in), 0)
	if len(msgs) != 2 || msgs[0].SessionID != "first" || msgs[1].SessionID != "last" {
		t.Fatalf("neighbors not processed: %+v", msgs)
	}
	if d.Skipped() != 3 {
		t.Fatalf("Skipped() = %d, want 3", d.Skipped())
	}
	// nothing the decoder exposes may carry the bad line.
	for _, s := range []string{fmt.Sprintf("%v", d), fmt.Sprintf("%+v", d), fmt.Sprintf("%#v", d)} {
		if strings.Contains(s, secretLine) {
			t.Fatalf("decoder state leaks the bad line: %s", s)
		}
	}
	// the stream error is the plain EOF, with no content.
	if _, err := d.Next(); err != io.EOF {
		t.Fatalf("after the end Next = %v, want io.EOF", err)
	}
}

// lazyReader yields head, then n filler bytes, then tail, without ever
// holding the filler in memory.
type lazyReader struct {
	head, tail []byte
	n          int
	filler     byte
}

func (l *lazyReader) Read(p []byte) (int, error) {
	switch {
	case len(l.head) > 0:
		n := copy(p, l.head)
		l.head = l.head[n:]
		return n, nil
	case l.n > 0:
		n := len(p)
		if n > l.n {
			n = l.n
		}
		for i := 0; i < n; i++ {
			p[i] = l.filler
		}
		l.n -= n
		return n, nil
	case len(l.tail) > 0:
		n := copy(p, l.tail)
		l.tail = l.tail[n:]
		return n, nil
	}
	return 0, io.EOF
}

func TestDecodeOversizedLineSkippedMemoryBounded(t *testing.T) {
	const max = 1024
	good1 := `{"type":"system","subtype":"init","session_id":"before"}` + "\n"
	good2 := `{"type":"result","subtype":"success","session_id":"after"}` + "\n"

	t.Run("injected cap", func(t *testing.T) {
		// 4 MiB line against a 1 KiB cap: skipped, and the buffer never grows.
		r := &lazyReader{head: []byte(good1 + `{"type":"assistant","x":"`), n: 4 << 20, filler: 'a', tail: []byte("\"}\n" + good2)}
		msgs, d := decodeAll(t, r, max)
		if len(msgs) != 2 || msgs[0].SessionID != "before" || msgs[1].SessionID != "after" {
			t.Fatalf("decoded %+v, want the two neighbors", msgs)
		}
		if d.Skipped() != 1 || d.Oversized() != 1 {
			t.Fatalf("Skipped=%d Oversized=%d, want 1 1", d.Skipped(), d.Oversized())
		}
		if got := d.peakBuffer(); got > 4*max {
			t.Fatalf("peak buffer %d bytes against a %d cap: not memory bounded", got, max)
		}
	})

	t.Run("exactly cap is accepted, cap+1 is dropped", func(t *testing.T) {
		pad := func(total int) string {
			base := `{"type":"result","subtype":"success","pad":""}`
			return `{"type":"result","subtype":"success","pad":"` + strings.Repeat("p", total-len(base)) + `"}`
		}
		exact, over := pad(max), pad(max+1)
		if len(exact) != max || len(over) != max+1 {
			t.Fatalf("test setup: %d %d", len(exact), len(over))
		}
		msgs, d := decodeAll(t, strings.NewReader(exact+"\n"+over+"\n"+good2), max)
		if len(msgs) != 2 || msgs[0].Kind != KindResult || msgs[1].SessionID != "after" {
			t.Fatalf("decoded %+v", msgs)
		}
		if d.Oversized() != 1 {
			t.Fatalf("Oversized() = %d, want 1", d.Oversized())
		}
	})

	t.Run("real 16 MiB cap", func(t *testing.T) {
		if DefaultMaxLine != 16<<20 {
			t.Fatalf("DefaultMaxLine = %d, want 16 MiB", DefaultMaxLine)
		}
		r := &lazyReader{head: []byte(good1 + `{"type":"assistant","x":"`), n: DefaultMaxLine, filler: 'a', tail: []byte("\"}\n" + good2)}
		msgs, d := decodeAll(t, r, 0)
		if len(msgs) != 2 || msgs[1].SessionID != "after" {
			t.Fatalf("decoded %+v", msgs)
		}
		if d.Oversized() != 1 {
			t.Fatalf("Oversized() = %d, want 1", d.Oversized())
		}
	})

	t.Run("oversized final line without newline", func(t *testing.T) {
		r := &lazyReader{head: []byte(good1), n: 3 * max, filler: 'z'}
		msgs, d := decodeAll(t, r, max)
		if len(msgs) != 1 || d.Oversized() != 1 {
			t.Fatalf("decoded %d, oversized %d", len(msgs), d.Oversized())
		}
	})
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

func TestDecodeEOFSignalsStreamEnd(t *testing.T) {
	d := NewDecoder(strings.NewReader(`{"type":"result","subtype":"success"}` + "\n"))
	if _, err := d.Next(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err := d.Next(); err != io.EOF {
			t.Fatalf("call %d after the last line: %v, want io.EOF", i, err)
		}
	}
	if _, err := NewDecoder(strings.NewReader("")).Next(); err != io.EOF {
		t.Fatalf("empty stream: %v, want io.EOF", err)
	}
}

func TestDecodeReadErrorEndsStreamWithoutLeaking(t *testing.T) {
	d := NewDecoder(errReader{err: fmt.Errorf("pipe broke near %s", secretLine)})
	_, err := d.Next()
	if err == nil || err == io.EOF {
		t.Fatalf("a read failure must end the stream with a non-EOF error, got %v", err)
	}
	if strings.Contains(err.Error(), secretLine) {
		t.Fatalf("the read error text leaks: %q", err)
	}
	if !strings.Contains(err.Error(), "read") {
		t.Fatalf("error %q should be a fixed read-failure text", err)
	}
}
