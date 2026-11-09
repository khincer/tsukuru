package opencode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"time"

	"tsukuru/node/internal/provider"
)

const (
	basicUser   = "opencode"
	restTimeout = 10 * time.Second
)

// Rule is one per-session permission rule (permission, pattern, action allow|deny|ask).
type Rule struct {
	Permission string `json:"permission"`
	Pattern    string `json:"pattern"`
	Action     string `json:"action"`
}

type health struct {
	Healthy bool   `json:"healthy"`
	Version string `json:"version"`
}

// client is the hand-written OpenCode REST client. Basic auth is set per request
// and never put in a URL; errors carry method, path, status and _tag only.
type client struct {
	base, password string
	tr             *http.Transport
	rest, stream   *http.Client // stream has no timeout
}

func newClient(base, password string) *client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DisableCompression = true
	return &client{base: base, password: password, tr: tr,
		rest: &http.Client{Transport: tr, Timeout: restTimeout}, stream: &http.Client{Transport: tr}}
}

// send issues one request and returns the response when its status is 2xx.
func (c *client) send(ctx context.Context, hc *http.Client, method, path string, body any) (*http.Response, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rd)
	if err != nil {
		return nil, fmt.Errorf("opencode: %s %s: %w", method, path, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.password != "" {
		req.SetBasicAuth(basicUser, c.password)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("opencode: %s %s: %w", method, path, err)
	}
	if resp.StatusCode/100 != 2 {
		defer resp.Body.Close()
		return nil, statusErr(method, path, resp)
	}
	return resp, nil
}

// errNotFound marks a 404 other than a lost permission race.
var errNotFound = errors.New("not found")

// errUnauthorized marks a 401: the credential is missing or wrong.
var errUnauthorized = errors.New("unauthorized")

// statusError is a non-2xx reply: the code and the body's _tag classify it, the text carries
// only method, path, status and tag. It matches errNotFound (404 but a lost permission race),
// errUnauthorized (401) and, for PermissionNotFoundError, unwraps to ErrAlreadyResolved.
type statusError struct {
	msg  string
	Code int
	Tag  string
}

func (e *statusError) Error() string { return e.msg }

func (e *statusError) Is(target error) bool {
	switch target {
	case errNotFound:
		return e.Code == http.StatusNotFound && e.Tag != "PermissionNotFoundError"
	case errUnauthorized:
		return e.Code == http.StatusUnauthorized
	}
	return false
}

func (e *statusError) Unwrap() error {
	if e.Code == http.StatusNotFound && e.Tag == "PermissionNotFoundError" {
		return provider.ErrAlreadyResolved
	}
	return nil
}

// sessionGone reports that the server no longer has the session (404 SessionNotFoundError).
// A 404 LocationNotFoundError names a missing directory, not a missing session.
func sessionGone(err error) bool {
	var se *statusError
	return errors.As(err, &se) && se.Code == http.StatusNotFound && se.Tag == "SessionNotFoundError"
}

// statusErr never includes headers or bodies, only status and the body's _tag.
func statusErr(method, path string, resp *http.Response) error {
	var b struct {
		Tag string `json:"_tag"`
	}
	json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&b) // untagged body: Tag stays empty
	e := &statusError{msg: fmt.Sprintf("opencode: %s %s: status %d", method, path, resp.StatusCode), Code: resp.StatusCode, Tag: b.Tag}
	if b.Tag != "" {
		e.msg += " (" + b.Tag + ")"
	}
	if e.Unwrap() != nil {
		e.msg += ": " + e.Unwrap().Error()
	}
	return e
}

// call is a REST request that decodes a JSON response into out (when non-nil).
func (c *client) call(ctx context.Context, method, path string, body, out any) error {
	resp, err := c.send(ctx, c.rest, method, path, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		io.Copy(io.Discard, resp.Body)
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("opencode: %s %s: decode: %w", method, path, err)
	}
	return nil
}

// Health decodes GET /global/health. A body that is not health JSON with a version is
// OpenCode 2.x (its web UI answers here) or not OpenCode at all. The error names only the
// media type: never the body, the decode error or any header value.
func (c *client) Health(ctx context.Context) (h health, err error) {
	resp, err := c.send(ctx, c.rest, "GET", "/global/health", nil)
	if err != nil {
		return h, err
	}
	defer resp.Body.Close()
	if json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&h) != nil || h.Version == "" {
		mt, _, perr := mime.ParseMediaType(resp.Header.Get("Content-Type"))
		if perr != nil {
			mt = "no content type"
		}
		return health{}, &notV1HealthError{fmt.Sprintf("opencode: GET /global/health did not return OpenCode 1.x health JSON (got %s), so the server is OpenCode 2.x or not OpenCode", mt)}
	}
	return h, nil
}

// errNotV1Health marks a 2xx /global/health reply that is not 1.x health JSON.
var errNotV1Health = errors.New("not 1.x health JSON")

type notV1HealthError struct{ msg string }

func (e *notV1HealthError) Error() string        { return e.msg }
func (e *notV1HealthError) Is(target error) bool { return target == errNotV1Health }

// info decodes GET /api/info, the 2.x server description. A body that is not JSON with a
// version is not OpenCode 2.x; the error names no body.
func (c *client) info(ctx context.Context) (string, error) {
	resp, err := c.send(ctx, c.rest, "GET", "/api/info", nil)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var i struct {
		Version string `json:"version"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&i) != nil || i.Version == "" {
		return "", errNotOpenCode
	}
	return i.Version, nil
}

// errNotOpenCode marks an /api/info reply that does not describe an OpenCode 2.x server.
var errNotOpenCode = errors.New("opencode: GET /api/info did not return OpenCode 2.x server info")

func (c *client) ReplyPermission(ctx context.Context, sid, pid string, r provider.Reply) error {
	return c.call(ctx, "POST", "/permission/"+url.PathEscape(pid)+"/reply", map[string]string{"reply": string(r)}, nil)
}

func (c *client) SendPrompt(ctx context.Context, sid, text string) error {
	body := map[string]any{"parts": []map[string]string{{"type": "text", "text": text}}}
	return c.call(ctx, "POST", "/session/"+url.PathEscape(sid)+"/prompt_async", body, nil)
}

func (c *client) Abort(ctx context.Context, sid string) error {
	return c.call(ctx, "POST", "/session/"+url.PathEscape(sid)+"/abort", nil, nil)
}

// CreateSession creates a session whose permission rules force the given actions, scoped to
// dir by the directory query parameter when dir is not "" (OpenCode 1.x scopes requests that
// way; unverified live for session creation). The error then names the path with its query,
// so a caller that passes a folder must not surface it.
func (c *client) CreateSession(ctx context.Context, dir string, rules []Rule) (string, error) {
	var s struct {
		ID string `json:"id"`
	}
	if rules == nil {
		rules = []Rule{}
	}
	path := "/session"
	if dir != "" {
		path += "?directory=" + url.QueryEscape(dir)
	}
	err := c.call(ctx, "POST", path, map[string]any{"permission": rules}, &s)
	return s.ID, err
}

// Sessions lists the sessions (GET /session, no scoping params: OpenCode picks its
// default instance, unverified).
func (c *client) Sessions(ctx context.Context) ([]provider.Session, error) {
	var raw []struct {
		ID        string `json:"id"`
		ProjectID string `json:"projectID"`
		Directory string `json:"directory"`
		Title     string `json:"title"`
		Time      struct {
			Updated int64 `json:"updated"`
		} `json:"time"`
	}
	if err := c.call(ctx, "GET", "/session", nil, &raw); err != nil {
		return nil, err
	}
	out := make([]provider.Session, len(raw))
	for i, s := range raw {
		out[i] = provider.Session{ID: s.ID, ProjectID: s.ProjectID, Directory: s.Directory, Title: s.Title, Updated: s.Time.Updated}
	}
	return out, nil
}

// subscribe opens GET /event; the caller closes the body. It has no timeout.
func (c *client) subscribe(ctx context.Context) (io.ReadCloser, error) {
	resp, err := c.send(ctx, c.stream, "GET", "/event", nil)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// Permissions lists the unresolved permission requests (GET /permission).
func (c *client) Permissions(ctx context.Context) (perms []perm, err error) {
	return perms, c.call(ctx, "GET", "/permission", nil, &perms)
}

type message struct {
	Info struct {
		Role  string          `json:"role"`
		Error json.RawMessage `json:"error"`
	} `json:"info"`
}

// Messages lists a session's messages, oldest first (GET /session/{id}/message).
func (c *client) Messages(ctx context.Context, sid string) (msgs []message, err error) {
	return msgs, c.call(ctx, "GET", "/session/"+url.PathEscape(sid)+"/message", nil, &msgs)
}

// SessionStatus returns the status of every non-idle session (GET /session/status).
func (c *client) SessionStatus(ctx context.Context) (st map[string]struct{ Type string }, err error) {
	return st, c.call(ctx, "GET", "/session/status", nil, &st)
}
