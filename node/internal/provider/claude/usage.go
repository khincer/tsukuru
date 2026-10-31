package claude

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"

	"tsukuru/node/internal/provider"
)

// maxCount caps a token count at 2^53, the largest integer a JSON number carries exactly.
const maxCount = 1 << 53

// usage reports a session's usage from its transcript, read-only, in one forward pass
// through the transcript line reader.
//
// The transcript carries a session-wide `cost-state` entry (top-level keys, schema recorded
// live): totalCostUSD, hasUnknownModelCost and modelUsage{<model>:{inputTokens, outputTokens,
// thinkingTokens, cacheReadInputTokens, cacheCreationInputTokens, ...}}. The counter carries
// over when a session is resumed (totalCostUSD never decreased across resumed runs), so the
// NEWEST entry is the session total; earlier entries are never summed. Tokens are summed
// over the models, cost is totalCostUSD as written (never estimated), and partial follows
// hasUnknownModelCost. A limit: two processes writing one session at the same time are
// unverified and may show less than was spent.
//
// Without a usable cost-state, the assistant message.usage objects are summed instead
// (source message_sum, no cost, never partial): one entry per message.id, a later line
// replacing an earlier one; sidechain entries count; a usage without an id counts once per
// line. A transcript with neither is a known session with no data (nil, nil). Only these
// keys are decoded, no message content, so none can reach the result
// or an error. Every field degrades alone: a wrong-typed, negative, fractional or over-2^53
// value is absent, never zero. The session must be a UUID with a transcript (else
// ErrSessionNotFound, before any file is opened); errors use fixed text.
func (s *sessionScan) usage(ctx context.Context, sid string) (*provider.Usage, error) {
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
	f, err := s.open(t.path)
	if err != nil {
		return nil, provider.ErrSessionNotFound
	}
	defer f.Close()

	var newest *costStateLine
	var sum messageSum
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
		var e costStateLine
		if over || json.Unmarshal(line, &e) != nil {
			continue
		}
		switch e.Type {
		case "cost-state":
			newest = &e
		case "assistant":
			sum.add(e.Message)
		}
	}
	if newest != nil {
		if u := newest.usage(); u != nil {
			return u, nil
		}
	}
	return sum.usage(), nil
}

// messageSum folds assistant message.usage: one entry per message.id (a later line replaces
// an earlier one, since lines sharing an id repeat the same usage); a usage object without a
// usable id is kept once per line and never merged.
type messageSum struct {
	byID  map[string]*provider.Usage
	loose []*provider.Usage
}

func (m *messageSum) add(raw json.RawMessage) {
	var msg assistantMessage
	if json.Unmarshal(raw, &msg) != nil {
		return
	}
	var keys map[string]json.RawMessage
	if json.Unmarshal(msg.Usage, &keys) != nil {
		return
	}
	u := &provider.Usage{}
	add(&u.InputTokens, keys["input_tokens"])
	add(&u.OutputTokens, keys["output_tokens"])
	add(&u.CacheReadTokens, keys["cache_read_input_tokens"])
	add(&u.CacheWriteTokens, keys["cache_creation_input_tokens"])
	var details map[string]json.RawMessage
	if json.Unmarshal(keys["output_tokens_details"], &details) == nil {
		add(&u.ReasoningTokens, details["thinking_tokens"])
	}
	var id string
	if json.Unmarshal(msg.ID, &id) != nil || id == "" {
		m.loose = append(m.loose, u)
		return
	}
	if m.byID == nil {
		m.byID = map[string]*provider.Usage{}
	}
	m.byID[id] = u
}

// usage is the message_sum result (no cost), or nil when no message reported a token count.
func (m *messageSum) usage() *provider.Usage {
	total := &provider.Usage{Source: "message_sum"}
	fold := func(u *provider.Usage) {
		plus(&total.InputTokens, u.InputTokens)
		plus(&total.OutputTokens, u.OutputTokens)
		plus(&total.ReasoningTokens, u.ReasoningTokens)
		plus(&total.CacheReadTokens, u.CacheReadTokens)
		plus(&total.CacheWriteTokens, u.CacheWriteTokens)
	}
	for _, u := range m.byID {
		fold(u)
	}
	for _, u := range m.loose {
		fold(u)
	}
	if total.InputTokens == nil && total.OutputTokens == nil && total.ReasoningTokens == nil &&
		total.CacheReadTokens == nil && total.CacheWriteTokens == nil {
		return nil
	}
	return total
}

// plus adds src to *dst when src is present, creating *dst on the first one.
func plus(dst **int64, src *int64) {
	if src == nil {
		return
	}
	if *dst == nil {
		*dst = new(int64)
	}
	**dst += *src
}

// costStateLine is the part of a cost-state entry that is read. The fields stay raw so that
// a wrong type in one degrades that field alone.
type costStateLine struct {
	Type    string          `json:"type"`
	Cost    json.RawMessage `json:"totalCostUSD"`
	Unknown json.RawMessage `json:"hasUnknownModelCost"`
	Models  json.RawMessage `json:"modelUsage"`
	Message json.RawMessage `json:"message"`
}

// assistantMessage is the part of an assistant message that is read: its id and usage.
type assistantMessage struct {
	ID    json.RawMessage `json:"id"`
	Usage json.RawMessage `json:"usage"`
}

// usage maps the entry, or nil when it reports nothing at all.
func (c *costStateLine) usage() *provider.Usage {
	u := &provider.Usage{Source: "session_total"}
	var unknown bool
	if json.Unmarshal(c.Unknown, &unknown) == nil {
		u.Partial = unknown
	}
	if f, ok := number(c.Cost); ok {
		u.CostUSD = &f
	}
	var models map[string]json.RawMessage
	if json.Unmarshal(c.Models, &models) != nil {
		models = nil
	}
	for _, m := range models {
		var keys map[string]json.RawMessage
		if json.Unmarshal(m, &keys) != nil {
			continue
		}
		add(&u.InputTokens, keys["inputTokens"])
		add(&u.OutputTokens, keys["outputTokens"])
		add(&u.ReasoningTokens, keys["thinkingTokens"])
		add(&u.CacheReadTokens, keys["cacheReadInputTokens"])
		add(&u.CacheWriteTokens, keys["cacheCreationInputTokens"])
	}
	if u.CostUSD == nil && u.InputTokens == nil && u.OutputTokens == nil && u.ReasoningTokens == nil &&
		u.CacheReadTokens == nil && u.CacheWriteTokens == nil {
		return nil
	}
	return u
}

// add adds raw to *dst when raw is a usable count, creating *dst on the first one.
func add(dst **int64, raw json.RawMessage) {
	n, ok := count(raw)
	if !ok {
		return
	}
	if *dst == nil {
		*dst = new(int64)
	}
	**dst += n
}

// number is raw as a non-negative JSON number; null, strings and the rest are not.
func number(raw json.RawMessage) (float64, bool) {
	var f *float64
	if json.Unmarshal(raw, &f) != nil || f == nil || *f < 0 || *f > maxCount {
		return 0, false
	}
	return *f, true
}

// count is raw as a whole, non-negative token count.
func count(raw json.RawMessage) (int64, bool) {
	f, ok := number(raw)
	if !ok || f != math.Trunc(f) {
		return 0, false
	}
	return int64(f), true
}
