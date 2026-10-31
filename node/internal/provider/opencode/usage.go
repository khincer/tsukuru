package opencode

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"

	"tsukuru/node/internal/provider"
)

// usageBodyMax bounds the session body usage reads. A Session.Info is a few hundred bytes plus
// optional metadata and revert diffs; a body past this cap is an error, never a partial read.
const usageBodyMax = 1 << 20

// maxCount caps a token count at 2^53, the largest integer a JSON number carries exactly.
const maxCount = 1 << 53

// usage reads the session's totals from GET /api/session/{id} (session.get): cost and tokens of
// Session.Info, both provider-reported session totals. Only those two keys are decoded: no
// title, metadata, permission, revert or message text is read, so none can be retained or
// echoed. A field that is missing or not a non-negative number is absent; a reported 0 stays 0.
// A session the server does not have is provider.ErrSessionNotFound. Any other failure is a
// plain error whose text names the method, path and status only, never the body.
func (v v2) usage(ctx context.Context, sid string) (*provider.Usage, error) {
	path := "/api/session/" + url.PathEscape(sid)
	resp, err := v.c.send(ctx, v.c.rest, "GET", path, nil)
	if err != nil {
		if sessionGone(err) {
			return nil, fmt.Errorf("%w: %w", err, provider.ErrSessionNotFound)
		}
		return nil, err
	}
	defer resp.Body.Close()
	var r struct {
		Data *struct {
			Cost   json.RawMessage `json:"cost"`
			Tokens json.RawMessage `json:"tokens"`
		} `json:"data"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, usageBodyMax)).Decode(&r) != nil || r.Data == nil {
		return nil, fmt.Errorf("opencode: GET %s: not a session", path) // never the body or the decode error
	}
	u := &provider.Usage{Source: "session_total"}
	if f, ok := number(r.Data.Cost); ok {
		u.CostUSD = &f
	}
	tokens := keyed(r.Data.Tokens)
	cache := keyed(tokens["cache"])
	u.InputTokens, u.OutputTokens, u.ReasoningTokens = count(tokens["input"]), count(tokens["output"]), count(tokens["reasoning"])
	u.CacheReadTokens, u.CacheWriteTokens = count(cache["read"]), count(cache["write"])
	return u, nil
}

// keyed splits a JSON object into its raw members; anything else has none.
func keyed(raw json.RawMessage) map[string]json.RawMessage {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return nil
	}
	return m
}

// number is raw as a non-negative JSON number; null, strings and the rest are not.
func number(raw json.RawMessage) (float64, bool) {
	var f *float64
	if json.Unmarshal(raw, &f) != nil || f == nil || *f < 0 || *f > maxCount {
		return 0, false
	}
	return *f, true
}

// count is raw as a token count, or nil when it is not a usable number.
func count(raw json.RawMessage) *int64 {
	f, ok := number(raw)
	if !ok {
		return nil
	}
	n := int64(f)
	return &n
}
