package opencode

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strings"
	"time"

	"tsukuru/node/internal/provider"
)

// idleV2 is the silence limit of a v2 stream: three heartbeat comments (every 15s on a live server).
const idleV2 = 45 * time.Second

// sessionPage is how many sessions the list asks for: the newest.
const sessionPage = 50

// v2 is the OpenCode >= 2.0.29, < 3.0.0 backend. Every operation is live; v2 stays
// unreachable on main until the probe and the dispatch land.
type v2 struct{ c *client }

var _ backend = v2{}

// subscribe opens GET /api/event; the caller closes the body.
func (v v2) subscribe(ctx context.Context) (io.ReadCloser, error) {
	resp, err := v.c.send(ctx, v.c.stream, "GET", "/api/event", nil)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// decode unwraps the {id,created,type,data} envelope: props is data and the session id is
// data.sessionID. Only permission.* and session.execution.* ask for a resync; deltas, steps
// and the unrelated project and mcp noise do not. Three names are typed for the tracker:
// permission.asked and permission.replied pass through (their data is the request and the
// reply), and session.execution.started becomes a busy status. Idle and error are never read
// from a frame, the other session.execution.* names included: REST decides how a run ended, so
// those frames only trigger a resync. A frame that borrows a v1 status or error name is
// dropped, so the tracker cannot read it as one.
func (v2) decode(frame string) (typ string, props json.RawMessage, sid string, resync bool) {
	var f struct {
		Type string          `json:"type"`
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal([]byte(frame), &f) != nil {
		return "", nil, "", false
	}
	var d struct {
		SessionID string `json:"sessionID"`
	}
	json.Unmarshal(f.Data, &d) // best effort: a frame without a session id has none
	resync = strings.HasPrefix(f.Type, "permission.") || strings.HasPrefix(f.Type, "session.execution.")
	typ, props = f.Type, f.Data
	switch f.Type {
	case executionStarted:
		typ = provider.SessionStatus
		props, _ = json.Marshal(map[string]any{"sessionID": d.SessionID, "status": map[string]string{"type": "busy"}})
	case provider.SessionStatus, provider.SessionError, "session.idle":
		typ = ""
	}
	return typ, props, d.SessionID, resync
}

// executionStarted is the v2 name of a run beginning: the one busy signal.
const executionStarted = "session.execution.started"

func (v2) idle() time.Duration { return idleV2 }

// permissions lists the unresolved requests each session owns (GET /api/session/{id}/permission,
// sids sorted and deduplicated; nil means every active session). The global list is
// location-scoped on the live server, so it is not used. A session the server no longer has owns
// none, unless it is still listed active: that is an inconsistent server, and answering "none"
// would read as resolved, so the read fails. Any other error fails too.
func (v v2) permissions(ctx context.Context, sids []string) ([]perm, error) {
	if sids == nil {
		st, err := v.status(ctx)
		if err != nil {
			return nil, err
		}
		sids = sortedKeys(st)
	}
	sids = slices.Compact(slices.Sorted(slices.Values(sids)))
	seen := map[string]bool{}
	out := []perm{}
	for _, sid := range sids {
		var r struct {
			Data []json.RawMessage `json:"data"`
		}
		err := v.c.call(ctx, "GET", "/api/session/"+url.PathEscape(sid)+"/permission", nil, &r)
		if sessionGone(err) {
			active, serr := v.status(ctx)
			if serr != nil {
				return nil, serr
			}
			if _, ok := active[sid]; ok {
				return nil, err
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, raw := range r.Data {
			p := perm{Raw: raw}
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, fmt.Errorf("opencode: v2 permission list: %w", err)
			}
			if !seen[p.ID] {
				seen[p.ID] = true
				out = append(out, p)
			}
		}
	}
	slices.SortFunc(out, func(a, b perm) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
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

// reply answers a pending permission of the session: once or reject, never always. A permission
// someone else resolved is 404 PermissionNotFoundError, which unwraps to ErrAlreadyResolved.
func (v v2) reply(ctx context.Context, sid, pid string, r provider.Reply) error {
	if r != provider.Once && r != provider.Reject {
		return fmt.Errorf("opencode: v2 reply: unsupported decision %q", string(r))
	}
	path := "/api/session/" + url.PathEscape(sid) + "/permission/" + url.PathEscape(pid) + "/reply"
	return v.c.call(ctx, "POST", path, map[string]string{"decision": string(r)}, nil)
}

// prompt queues the text behind the session's current run (the inbox item that comes back is
// not needed). A session the server does not have is provider.ErrSessionNotFound; any other
// failure, 409 included, stays a plain error. No error carries the text.
func (v v2) prompt(ctx context.Context, sid, text string) error {
	err := v.c.call(ctx, "POST", "/api/session/"+url.PathEscape(sid)+"/prompt", map[string]string{"text": text, "delivery": "queue"}, nil)
	if sessionGone(err) {
		return fmt.Errorf("%w: %w", err, provider.ErrSessionNotFound)
	}
	return err
}

// interrupt stops the session without resuming queued input. An idle session answers
// {interrupted:false}, which is no error; OpenCode also removes the pending permissions.
func (v v2) interrupt(ctx context.Context, sid string) error {
	return v.c.call(ctx, "POST", "/api/session/"+url.PathEscape(sid)+"/interrupt?resume=false", nil, nil)
}

// createSession creates a session whose permission rules force the given actions, bound to
// dir through location.directory (Location.PublicRef, live-checked on 2.0.29) when dir is
// not "".
func (v v2) createSession(ctx context.Context, dir string, rules []Rule) (string, error) {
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
	body := map[string]any{"permissions": out}
	if dir != "" {
		body["location"] = map[string]string{"directory": dir}
	}
	if err := v.c.call(ctx, "POST", "/api/session", body, &r); err != nil {
		return "", err
	}
	return r.Data.ID, nil
}
