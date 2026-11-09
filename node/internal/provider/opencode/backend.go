package opencode

import (
	"context"
	"encoding/json"
	"io"
	"time"

	"tsukuru/node/internal/provider"
)

// backend is the version-specific half of the adapter: the HTTP routes and wire shapes
// of one OpenCode major version. The pump, tracker, backoff and stamping stay shared.
type backend interface {
	subscribe(ctx context.Context) (io.ReadCloser, error)
	// decode unwraps one SSE frame into the type and properties the tracker parses;
	// sid is the session the frame names (best effort) and resync asks for a REST resync.
	decode(frame string) (typ string, props json.RawMessage, sid string, resync bool)
	idle() time.Duration // silence on the stream for this long forces a reconnect
	// permissions lists the unresolved requests of the given sessions. v1 ignores sids (its
	// list is global). v2 asks each session; a nil sids means every active session, an empty
	// non-nil one means none.
	permissions(ctx context.Context, sids []string) ([]perm, error)
	status(ctx context.Context) (map[string]struct{ Type string }, error)
	sessions(ctx context.Context) ([]provider.Session, error)
	lastRun(ctx context.Context, sid string) (runOutcome, error)
	reply(ctx context.Context, sid, pid string, r provider.Reply) error
	prompt(ctx context.Context, sid, text string) error
	interrupt(ctx context.Context, sid string) error
	messages(ctx context.Context, sid string, limit int) ([]provider.Message, error)
	// createSession creates a session with the given rules, bound to dir when it is not "".
	createSession(ctx context.Context, dir string, rules []Rule) (string, error)
	// usage reads the session's provider-reported totals. A backend without them returns
	// errors.ErrUnsupported without any request.
	usage(ctx context.Context, sid string) (*provider.Usage, error)
}

// runOutcome is the outcome of a session's newest message. ID identifies the finished run
// (empty for v1, which does not track runs); Err is its error, nil when it succeeded.
type runOutcome struct {
	ID  string
	Err json.RawMessage
}

// perm is one unresolved permission request.
type perm struct {
	ID        string `json:"id"`
	SessionID string `json:"sessionID"`
	// Raw is the request exactly as the server sent it (v2 only); it is never serialized.
	Raw json.RawMessage `json:"-"`
}
