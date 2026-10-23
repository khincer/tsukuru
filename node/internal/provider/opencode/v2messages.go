package opencode

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"tsukuru/node/internal/provider"
)

// v2Message is the flat union of GET /api/session/{id}/message entries, discriminated by
// Type. Only the fields the transcript shows are decoded: file attachments, file contents,
// metadata and provider state are never read, so they cannot be carried.
type v2Message struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	Text string `json:"text"`
	Time struct {
		Created float64 `json:"created"`
	} `json:"time"`
	Content []v2Content `json:"content"`
}

// v2Content is one block of an assistant message: text, reasoning or tool.
type v2Content struct {
	Type  string `json:"type"`
	Text  string `json:"text"`
	Name  string `json:"name"`
	State struct {
		Status  string          `json:"status"`
		Input   json.RawMessage `json:"input"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	} `json:"state"`
}

// messages returns the newest limit messages of a session, oldest first. The server lists
// newest first, so the page is reversed. A session the server does not have maps to
// provider.ErrSessionNotFound; any other failure stays a plain error.
func (v v2) messages(ctx context.Context, sid string, limit int) ([]provider.Message, error) {
	if limit <= 0 {
		return []provider.Message{}, nil
	}
	var r struct {
		Data []v2Message `json:"data"`
	}
	path := fmt.Sprintf("/api/session/%s/message?limit=%d&order=desc", url.PathEscape(sid), limit)
	if err := v.c.call(ctx, "GET", path, nil, &r); err != nil {
		if sessionGone(err) {
			return nil, fmt.Errorf("%w: %w", err, provider.ErrSessionNotFound)
		}
		return nil, err
	}
	out := make([]provider.Message, len(r.Data))
	for i, m := range r.Data {
		out[len(r.Data)-1-i] = m.toMessage()
	}
	return out, nil
}

// roles maps a v2 message type to a transcript role; any other type is "other".
var roles = map[string]string{"user": "user", "assistant": "assistant", "system": "system", "synthetic": "system"}

func (m v2Message) toMessage() provider.Message {
	out := provider.Message{ID: m.ID, Role: "other", Time: int64(m.Time.Created), Parts: []provider.Part{}}
	if role, ok := roles[m.Type]; ok {
		out.Role = role
	}
	switch m.Type {
	case "user", "system", "synthetic":
		out.Parts = append(out.Parts, provider.Part{Type: "text", Text: m.Text})
	case "assistant":
		for _, c := range m.Content {
			out.Parts = append(out.Parts, c.toPart())
		}
	}
	return out
}

func (c v2Content) toPart() provider.Part {
	switch c.Type {
	case "text", "reasoning":
		return provider.Part{Type: c.Type, Text: c.Text}
	case "tool":
		t := provider.ToolCall{Name: c.Name, Status: c.State.Status, Input: string(c.State.Input)}
		if c.State.Error != nil {
			t.Output = c.State.Error.Message
		} else {
			var texts []string
			for _, x := range c.State.Content {
				if x.Type == "text" { // a file content carries a URI, never shown
					texts = append(texts, x.Text)
				}
			}
			t.Output = strings.Join(texts, "\n")
		}
		return provider.Part{Type: "tool", Tool: &t}
	}
	return provider.Part{Type: "other"}
}
