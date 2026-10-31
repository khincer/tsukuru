package claude

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"tsukuru/node/internal/provider"
)

// These tests read hand-built transcripts (placeholder text, the recorded cost-state
// key names) from temp directories and start no child, so they run on every OS.

const planted = "PLANTED-SECRET-do-not-leak"

type models map[string]map[string]any

// model is one modelUsage entry: only the recorded token keys.
func model(in, out, think, cacheRead, cacheWrite any) map[string]any {
	return map[string]any{
		"inputTokens": in, "outputTokens": out, "thinkingTokens": think,
		"cacheReadInputTokens": cacheRead, "cacheCreationInputTokens": cacheWrite,
		"costUSD": 0.01,
	}
}

// costState is a cost-state entry with the recorded top-level keys.
func costState(t *testing.T, cost any, unknown any, mu any) string {
	t.Helper()
	return jsonLine(t, map[string]any{
		"type": "cost-state", "totalCostUSD": cost, "hasUnknownModelCost": unknown,
		"modelUsage": mu, "totalDuration": 10, "startTime": 1,
	})
}

func usageOf(t *testing.T, s *sessionScan) *provider.Usage {
	t.Helper()
	u, err := s.usage(context.Background(), fxA)
	if err != nil {
		t.Fatalf("usage: %v", err)
	}
	return u
}

func i64(p *int64) string {
	if p == nil {
		return "absent"
	}
	return strconv.FormatInt(*p, 10)
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

// tokens renders the five token fields in a fixed order, "absent" for a missing one.
func tokens(u *provider.Usage) string {
	return strings.Join([]string{
		i64(u.InputTokens), i64(u.OutputTokens), i64(u.ReasoningTokens),
		i64(u.CacheReadTokens), i64(u.CacheWriteTokens),
	}, " ")
}

func TestClaudeUsageUnknownSessionNotFound(t *testing.T) {
	s, rec := msgRoot(t, costState(t, 1.5, false, models{"m": model(1, 2, 3, 4, 5)}))
	u, err := s.usage(context.Background(), sidUnknown)
	if u != nil || !errors.Is(err, provider.ErrSessionNotFound) {
		t.Fatalf("usage = %+v, %v; want nil and ErrSessionNotFound", u, err)
	}
	for _, p := range rec.paths {
		if strings.Contains(p, sidUnknown) {
			t.Fatalf("opened %q for an unknown session", p)
		}
	}
	// Unreadable file and a missing projects directory behave the same, with fixed text.
	rec.fail[fxA+".jsonl"] = true
	if _, err := s.usage(context.Background(), fxA); !errors.Is(err, provider.ErrSessionNotFound) || strings.Contains(err.Error(), fxA) {
		t.Fatalf("unreadable: %v; want ErrSessionNotFound without the id", err)
	}
	empty, _ := scanFor(t.TempDir())
	if _, err := empty.usage(context.Background(), fxA); !errors.Is(err, provider.ErrSessionNotFound) {
		t.Fatalf("no projects dir: %v; want ErrSessionNotFound", err)
	}
}

func TestClaudeUsageBadUUIDRejected(t *testing.T) {
	s, rec := msgRoot(t, costState(t, 1.5, false, models{"m": model(1, 2, 3, 4, 5)}))
	for _, sid := range []string{"", "../etc/passwd", "*", fxA + "/..", strings.ToUpper(fxA) + "x"} {
		if u, err := s.usage(context.Background(), sid); u != nil || !errors.Is(err, provider.ErrSessionNotFound) {
			t.Errorf("usage(%q) = %+v, %v; want nil and ErrSessionNotFound", sid, u, err)
		}
	}
	if len(rec.paths) != 0 {
		t.Fatalf("opened %v for a bad id", rec.paths)
	}

	// A traversal id that would resolve to a real file under projects/ is still refused.
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "projects", "proj-a", fxA+".jsonl"), "")
	writeFile(t, filepath.Join(root, "projects", "escape.jsonl"), costState(t, 1.0, false, models{"m": model(1, 2, 3, 4, 5)}))
	s2, rec2 := scanFor(root)
	if u, err := s2.usage(context.Background(), "../escape"); u != nil || !errors.Is(err, provider.ErrSessionNotFound) || len(rec2.paths) != 0 {
		t.Fatalf("traversal id: usage = %+v, %v, opened %v; want nil, ErrSessionNotFound, nothing opened", u, err, rec2.paths)
	}
}

func TestClaudeUsageCancelledCtx(t *testing.T) {
	s, rec := msgRoot(t, costState(t, 1.5, false, models{"m": model(1, 2, 3, 4, 5)}))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	u, err := s.usage(ctx, fxA)
	if u != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("usage = %+v, %v; want nil and context.Canceled", u, err)
	}
	if len(rec.paths) != 0 {
		t.Fatalf("opened %v with a cancelled context", rec.paths)
	}
}

// An existing transcript with nothing to report is a known session with no data.
func TestClaudeUsageEmptyTranscriptIsNilNil(t *testing.T) {
	s, _ := msgRoot(t)
	if u, err := s.usage(context.Background(), fxA); u != nil || err != nil {
		t.Fatalf("usage = %+v, %v; want nil, nil", u, err)
	}
}

func TestClaudeUsageNewestCostStateWinsNotSum(t *testing.T) {
	// The counter carries over on resume, so the newest entry is the session total. Earlier
	// entries are never summed, and an earlier larger value never wins.
	s, _ := msgRoot(t,
		costState(t, 1.0, false, models{"m": model(100, 10, 1, 5, 2)}),
		costState(t, 9.0, true, models{"m": model(900, 90, 9, 50, 20)}),
		jsonLine(t, map[string]any{"type": "attachment", "pad": "x"}),
		costState(t, 3.5, false, models{"m": model(300, 30, 3, 15, 6)}),
	)
	u := usageOf(t, s)
	if u == nil {
		t.Fatal("usage = nil; want the newest cost-state")
	}
	if u.CostUSD == nil || *u.CostUSD != 3.5 {
		t.Errorf("cost = %v, want 3.5 (newest, not summed, not the larger earlier one)", u.CostUSD)
	}
	if got := tokens(u); got != "300 30 3 15 6" {
		t.Errorf("tokens = %q, want %q", got, "300 30 3 15 6")
	}
	if u.Partial {
		t.Error("partial = true; the newest entry has hasUnknownModelCost false")
	}
}

func TestClaudeUsagePartialFollowsHasUnknownModelCost(t *testing.T) {
	for name, tc := range map[string]struct {
		flag any
		want bool
	}{"true": {true, true}, "false": {false, false}, "absent": {nil, false}, "string": {"true", false}} {
		line := costState(t, 2.0, tc.flag, models{"m": model(1, 1, 1, 1, 1)})
		if tc.flag == nil {
			line = jsonLine(t, map[string]any{"type": "cost-state", "totalCostUSD": 2.0, "modelUsage": models{"m": model(1, 1, 1, 1, 1)}})
		}
		s, _ := msgRoot(t, line)
		u := usageOf(t, s)
		if u == nil || u.Partial != tc.want {
			t.Errorf("%s: usage = %+v, want partial=%v", name, u, tc.want)
		}
	}
}

func TestClaudeUsageSumsAcrossModels(t *testing.T) {
	s, _ := msgRoot(t, costState(t, 0.75, false, models{
		"model-a": model(1000, 200, 50, 300, 40),
		"model-b": model(10, 20, 5, 30, 4),
	}))
	u := usageOf(t, s)
	if u == nil {
		t.Fatal("usage = nil")
	}
	// thinkingTokens -> reasoning, cacheCreationInputTokens -> cache_write.
	if got := tokens(u); got != "1010 220 55 330 44" {
		t.Errorf("tokens = %q, want %q", got, "1010 220 55 330 44")
	}
}

func TestClaudeUsageSourceSessionTotal(t *testing.T) {
	s, _ := msgRoot(t, costState(t, 0, false, models{"m": model(0, 0, 0, 0, 0)}))
	u := usageOf(t, s)
	if u == nil || u.Source != "session_total" {
		t.Fatalf("usage = %+v, want source session_total", u)
	}
	// A reported zero stays zero.
	if u.CostUSD == nil || *u.CostUSD != 0 || tokens(u) != "0 0 0 0 0" {
		t.Errorf("zeros: cost=%v tokens=%q; want reported zeros", u.CostUSD, tokens(u))
	}
}

func TestClaudeUsageCostStateBeatsMessageUsage(t *testing.T) {
	asst := jsonLine(t, map[string]any{
		"type": "assistant", "sessionId": fxA, "uuid": "u1", "isSidechain": false,
		"message": map[string]any{"id": "msg_1", "role": "assistant", "content": []any{text("placeholder")},
			"usage": map[string]any{"input_tokens": 777777, "output_tokens": 888888}},
	})
	s, _ := msgRoot(t, asst, costState(t, 0.5, false, models{"m": model(11, 22, 33, 44, 55)}), asst)
	u := usageOf(t, s)
	if u == nil || tokens(u) != "11 22 33 44 55" || u.Source != "session_total" {
		t.Fatalf("usage = %+v tokens=%q; want the cost-state totals", u, func() string {
			if u == nil {
				return ""
			}
			return tokens(u)
		}())
	}
}

func TestClaudeUsageBadShapesDegradePerField(t *testing.T) {
	good := model(100, 10, 1, 5, 2)
	cases := map[string]struct {
		line       string
		wantCost   string
		wantTokens string
	}{
		"string cost":               {costState(t, "0.5", false, models{"m": good}), "absent", "100 10 1 5 2"},
		"null cost":                 {costState(t, nil, false, models{"m": good}), "absent", "100 10 1 5 2"},
		"negative cost":             {costState(t, -1.0, false, models{"m": good}), "absent", "100 10 1 5 2"},
		"modelUsage array":          {costState(t, 0.5, false, []any{good}), "0.5", "absent absent absent absent absent"},
		"modelUsage string":         {costState(t, 0.5, false, "oops"), "0.5", "absent absent absent absent absent"},
		"model not an object":       {costState(t, 0.5, false, map[string]any{"m": "oops", "n": good}), "0.5", "100 10 1 5 2"},
		"negative tokens":           {costState(t, 0.5, false, models{"m": model(-1, 10, 1, 5, 2)}), "0.5", "absent 10 1 5 2"},
		"fractional tokens":         {costState(t, 0.5, false, models{"m": model(1.5, 10, 1, 5, 2)}), "0.5", "absent 10 1 5 2"},
		"string tokens":             {costState(t, 0.5, false, models{"m": model("100", 10, nil, 5, 2)}), "0.5", "absent 10 absent 5 2"},
		"too large tokens":          {costState(t, 0.5, false, models{"m": model(1e300, 10, 1, 5, 2)}), "0.5", "absent 10 1 5 2"},
		"one model bad, other kept": {costState(t, 0.5, false, models{"a": model(-1, 10, 1, 5, 2), "b": model(7, 1, 1, 1, 1)}), "0.5", "7 11 2 6 3"},
	}
	for name, c := range cases {
		s, _ := msgRoot(t, c.line)
		u := usageOf(t, s)
		if u == nil {
			t.Errorf("%s: usage = nil", name)
			continue
		}
		cost := "absent"
		if u.CostUSD != nil {
			cost = strings.TrimSpace(string(mustJSON(*u.CostUSD)))
		}
		if cost != c.wantCost || tokens(u) != c.wantTokens {
			t.Errorf("%s: cost=%s tokens=%q; want cost=%s tokens=%q", name, cost, tokens(u), c.wantCost, c.wantTokens)
		}
	}
}

func TestClaudeUsageGarbageLineSkipped(t *testing.T) {
	s, _ := msgRoot(t,
		costState(t, 1.0, false, models{"m": model(1, 2, 3, 4, 5)}),
		"{\"type\":\"cost-state\",\"totalCostUSD\":99,\"modelUsage\":{\"m\":{\"inputTokens\":9\n",
		"not json at all\n\n",
		"[1,2,3]\n",
		"{\"type\":7,\"totalCostUSD\":99}\n",
	)
	u := usageOf(t, s)
	if u == nil || u.CostUSD == nil || *u.CostUSD != 1.0 || tokens(u) != "1 2 3 4 5" {
		t.Fatalf("usage = %+v; want the one well-formed cost-state", u)
	}
}

func TestClaudeUsageOverlongLineSkipped(t *testing.T) {
	huge := "{\"type\":\"cost-state\",\"totalCostUSD\":99,\"pad\":\"" + planted + strings.Repeat("x", DefaultMaxLine) + "\"}\n"
	s, _ := msgRoot(t,
		costState(t, 1.0, false, models{"m": model(1, 2, 3, 4, 5)}),
		huge,
	)
	u := usageOf(t, s)
	if u == nil || u.CostUSD == nil || *u.CostUSD != 1.0 {
		t.Fatalf("usage = %+v; want the earlier cost-state (the oversized line is skipped)", u)
	}
}

func TestClaudeUsageNoUsageKeysIsNil(t *testing.T) {
	s, _ := msgRoot(t,
		userLine(t, "u1", 1, "placeholder prompt", nil),
		asstLine(t, "msg_1", "u2", 2, text("placeholder reply")),
		typed(t, "system"),
		jsonLine(t, map[string]any{"type": "cost-state", "startTime": 1}), // no cost, no models
	)
	if u, err := s.usage(context.Background(), fxA); u != nil || err != nil {
		t.Fatalf("usage = %+v, %v; want nil, nil", u, err)
	}
}

// No content key is decoded: a secret planted in message text and tool output never reaches
// the result or an error.
func TestClaudeUsageNeverRetainsContent(t *testing.T) {
	s, _ := msgRoot(t,
		userLine(t, "u1", 1, planted+" prompt", nil),
		asstLine(t, "msg_1", "u2", 2, text(planted+" reply"), map[string]any{
			"type": "tool_use", "id": "t1", "name": "Bash", "input": map[string]any{"command": planted},
		}),
		userLine(t, "u3", 3, []any{map[string]any{"type": "tool_result", "tool_use_id": "t1", "content": planted}}, nil),
		costState(t, 0.5, false, models{"m": model(1, 2, 3, 4, 5)}),
	)
	u, err := s.usage(context.Background(), fxA)
	if err != nil || u == nil {
		t.Fatalf("usage = %+v, %v", u, err)
	}
	if b := mustJSON(u); strings.Contains(string(b), planted) {
		t.Fatalf("result carries transcript text: %s", b)
	}
	s2, rec := msgRoot(t, planted)
	rec.fail[fxA+".jsonl"] = true
	if _, err := s2.usage(context.Background(), fxA); err == nil || strings.Contains(err.Error(), planted) {
		t.Fatalf("error = %v; want fixed text", err)
	}
}
