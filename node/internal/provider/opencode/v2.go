package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"tsukuru/node/internal/provider"
)

// idleV2 is the provisional silence limit of a v2 stream: the heartbeat interval is not
// known yet, so it is deliberately longer than v1's and is set from the live check.
const idleV2 = 120 * time.Second

// v2 is the OpenCode >= 2.0.29, < 3.0.0 backend. Every operation is a stub until its slice
// lands; the type exists so the backend seam is complete and v2 stays unreachable on main.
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

func (v2) permissions(context.Context) ([]perm, error) { return nil, v2Stub("permissions") }

func (v2) status(context.Context) (map[string]struct{ Type string }, error) {
	return nil, v2Stub("status")
}

func (v2) sessions(context.Context) ([]provider.Session, error) { return nil, v2Stub("sessions") }

func (v2) lastRun(context.Context, string) (runOutcome, error) {
	return runOutcome{}, v2Stub("lastRun")
}

func (v2) reply(context.Context, string, string, provider.Reply) error { return v2Stub("reply") }

func (v2) prompt(context.Context, string, string) error { return v2Stub("prompt") }

func (v2) interrupt(context.Context, string) error { return v2Stub("interrupt") }

func (v2) messages(context.Context, string, int) ([]provider.Message, error) {
	return nil, v2Stub("messages")
}

func (v2) createSession(context.Context, []Rule) (string, error) {
	return "", v2Stub("createSession")
}
