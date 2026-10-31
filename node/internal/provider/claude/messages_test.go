package claude

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"tsukuru/node/internal/provider"
)

// These tests read transcripts from temp directories and start no child, so
// they run on every OS.

func tsMs(sec int) int64 { return time.Date(2026, 1, 1, 0, 0, sec, 0, time.UTC).UnixMilli() }

func tsAt(sec int) string {
	return time.Date(2026, 1, 1, 0, 0, sec, 0, time.UTC).Format("2006-01-02T15:04:05.000Z")
}

// msgRoot writes the lines as the transcript of fxA and returns a scan over it.
func msgRoot(t *testing.T, lines ...string) (*sessionScan, *openRecorder) {
	t.Helper()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "projects", "proj-a", fxA+".jsonl"), strings.Join(lines, ""))
	return scanFor(root)
}

func userLine(t *testing.T, uuid string, sec int, content any, extra map[string]any) string {
	t.Helper()
	e := map[string]any{"uuid": uuid, "timestamp": tsAt(sec)}
	for k, v := range extra {
		e[k] = v
	}
	return userEntry(t, fxA, `C:\placeholder\proj`, content, e)
}

func asstLine(t *testing.T, id, uuid string, sec int, parts ...any) string {
	t.Helper()
	return jsonLine(t, map[string]any{
		"type": "assistant", "sessionId": fxA, "uuid": uuid, "isSidechain": false, "timestamp": tsAt(sec),
		"message": map[string]any{"id": id, "role": "assistant", "content": parts},
	})
}

func typed(t *testing.T, typ string) string {
	return jsonLine(t, map[string]any{"type": typ, "sessionId": fxA, "uuid": "u-" + typ})
}

func text(s string) map[string]any { return map[string]any{"type": "text", "text": s} }

func getMessages(t *testing.T, s *sessionScan, limit int) []provider.Message {
	t.Helper()
	got, err := s.messages(context.Background(), fxA, limit)
	if err != nil {
		t.Fatalf("messages: %v", err)
	}
	return got
}

// shape is the comparable part of a message: role plus "type:text" per part.
func shape(ms []provider.Message) []string {
	out := make([]string, len(ms))
	for i, m := range ms {
		parts := make([]string, len(m.Parts))
		for j, p := range m.Parts {
			parts[j] = p.Type + ":" + p.Text
		}
		out[i] = m.Role + "[" + strings.Join(parts, "|") + "]"
	}
	return out
}

func TestMessagesTextTurnRolesOldestFirst(t *testing.T) {
	root := stageTestdata(t, "messages", "basic", t.TempDir())
	s, _ := scanFor(root)
	got := getMessages(t, s, 10)
	want := []provider.Message{
		{ID: "uuid-user-1", Role: "user", Time: tsMs(1), Parts: []provider.Part{{Type: "text", Text: "placeholder question"}}},
		{ID: "msg_placeholder_1", Role: "assistant", Time: tsMs(2) + 500, Parts: []provider.Part{{Type: "text", Text: "placeholder answer"}}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("messages = %+v\nwant     %+v", got, want)
	}

	// The same through the Adapter's method.
	a := New(Config{})
	a.scan = s
	viaAdapter, err := a.Messages(context.Background(), fxA, 10)
	if err != nil || !reflect.DeepEqual(viaAdapter, want) {
		t.Fatalf("Adapter.Messages = %+v, %v; want the same messages", viaAdapter, err)
	}
}

func TestMessagesThinkingIsReasoningPart(t *testing.T) {
	s, _ := msgRoot(t, asstLine(t, "m1", "a1", 1,
		map[string]any{"type": "thinking", "thinking": "placeholder reasoning", "signature": "placeholder-signature"},
		text("placeholder answer")))
	got := getMessages(t, s, 5)
	if !reflect.DeepEqual(shape(got), []string{"assistant[reasoning:placeholder reasoning|text:placeholder answer]"}) {
		t.Fatalf("shape = %v", shape(got))
	}
	if b, _ := json.Marshal(got); strings.Contains(string(b), "placeholder-signature") {
		t.Fatalf("the thinking signature is carried: %s", b)
	}
}

func TestMessagesMergeAssistantLinesSharingMessageID(t *testing.T) {
	s, _ := msgRoot(t,
		userLine(t, "u1", 1, "question", nil),
		asstLine(t, "m1", "a1", 2, map[string]any{"type": "thinking", "thinking": "think"}),
		asstLine(t, "m1", "a2", 3, text("first")),
		asstLine(t, "m1", "a3", 4, text("second")),
		asstLine(t, "m2", "a4", 5, text("other message")),
	)
	got := getMessages(t, s, 10)
	want := []string{
		"user[text:question]",
		"assistant[reasoning:think|text:first|text:second]",
		"assistant[text:other message]",
	}
	if !reflect.DeepEqual(shape(got), want) {
		t.Fatalf("shape = %v\nwant    %v", shape(got), want)
	}
	if got[1].ID != "m1" || got[1].Time != tsMs(2) {
		t.Fatalf("merged message = id %q time %d; want id m1 and the first line's time %d", got[1].ID, got[1].Time, tsMs(2))
	}

	// A line without message.id never merges: it is identified by its uuid.
	noID := jsonLine(t, map[string]any{"type": "assistant", "sessionId": fxA, "uuid": "x1", "timestamp": tsAt(1),
		"message": map[string]any{"role": "assistant", "content": []any{text("a")}}})
	noID2 := strings.Replace(noID, `"x1"`, `"x2"`, 1)
	s, _ = msgRoot(t, noID, noID2)
	got = getMessages(t, s, 10)
	if len(got) != 2 || got[0].ID != "x1" || got[1].ID != "x2" {
		t.Fatalf("lines without message.id: %+v; want two messages keyed by uuid", got)
	}
}

func TestMessagesUnknownEntryAndPartSkippedOrOther(t *testing.T) {
	s, _ := msgRoot(t,
		typed(t, "queue-operation"), typed(t, "attachment"), typed(t, "file-history-snapshot"),
		typed(t, "api-request"), typed(t, "last-prompt"), typed(t, "future-entry"),
		typed(t, "system"),
		userLine(t, "u1", 1, "question", nil),
		asstLine(t, "m1", "a1", 2,
			map[string]any{"type": "future_part", "payload": "must-not-leak"},
			map[string]any{"type": "redacted_thinking", "data": "must-not-leak"},
			text("kept")),
	)
	got := getMessages(t, s, 10)
	want := []string{"user[text:question]", "assistant[other:|other:|text:kept]"}
	if !reflect.DeepEqual(shape(got), want) {
		t.Fatalf("shape = %v\nwant    %v", shape(got), want)
	}
	if b, _ := json.Marshal(got); strings.Contains(string(b), "must-not-leak") {
		t.Fatalf("an unknown part carries a payload: %s", b)
	}
}

func TestMessagesSystemEntriesSkippedAndUseNoLimitSlot(t *testing.T) {
	// A system entry has nothing to show, so it is skipped (spec: "role other, no
	// payload, or skipped") and never takes a slot of the newest-limit window.
	s, _ := msgRoot(t,
		userLine(t, "u1", 1, "first", nil),
		typed(t, "system"),
		asstLine(t, "m1", "a1", 2, text("answer")),
		jsonLine(t, map[string]any{"type": "system", "sessionId": fxA, "uuid": "u-system-2", "subtype": "turn_duration"}),
	)
	if got := shape(getMessages(t, s, 10)); !reflect.DeepEqual(got, []string{"user[text:first]", "assistant[text:answer]"}) {
		t.Fatalf("shape = %v; want the system entries skipped", got)
	}
	if got := shape(getMessages(t, s, 2)); !reflect.DeepEqual(got, []string{"user[text:first]", "assistant[text:answer]"}) {
		t.Fatalf("window of 2 = %v; want both real messages, no slot used by a system entry", got)
	}
}

func TestMessagesSkipsIsMetaIsSidechainMalformed(t *testing.T) {
	s, _ := msgRoot(t,
		userLine(t, "meta", 1, "meta text", map[string]any{"isMeta": true}),
		userLine(t, "side", 2, "side text", map[string]any{"isSidechain": true}),
		"{this is not json\n",
		"\n",
		"[1,2,3]\n",
		`{"type":"user","message":{"content":"truncated`+"\n",
		userLine(t, "u1", 3, "kept user", nil),
		strings.Replace(asstLine(t, "side-a", "s1", 4, text("side answer")), `"isSidechain":false`, `"isSidechain":true`, 1),
		asstLine(t, "m1", "a1", 5, text("kept answer")),
	)
	got := getMessages(t, s, 10)
	want := []string{"user[text:kept user]", "assistant[text:kept answer]"}
	if !reflect.DeepEqual(shape(got), want) {
		t.Fatalf("shape = %v\nwant    %v", shape(got), want)
	}
}

func TestMessagesPartsWithoutPayloadYieldNoMessage(t *testing.T) {
	// An entry left with no part is not a message: a tool_result is not a part (it
	// fills the tool part of the entry before), so a result-only entry yields none.
	s, _ := msgRoot(t,
		userLine(t, "r1", 2, []any{map[string]any{"type": "tool_result", "tool_use_id": "toolu_1", "content": "out"}}, nil),
		userLine(t, "r2", 3, []any{}, nil),
		asstLine(t, "m2", "a2", 4),
		userLine(t, "u1", 5, "kept", nil),
	)
	if got := shape(getMessages(t, s, 10)); !reflect.DeepEqual(got, []string{"user[text:kept]"}) {
		t.Fatalf("shape = %v; want only the user text", got)
	}
}

func TestMessagesLimitNewestOldestFirst(t *testing.T) {
	var lines []string
	for i := 1; i <= 5; i++ {
		lines = append(lines, userLine(t, "u"+string(rune('0'+i)), i, "m"+string(rune('0'+i)), nil))
	}
	s, _ := msgRoot(t, lines...)
	for _, c := range []struct {
		limit int
		want  []string
	}{
		{3, []string{"user[text:m3]", "user[text:m4]", "user[text:m5]"}},
		{1, []string{"user[text:m5]"}},
		{5, []string{"user[text:m1]", "user[text:m2]", "user[text:m3]", "user[text:m4]", "user[text:m5]"}},
		{99, []string{"user[text:m1]", "user[text:m2]", "user[text:m3]", "user[text:m4]", "user[text:m5]"}},
	} {
		if got := shape(getMessages(t, s, c.limit)); !reflect.DeepEqual(got, c.want) {
			t.Fatalf("limit %d: %v, want %v", c.limit, got, c.want)
		}
	}

	// Lines of a message that is still inside the window merge into it, and
	// eviction keeps the window at limit messages.
	s, _ = msgRoot(t,
		asstLine(t, "m1", "a1", 1, text("old")),
		userLine(t, "u1", 2, "q", nil),
		asstLine(t, "m2", "a2", 3, text("one")),
		asstLine(t, "m2", "a3", 4, text("two")),
	)
	if got := shape(getMessages(t, s, 2)); !reflect.DeepEqual(got, []string{"user[text:q]", "assistant[text:one|text:two]"}) {
		t.Fatalf("window of 2 = %v", got)
	}

	// A line of a message that was already evicted is a message of its own
	// (the evicted message is not kept just to absorb it).
	s, _ = msgRoot(t,
		asstLine(t, "m1", "a1", 1, text("a")),
		userLine(t, "u1", 2, "q", nil),
		asstLine(t, "m1", "a2", 3, text("b")),
	)
	if got := shape(getMessages(t, s, 1)); !reflect.DeepEqual(got, []string{"assistant[text:b]"}) {
		t.Fatalf("window of 1 = %v; want the late line as its own message", got)
	}
}

func TestMessagesLimitZeroEmpty(t *testing.T) {
	s, rec := msgRoot(t, userLine(t, "u1", 1, "q", nil))
	for _, limit := range []int{0, -1} {
		got, err := s.messages(context.Background(), fxA, limit)
		if err != nil || got == nil || len(got) != 0 {
			t.Fatalf("limit %d: %#v, %v; want an empty non-nil slice and no error", limit, got, err)
		}
	}
	if len(rec.paths) != 0 {
		t.Fatalf("limit <= 0 opened %v; want no file read", rec.paths)
	}
	if _, err := s.messages(context.Background(), sidUnknown, 0); !errors.Is(err, provider.ErrSessionNotFound) {
		t.Fatalf("unknown session with limit 0: %v; want ErrSessionNotFound", err)
	}
}

func TestMessagesMissingFileErrSessionNotFound(t *testing.T) {
	s, rec := msgRoot(t, userLine(t, "u1", 1, "q", nil))
	for _, sid := range []string{sidUnknown, "../../outside", "*", ""} {
		if _, err := s.messages(context.Background(), sid, 5); !errors.Is(err, provider.ErrSessionNotFound) {
			t.Fatalf("sid %q: %v; want ErrSessionNotFound", sid, err)
		}
	}
	if len(rec.paths) != 0 {
		t.Fatalf("an unknown or malformed id opened %v", rec.paths)
	}

	// An id that would walk out of its project folder to a real file is refused
	// before any path is built.
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "projects", "leak.jsonl"), userLine(t, "u1", 1, "leaked", nil))
	writeFile(t, filepath.Join(root, "projects", "proj-a", fxA+".jsonl"), userLine(t, "u1", 1, "q", nil))
	walk, walkRec := scanFor(root)
	if _, err := walk.messages(context.Background(), "../leak", 5); !errors.Is(err, provider.ErrSessionNotFound) || len(walkRec.paths) != 0 {
		t.Fatalf("traversal id: %v, opened %v; want ErrSessionNotFound and nothing opened", err, walkRec.paths)
	}

	// An unreadable transcript is as good as missing, and says nothing about it.
	rec.fail[fxA+".jsonl"] = true
	_, err := s.messages(context.Background(), fxA, 5)
	if !errors.Is(err, provider.ErrSessionNotFound) || strings.Contains(err.Error(), fxA) {
		t.Fatalf("unreadable: %v; want ErrSessionNotFound without the id or path", err)
	}

	// No projects directory at all.
	empty, _ := scanFor(t.TempDir())
	if _, err := empty.messages(context.Background(), fxA, 5); !errors.Is(err, provider.ErrSessionNotFound) {
		t.Fatalf("no projects dir: %v; want ErrSessionNotFound", err)
	}

	// A cancelled context stops the read.
	s, _ = msgRoot(t, userLine(t, "u1", 1, "q", nil))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.messages(ctx, fxA, 5); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled ctx: %v; want context.Canceled", err)
	}
}

func TestMessagesDropsImagesAndBase64(t *testing.T) {
	const marker = "BASE64-MARKER-AAAA"
	image := map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": marker}}
	s, _ := msgRoot(t,
		userLine(t, "u1", 1, []any{text("look at this"), image}, nil),
		userLine(t, "u2", 2, []any{image}, nil),
		asstLine(t, "m1", "a1", 3, image, text("seen")),
		// base64 text inside an unknown part is not carried either.
		asstLine(t, "m2", "a2", 4, map[string]any{"type": "document", "source": map[string]any{"data": marker}}),
	)
	got := getMessages(t, s, 10)
	if b, _ := json.Marshal(got); strings.Contains(string(b), marker) {
		t.Fatalf("base64 data is carried: %s", b)
	}
	want := []string{"user[text:look at this]", "assistant[text:seen]", "assistant[other:]"}
	if !reflect.DeepEqual(shape(got), want) {
		t.Fatalf("shape = %v\nwant    %v", shape(got), want)
	}
}
