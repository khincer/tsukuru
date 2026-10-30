package claude

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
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
//   - tool_use and tool_result parts are NOT mapped here: pairing them is the
//     next slice, which also decides what an entry that holds only tool parts
//     becomes. Until then such an entry has no parts and yields no message.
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

	ring := &messageRing{limit: limit, byID: map[string]*provider.Message{}}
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
type messageRing struct {
	limit int
	list  []*provider.Message
	byID  map[string]*provider.Message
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

	parts := []provider.Part{}
	if role != "other" {
		parts = mapParts(e.Message.Content)
		if len(parts) == 0 {
			return
		}
	}
	mergeKey := ""
	if role == "assistant" {
		mergeKey = e.Message.ID
	}
	if m := r.byID[mergeKey]; mergeKey != "" && m != nil {
		m.Parts = append(m.Parts, parts...)
		return
	}

	id := e.UUID
	if mergeKey != "" {
		id = mergeKey
	}
	m := &provider.Message{ID: id, Role: role, Time: entryTime(e.Timestamp), Parts: parts}
	r.list = append(r.list, m)
	if mergeKey != "" {
		r.byID[mergeKey] = m
	}
	if len(r.list) > r.limit {
		old := r.list[0]
		r.list = r.list[1:]
		if r.byID[old.ID] == old {
			delete(r.byID, old.ID)
		}
	}
}

// mapParts maps a message's content: a string is one text part, a list is
// mapped part by part. The result is never nil.
func mapParts(content json.RawMessage) []provider.Part {
	parts := []provider.Part{}
	var str string
	if json.Unmarshal(content, &str) == nil {
		if str != "" {
			parts = append(parts, provider.Part{Type: "text", Text: str})
		}
		return parts
	}
	var raws []json.RawMessage
	if json.Unmarshal(content, &raws) != nil {
		return parts
	}
	for _, raw := range raws {
		var p struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			Thinking string `json:"thinking"`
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
		case "image", "tool_use", "tool_result":
			// Images and base64 are never carried; tool parts are paired later.
		default:
			parts = append(parts, provider.Part{Type: "other"})
		}
	}
	return parts
}

// entryTime parses an RFC 3339 timestamp to unix milliseconds; 0 when absent or bad.
func entryTime(ts string) int64 {
	t, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return 0
	}
	return t.UnixMilli()
}
