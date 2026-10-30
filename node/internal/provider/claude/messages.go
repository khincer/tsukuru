package claude

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"strings"
	"time"

	"tsukuru/node/internal/provider"
)

// Messages maps a session's transcript (<config>/projects/<project>/<sid>.jsonl,
// the file the Sessions scan finds) to provider.Message, read-only. The file is
// streamed once through the transcript line reader and only the newest `limit`
// mapped messages are kept, so memory is bounded by the window, not the file.
//
// Mapping (transcript schema verified live, see LC12):
//   - user and assistant entries become messages of that role; system entries
//     become role "other" with no parts; every other entry type (attachment,
//     api-request*, file-history-snapshot, last-prompt, queue-operation, ...) is
//     skipped, as are isMeta and isSidechain entries and malformed lines;
//   - text -> text part, thinking -> reasoning part (the signature is never
//     carried), any other part type -> an "other" part with no payload;
//   - images and base64 are dropped, never carried;
//   - assistant lines sharing message.id are one message: their parts merge in
//     file order, under the first line's id and time;
//   - tool_use -> a pending tool part (Input = the raw JSON as written); a
//     tool_result, found in a later user entry, fills the part its tool_use_id
//     names (completed, or error when is_error) with its text as Output. A
//     result is never a part of its own: an entry left with no part yields no
//     message, and a result whose tool_use left the window is dropped.
//
// ID is message.id (assistant) or the entry uuid; Time is the entry timestamp in
// unix milliseconds. Errors are fixed text: no path, id or transcript text.

// errTranscript is the only error a failed read returns; the cause is dropped.
var errTranscript = errors.New("the Claude transcript could not be read")

// lineEntry is the part of a transcript line the mapping reads.
type lineEntry struct {
	Type        string `json:"type"`
	UUID        string `json:"uuid"`
	Timestamp   string `json:"timestamp"`
	IsMeta      bool   `json:"isMeta"`
	IsSidechain bool   `json:"isSidechain"`
	Message     struct {
		ID      string          `json:"id"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

// messages returns the newest limit messages of sid, oldest first. The session
// must be a UUID with a transcript (else ErrSessionNotFound, before any file is
// opened); limit <= 0 returns an empty slice without reading the file.
func (s *sessionScan) messages(ctx context.Context, sid string, limit int) ([]provider.Message, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !uuidRe.MatchString(sid) {
		return nil, provider.ErrSessionNotFound
	}
	root, ok := s.configRoot()
	if !ok {
		return nil, provider.ErrSessionNotFound
	}
	t, err := findTranscript(ctx, root, sid)
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		return []provider.Message{}, nil
	}
	f, err := s.open(t.path)
	if err != nil {
		return nil, provider.ErrSessionNotFound
	}
	defer f.Close()

	ring := newMessageRing(limit)
	d := newDecoder(io.NewSectionReader(f, 0, math.MaxInt64), DefaultMaxLine)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		line, over, err := d.readLine()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, errTranscript
		}
		var e lineEntry
		if over || json.Unmarshal(line, &e) != nil {
			continue
		}
		ring.add(e)
	}
	out := make([]provider.Message, len(ring.list))
	for i, m := range ring.list {
		out[i] = *m
	}
	return out, nil
}

// messageRing keeps the newest limit messages, oldest first, and the assistant
// message ids still inside the window so that later lines can merge into them.
// A line whose message was already evicted starts a new message of its own.
//
// tools indexes the pending tool parts of the messages in the window by
// tool_use_id, so a result in a later entry fills the part it answers; toolIDs
// lists each message's ids so eviction prunes them with it.
type messageRing struct {
	limit   int
	list    []*provider.Message
	byID    map[string]*provider.Message
	tools   map[string]*provider.ToolCall
	toolIDs map[*provider.Message][]string
}

func newMessageRing(limit int) *messageRing {
	return &messageRing{
		limit:   limit,
		byID:    map[string]*provider.Message{},
		tools:   map[string]*provider.ToolCall{},
		toolIDs: map[*provider.Message][]string{},
	}
}

func (r *messageRing) add(e lineEntry) {
	var role string
	switch e.Type {
	case "user", "assistant":
		if e.IsMeta || e.IsSidechain {
			return
		}
		role = e.Type
	case "system":
		if e.IsMeta || e.IsSidechain {
			return
		}
		role = "other"
	default:
		return
	}

	mapped := mappedContent{parts: []provider.Part{}}
	if role != "other" {
		mapped = mapContent(e.Message.Content)
		// Results fill the part of an earlier tool_use before anything else; one
		// whose tool_use left the window is dropped.
		for _, res := range mapped.results {
			if call := r.tools[res.id]; call != nil {
				call.Status, call.Output = res.status, res.output
				delete(r.tools, res.id)
			}
		}
		if len(mapped.parts) == 0 {
			return // a result-only entry is never a message
		}
	}
	mergeKey := ""
	if role == "assistant" {
		mergeKey = e.Message.ID
	}
	if m := r.byID[mergeKey]; mergeKey != "" && m != nil {
		m.Parts = append(m.Parts, mapped.parts...)
		r.indexTools(m, mapped.uses)
		return
	}

	id := e.UUID
	if mergeKey != "" {
		id = mergeKey
	}
	m := &provider.Message{ID: id, Role: role, Time: entryTime(e.Timestamp), Parts: mapped.parts}
	r.list = append(r.list, m)
	r.indexTools(m, mapped.uses)
	if mergeKey != "" {
		r.byID[mergeKey] = m
	}
	if len(r.list) > r.limit {
		old := r.list[0]
		r.list = r.list[1:]
		if r.byID[old.ID] == old {
			delete(r.byID, old.ID)
		}
		for _, tid := range r.toolIDs[old] {
			delete(r.tools, tid)
		}
		delete(r.toolIDs, old)
	}
}

// indexTools makes the pending tool parts of m answerable by their tool_use_id.
func (r *messageRing) indexTools(m *provider.Message, uses []pendingTool) {
	for _, u := range uses {
		r.tools[u.id] = u.call
		r.toolIDs[m] = append(r.toolIDs[m], u.id)
	}
}

// pendingTool is a tool part waiting for its result; toolOutcome is a result
// found in a user entry.
type pendingTool struct {
	id   string
	call *provider.ToolCall
}

type toolOutcome struct {
	id, status, output string
}

// mappedContent is a message's content: the parts it yields, the tool parts among
// them (pending), and the tool results it carries (which are not parts).
type mappedContent struct {
	parts   []provider.Part
	uses    []pendingTool
	results []toolOutcome
}

// mapContent maps a message's content: a string is one text part, a list is
// mapped part by part. tool_use becomes a pending tool part (Input is the raw
// JSON as written); tool_result is not a part but an outcome for the tool part
// its tool_use_id names. parts is never nil.
func mapContent(content json.RawMessage) mappedContent {
	out := mappedContent{parts: []provider.Part{}}
	var str string
	if json.Unmarshal(content, &str) == nil {
		if str != "" {
			out.parts = append(out.parts, provider.Part{Type: "text", Text: str})
		}
		return out
	}
	var raws []json.RawMessage
	if json.Unmarshal(content, &raws) != nil {
		return out
	}
	parts := out.parts
	for _, raw := range raws {
		var p struct {
			Type      string          `json:"type"`
			Text      string          `json:"text"`
			Thinking  string          `json:"thinking"`
			ID        string          `json:"id"`
			Name      string          `json:"name"`
			Input     json.RawMessage `json:"input"`
			ToolUseID string          `json:"tool_use_id"`
			IsError   bool            `json:"is_error"`
			Content   json.RawMessage `json:"content"`
		}
		if json.Unmarshal(raw, &p) != nil {
			continue
		}
		switch p.Type {
		case "text":
			if p.Text != "" {
				parts = append(parts, provider.Part{Type: "text", Text: p.Text})
			}
		case "thinking":
			if p.Thinking != "" {
				parts = append(parts, provider.Part{Type: "reasoning", Text: p.Thinking})
			}
		case "tool_use":
			call := &provider.ToolCall{Name: p.Name, Status: "pending", Input: string(p.Input)}
			parts = append(parts, provider.Part{Type: "tool", Tool: call})
			if p.ID != "" {
				out.uses = append(out.uses, pendingTool{id: p.ID, call: call})
			}
		case "tool_result":
			status := "completed"
			if p.IsError {
				status = "error"
			}
			out.results = append(out.results, toolOutcome{id: p.ToolUseID, status: status, output: resultText(p.Content)})
		case "image":
			// Images and base64 are never carried.
		default:
			parts = append(parts, provider.Part{Type: "other"})
		}
	}
	out.parts = parts
	return out
}

// resultText is a tool result's content as text: a string as is, a block list as
// its text blocks joined by a newline. Images and other blocks are dropped.
func resultText(content json.RawMessage) string {
	var str string
	if json.Unmarshal(content, &str) == nil {
		return str
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(content, &blocks) != nil {
		return ""
	}
	var texts []string
	for _, b := range blocks {
		if b.Type == "text" {
			texts = append(texts, b.Text)
		}
	}
	return strings.Join(texts, "\n")
}

// entryTime parses an RFC 3339 timestamp to unix milliseconds; 0 when absent or bad.
func entryTime(ts string) int64 {
	t, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return 0
	}
	return t.UnixMilli()
}
