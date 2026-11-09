package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"tsukuru/node/internal/provider"
)

// v1 is the OpenCode >= 1.18.33, < 2.0.0 backend: a thin delegation to the REST client.
// subscribe is promoted from the embedded client.
type v1 struct{ *client }

var _ backend = v1{}

// decode wraps the package decode: v1 frames carry no session id here and never ask
// for a resync.
func (v1) decode(frame string) (typ string, props json.RawMessage, sid string, resync bool) {
	typ, props = decode(frame)
	return typ, props, "", false
}

func (v1) idle() time.Duration { return idleDefault }

func (v v1) permissions(ctx context.Context, _ []string) ([]perm, error) { return v.Permissions(ctx) }

func (v v1) status(ctx context.Context) (map[string]struct{ Type string }, error) {
	return v.SessionStatus(ctx)
}

func (v v1) sessions(ctx context.Context) ([]provider.Session, error) { return v.Sessions(ctx) }

// lastRun is the error of the newest message when it is an assistant message with a
// non-null error. A 404 is returned as is; v1 never tracks run ids.
func (v v1) lastRun(ctx context.Context, sid string) (runOutcome, error) {
	msgs, err := v.Messages(ctx, sid)
	if err != nil {
		return runOutcome{}, err
	}
	return runOutcome{Err: lastError(msgs)}, nil
}

func (v v1) reply(ctx context.Context, sid, pid string, r provider.Reply) error {
	return v.ReplyPermission(ctx, sid, pid, r)
}

func (v v1) prompt(ctx context.Context, sid, text string) error { return v.SendPrompt(ctx, sid, text) }

func (v v1) interrupt(ctx context.Context, sid string) error { return v.Abort(ctx, sid) }

// messages is a placeholder until the OpenCode 1.x transcript mapping lands: it reports
// the capability as unsupported, which the API surfaces as a provider failure.
func (v1) messages(context.Context, string, int) ([]provider.Message, error) {
	return nil, fmt.Errorf("opencode: messages: %w", errors.ErrUnsupported)
}

// usage is unsupported on 1.x: no session total is read, and no request is made.
func (v1) usage(context.Context, string) (*provider.Usage, error) {
	return nil, fmt.Errorf("opencode: usage: %w", errors.ErrUnsupported)
}

func (v v1) createSession(ctx context.Context, dir string, rules []Rule) (string, error) {
	return v.CreateSession(ctx, dir, rules)
}

// lastError is the error of the last message when it is an assistant message with a
// non-null error, else nil. It never branches on the error's name.
func lastError(msgs []message) json.RawMessage {
	if len(msgs) == 0 {
		return nil
	}
	m := msgs[len(msgs)-1]
	if m.Info.Role != "assistant" || len(m.Info.Error) == 0 || string(m.Info.Error) == "null" {
		return nil
	}
	return m.Info.Error
}

// decode unwraps a plain {type,properties} or wrapped {payload:{type,properties}} frame.
func decode(data string) (typ string, props json.RawMessage) {
	var f struct {
		Type       string
		Properties json.RawMessage
		Payload    *struct {
			Type       string
			Properties json.RawMessage
		}
	}
	if json.Unmarshal([]byte(data), &f) != nil {
		return "", nil
	}
	if f.Payload != nil {
		return f.Payload.Type, f.Payload.Properties
	}
	return f.Type, f.Properties
}
