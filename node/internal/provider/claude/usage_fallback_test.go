package claude

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

// Hand-built assistant entries (placeholder text, the recorded message.usage key names).

// usageObj is a recorded message.usage object.
func usageObj(in, out, think, cacheRead, cacheWrite any) map[string]any {
	return map[string]any{
		"input_tokens": in, "output_tokens": out,
		"cache_read_input_tokens": cacheRead, "cache_creation_input_tokens": cacheWrite,
		"output_tokens_details": map[string]any{"thinking_tokens": think},
	}
}

// usageLine is an assistant entry; id "" omits message.id, a nil usage omits message.usage.
func usageLine(t *testing.T, id, uuid string, sidechain bool, usage any) string {
	t.Helper()
	msg := map[string]any{"role": "assistant", "content": []any{text("placeholder reply")}}
	if id != "" {
		msg["id"] = id
	}
	if usage != nil {
		msg["usage"] = usage
	}
	return jsonLine(t, map[string]any{
		"type": "assistant", "sessionId": fxA, "uuid": uuid, "isSidechain": sidechain,
		"timestamp": tsAt(1), "message": msg,
	})
}

func TestClaudeUsageFallbackSumsDedupedByMessageID(t *testing.T) {
	s, _ := msgRoot(t,
		usageLine(t, "msg_1", "u1", false, usageObj(10, 5, 1, 100, 20)),
		usageLine(t, "msg_1", "u2", false, usageObj(10, 5, 1, 100, 20)), // same message, repeated
		usageLine(t, "msg_2", "u3", false, usageObj(7, 3, 2, 50, 4)),
	)
	u := usageOf(t, s)
	if u == nil {
		t.Fatal("usage = nil; want the summed message usage")
	}
	if tokens(u) != "17 8 3 150 24" || u.Source != "message_sum" || u.CostUSD != nil || u.Partial {
		t.Errorf("usage = %+v tokens=%q; want 17 8 3 150 24, message_sum, no cost, not partial", u, tokens(u))
	}
}

func TestClaudeUsageFallbackLaterLineOverwritesEarlier(t *testing.T) {
	s, _ := msgRoot(t,
		usageLine(t, "msg_1", "u1", false, usageObj(1, 1, 0, 0, 0)),
		usageLine(t, "msg_1", "u2", false, usageObj(9, 4, 0, 0, 0)),
	)
	u := usageOf(t, s)
	if u == nil || tokens(u) != "9 4 0 0 0" {
		t.Fatalf("usage = %+v; want the later line to win", u)
	}
}

func TestClaudeUsageFallbackCountsSidechain(t *testing.T) {
	s, _ := msgRoot(t,
		usageLine(t, "msg_1", "u1", false, usageObj(10, 5, 0, 0, 0)),
		usageLine(t, "msg_2", "u2", true, usageObj(7, 3, 0, 0, 0)),
	)
	u := usageOf(t, s)
	if u == nil || tokens(u) != "17 8 0 0 0" {
		t.Fatalf("usage = %+v; want the sidechain entry counted", u)
	}
}

func TestClaudeUsageUsageWithoutMessageIDCountedOncePerLineNeverMerged(t *testing.T) {
	s, _ := msgRoot(t,
		usageLine(t, "", "u1", false, usageObj(4, 1, 0, 0, 0)),
		usageLine(t, "", "u2", false, usageObj(4, 1, 0, 0, 0)), // identical, still a separate message
		usageLine(t, "msg_1", "u3", false, usageObj(2, 2, 0, 0, 0)),
	)
	u := usageOf(t, s)
	if u == nil || tokens(u) != "10 4 0 0 0" {
		t.Fatalf("usage = %+v; want 4+4+2 in and 1+1+2 out", u)
	}
}

func TestClaudeUsageFallbackKeysMapping(t *testing.T) {
	s, _ := msgRoot(t, usageLine(t, "msg_1", "u1", false, map[string]any{
		"input_tokens": 1, "output_tokens": 2, "cache_read_input_tokens": 3,
		"cache_creation_input_tokens": 4, "output_tokens_details": map[string]any{"thinking_tokens": 5},
	}))
	u := usageOf(t, s)
	if u == nil || tokens(u) != "1 2 5 3 4" {
		t.Fatalf("usage = %+v; want in=1 out=2 reasoning=5 cache_read=3 cache_write=4", u)
	}
}

func TestClaudeUsageFallbackBadShapesDegradePerField(t *testing.T) {
	cases := map[string]struct {
		usage any
		want  string
	}{
		"string input":         {map[string]any{"input_tokens": "9", "output_tokens": 2}, "absent 2 absent absent absent"},
		"negative output":      {map[string]any{"input_tokens": 9, "output_tokens": -2}, "9 absent absent absent absent"},
		"fractional cache":     {map[string]any{"input_tokens": 9, "cache_read_input_tokens": 1.5}, "9 absent absent absent absent"},
		"details not object":   {map[string]any{"input_tokens": 9, "output_tokens_details": "x"}, "9 absent absent absent absent"},
		"thinking missing":     {map[string]any{"input_tokens": 9, "output_tokens_details": map[string]any{}}, "9 absent absent absent absent"},
		"usage is an array":    {[]any{1}, ""},
		"usage is a string":    {"oops", ""},
		"usage without tokens": {map[string]any{"service_tier": "standard"}, ""},
	}
	for name, c := range cases {
		s, _ := msgRoot(t, usageLine(t, "msg_1", "u1", false, c.usage))
		u := usageOf(t, s)
		if c.want == "" {
			if u != nil {
				t.Errorf("%s: usage = %+v; want nil", name, u)
			}
			continue
		}
		if u == nil || tokens(u) != c.want {
			t.Errorf("%s: usage = %+v; want tokens %q", name, u, c.want)
		}
	}
}

func TestClaudeUsageFallbackAbsentFieldStaysAbsentAcrossMessages(t *testing.T) {
	s, _ := msgRoot(t,
		usageLine(t, "msg_1", "u1", false, map[string]any{"input_tokens": 3}),
		usageLine(t, "msg_2", "u2", false, map[string]any{"input_tokens": 4, "output_tokens": 6}),
	)
	u := usageOf(t, s)
	if u == nil || tokens(u) != "7 6 absent absent absent" {
		t.Fatalf("usage = %+v; want 7 6 and the rest absent", u)
	}
}

func TestClaudeUsageFallbackIgnoresNonAssistantUsage(t *testing.T) {
	user := jsonLine(t, map[string]any{
		"type": "user", "sessionId": fxA, "uuid": "u1",
		"message": map[string]any{"id": "msg_u", "usage": usageObj(500, 500, 0, 0, 0)},
	})
	s, _ := msgRoot(t, user, usageLine(t, "msg_1", "u2", false, usageObj(2, 3, 0, 0, 0)))
	u := usageOf(t, s)
	if u == nil || tokens(u) != "2 3 0 0 0" {
		t.Fatalf("usage = %+v; want only the assistant entry", u)
	}
}

func TestClaudeUsageFallbackLosesToCostStateEverywhere(t *testing.T) {
	// The cost-state wins whether it is before or after the assistant lines.
	for name, lines := range map[string][]string{
		"before": {costState(t, 0.5, false, models{"m": model(11, 22, 33, 44, 55)}), usageLine(t, "msg_1", "u1", false, usageObj(1, 1, 1, 1, 1))},
		"after":  {usageLine(t, "msg_1", "u1", false, usageObj(1, 1, 1, 1, 1)), costState(t, 0.5, false, models{"m": model(11, 22, 33, 44, 55)})},
	} {
		s, _ := msgRoot(t, lines...)
		u := usageOf(t, s)
		if u == nil || u.Source != "session_total" || tokens(u) != "11 22 33 44 55" || u.CostUSD == nil {
			t.Errorf("%s: usage = %+v; want the cost-state totals", name, u)
		}
	}
}

func TestClaudeUsageNeverRetainsPromptText(t *testing.T) {
	asst := jsonLine(t, map[string]any{
		"type": "assistant", "sessionId": fxA, "uuid": "u2", "isSidechain": false,
		"message": map[string]any{"id": "msg_1", "role": "assistant", "usage": usageObj(1, 2, 3, 4, 5),
			"content": []any{text(planted + " reply"), map[string]any{
				"type": "tool_use", "id": "t1", "name": "Bash", "input": map[string]any{"command": planted}}}},
	})
	s, _ := msgRoot(t,
		userLine(t, "u1", 1, planted+" prompt", nil),
		asst,
		userLine(t, "u3", 3, []any{map[string]any{"type": "tool_result", "tool_use_id": "t1", "content": planted}}, nil),
	)
	u, err := s.usage(context.Background(), fxA)
	if err != nil || u == nil || u.Source != "message_sum" {
		t.Fatalf("usage = %+v, %v; want the message_sum fallback", u, err)
	}
	if b := mustJSON(u); strings.Contains(string(b), planted) {
		t.Fatalf("result carries transcript text: %s", b)
	}
	s2, rec := msgRoot(t, asst)
	rec.fail[fxA+".jsonl"] = true
	if _, err := s2.usage(context.Background(), fxA); err == nil || strings.Contains(err.Error(), planted) {
		t.Fatalf("error = %v; want fixed text", err)
	}
}

// Structural guard: the decoded line shapes name only usage keys, never a content key.
func TestClaudeUsageNoDecodedContentKeys(t *testing.T) {
	allowed := map[string]bool{
		"type": true, "totalCostUSD": true, "hasUnknownModelCost": true, "modelUsage": true,
		"message": true, "id": true, "usage": true,
	}
	for _, typ := range []reflect.Type{reflect.TypeOf(costStateLine{}), reflect.TypeOf(assistantMessage{})} {
		for i := 0; i < typ.NumField(); i++ {
			tag := strings.Split(typ.Field(i).Tag.Get("json"), ",")[0]
			if !allowed[tag] {
				t.Errorf("%s.%s decodes %q; only usage keys may be decoded", typ.Name(), typ.Field(i).Name, tag)
			}
			if k := typ.Field(i).Type.Kind(); k == reflect.Interface || k == reflect.Map {
				t.Errorf("%s.%s is a %s; decoded fields must be typed", typ.Name(), typ.Field(i).Name, k)
			}
		}
	}
}

func TestClaudeUsageEmptyCostStateFallsBackToMessages(t *testing.T) {
	s, _ := msgRoot(t,
		usageLine(t, "msg_1", "u1", false, usageObj(2, 3, 0, 0, 0)),
		jsonLine(t, map[string]any{"type": "cost-state", "startTime": 1}), // reports nothing
	)
	u := usageOf(t, s)
	if u == nil || u.Source != "message_sum" || tokens(u) != "2 3 0 0 0" {
		t.Fatalf("usage = %+v; want the message_sum fallback", u)
	}
}
