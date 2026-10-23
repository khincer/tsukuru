package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"time"

	"tsukuru/node/internal/provider"
)

// idleV2 is the provisional silence limit of a v2 stream: the heartbeat interval is not
// known yet, so it is deliberately longer than v1's and is set from the live check.
const idleV2 = 120 * time.Second

// sessionPage is how many sessions the list asks for: the newest.
const sessionPage = 50

// v2 is the OpenCode >= 2.0.29, < 3.0.0 backend. The read paths are live; the event and
// action operations are stubs until their slices land, and v2 stays unreachable on main.
type v2 struct{ c *client }

var _ backend = v2{}

// v2Stub is the error every stub returns, naming the operation.
func v2Stub(op string) error {
	return fmt.Errorf("opencode: v2 %s: %w", op, errors.ErrUnsupported)
}

func (v2) subscribe(context.Context) (io.ReadCloser, error) { return nil, v2Stub("subscribe") }

// decode ignores every frame until the event slices land.
func (v2) decode(string) (string, json.RawMessage, string, bool) { return "", nil, "", false }

func (v2) idle() time.Duration { return idleV2 }

// permissions lists the unresolved requests (GET /api/permission/request). The request names no
// location; whether the server scopes the list to one is provisional until the live check (design D6).
func (v v2) permissions(ctx context.Context) ([]perm, error) {
	var r struct {
		Data []perm `json:"data"`
	}
	if err := v.c.call(ctx, "GET", "/api/permission/request", nil, &r); err != nil {
		return nil, err
	}
	return r.Data, nil
}

// status maps every active session to busy: the server lists a session only while it runs.
func (v v2) status(ctx context.Context) (map[string]struct{ Type string }, error) {
	var r struct {
		Data map[string]json.RawMessage `json:"data"`
	}
	if err := v.c.call(ctx, "GET", "/api/session/active", nil, &r); err != nil {
		return nil, err
	}
	out := make(map[string]struct{ Type string }, len(r.Data))
	for sid := range r.Data {
		out[sid] = struct{ Type string }{"busy"}
	}
	return out, nil
}

// sessions lists the newest sessions (GET /api/session).
func (v v2) sessions(ctx context.Context) ([]provider.Session, error) {
	var r struct {
		Data []struct {
			ID        string `json:"id"`
			ProjectID string `json:"projectID"`
			Title     string `json:"title"`
			Time      struct {
				Updated float64 `json:"updated"` // a JSON number: tolerate a fraction
			} `json:"time"`
			Location struct {
				Directory string `json:"directory"`
			} `json:"location"`
		} `json:"data"`
	}
	if err := v.c.call(ctx, "GET", fmt.Sprintf("/api/session?limit=%d&order=desc", sessionPage), nil, &r); err != nil {
		return nil, err
	}
	out := make([]provider.Session, len(r.Data))
	for i, s := range r.Data {
		out[i] = provider.Session{ID: s.ID, ProjectID: s.ProjectID, Directory: s.Location.Directory, Title: s.Title, Updated: int64(s.Time.Updated)}
	}
	return out, nil
}

// lastRun reads the session's newest message. When it is an idle message the run ended:
// its ID identifies the run and a failed or interrupted outcome yields the normalized error
// the tracker parses. Anything else (a run in progress, no history) is the zero outcome.
// A failed run never reads as a success, even when the server sent no error with it.
func (v v2) lastRun(ctx context.Context, sid string) (runOutcome, error) {
	var r struct {
		Data []struct {
			ID      string `json:"id"`
			Type    string `json:"type"`
			Outcome string `json:"outcome"`
			Error   *struct {
				Type    string `json:"type"`
				Message string `json:"message"`
			} `json:"error"`
		} `json:"data"`
	}
	if err := v.c.call(ctx, "GET", "/api/session/"+url.PathEscape(sid)+"/message?limit=1&order=desc", nil, &r); err != nil {
		return runOutcome{}, err
	}
	if len(r.Data) == 0 || r.Data[0].Type != "idle" {
		return runOutcome{}, nil
	}
	m := r.Data[0]
	switch m.Outcome {
	case "failed":
		name, msg := "UnknownError", "OpenCode reported a failed run without an error"
		if m.Error != nil {
			name, msg = m.Error.Type, m.Error.Message
		}
		return runOutcome{ID: m.ID, Err: normalizedError(name, msg)}, nil
	case "interrupted":
		return runOutcome{ID: m.ID, Err: normalizedError("MessageAbortedError", "Aborted")}, nil
	}
	return runOutcome{ID: m.ID}, nil
}

// normalizedError is the {name, data.message} shape the tracker and the service parse.
func normalizedError(name, message string) json.RawMessage {
	type data struct {
		Message string `json:"message"`
	}
	b, _ := json.Marshal(struct {
		Name string `json:"name"`
		Data data   `json:"data"`
	}{name, data{message}})
	return b
}

func (v2) reply(context.Context, string, string, provider.Reply) error { return v2Stub("reply") }

func (v2) prompt(context.Context, string, string) error { return v2Stub("prompt") }

func (v2) interrupt(context.Context, string) error { return v2Stub("interrupt") }

// createSession creates a session whose permission rules force the given actions.
func (v v2) createSession(ctx context.Context, rules []Rule) (string, error) {
	type rule struct {
		Action   string `json:"action"`
		Resource string `json:"resource"`
		Effect   string `json:"effect"`
	}
	out := make([]rule, len(rules))
	for i, r := range rules {
		out[i] = rule{Action: r.Permission, Resource: r.Pattern, Effect: r.Action}
	}
	var r struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := v.c.call(ctx, "POST", "/api/session", map[string]any{"permissions": out}, &r); err != nil {
		return "", err
	}
	return r.Data.ID, nil
}
