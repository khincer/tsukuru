package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"tsukuru/node/internal/events"
	"tsukuru/node/internal/provider"
)

// ErrNoProvider is returned (wrapped; use errors.Is) by CreateSessionKeyed when the named
// provider cannot start a session now: not configured, unavailable, or without the
// capability. Nothing was written and no provider was called.
var ErrNoProvider = errors.New("commands: provider cannot start a session")

// errNoSessionID is a creation that reported success without a session id.
var errNoSessionID = errors.New("provider: no session id returned")

// creator is what a provider of several members offers to start a session on one of them;
// *provider.Router is one.
type creator interface {
	CreateSessionOn(ctx context.Context, name, dir, prompt string) (string, error)
}

// promptPayload is NodePromptPayload: Project is set only on the first prompt of a session the
// Node created, and names the Tsukuru project it was created in.
type promptPayload struct {
	SessionID      string `json:"session_id"`
	Text           string `json:"text"`
	Project        string `json:"project,omitempty"`
	IdempotencyKey string `json:"idempotency_key,omitempty"`
}

// CreateSessionKeyed starts a session on provider name working in dir, with prompt as its
// first message, and records that prompt as the node.prompt row of the new session (project
// set to projectID, the Tsukuru project the caller resolved dir from). mu is held across the
// provider call, like Prompt, so the new session's events are ingested after its row.
//
// A non-empty key already stored by a creation with the same provider, project and prompt
// replays: nothing is written, the provider is not called, the stored session id comes back
// with replayed=true and a failure the first call recorded is ErrProvider again. Any other
// stored row is ErrIdempotencyConflict. A provider that is not a creator (not a Router) or
// that refuses the name is ErrNoProvider. A creation that yields no session is ErrProvider
// and writes nothing, so the key stays unused and a retry creates. A session that exists
// although its prompt failed is recorded, its failure added as node.error citing the row,
// and returned with ErrProvider.
func (s *Service) CreateSessionKeyed(ctx context.Context, key, name, projectID, dir, prompt string) (sessionID string, replayed bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	origin, replayed, err := s.replay(ctx, key, "node.prompt", func(e events.Event) bool {
		var p promptPayload
		return e.Provider == name && json.Unmarshal(e.Payload, &p) == nil && p.Project == projectID && p.Text == prompt
	})
	if err != nil {
		return "", false, err
	}
	if replayed {
		return origin.SessionID, true, s.opOutcome(ctx, origin)
	}
	c, ok := s.prov.(creator)
	if !ok {
		return "", false, ErrNoProvider
	}
	var id string
	cerr := s.callProvider(ctx, func(cc context.Context) error {
		var err error
		id, err = c.CreateSessionOn(cc, name, dir, prompt)
		return err
	})
	if errors.Is(cerr, provider.ErrUnavailable) && id == "" {
		return "", false, fmt.Errorf("%w: %w", ErrNoProvider, cerr)
	}
	if id == "" {
		if cerr == nil {
			cerr = errNoSessionID
		}
		return "", false, fmt.Errorf("%w: %w", ErrProvider, cerr)
	}
	// Resolved before any write and never inside a transaction (one connection).
	proj, err := s.store.SessionProject(ctx, id)
	if err != nil {
		return id, false, err
	}
	op := newID("op-")
	seq, err := s.append(ctx, nil, "node.prompt", s.ownerOf(id), proj, id, op, 0,
		promptPayload{SessionID: id, Text: prompt, Project: projectID, IdempotencyKey: key})
	if err != nil {
		return id, false, err
	}
	if cerr != nil {
		return id, false, s.providerFailed(ctx, "prompt", proj, id, op, seq, cerr)
	}
	return id, false, nil
}
