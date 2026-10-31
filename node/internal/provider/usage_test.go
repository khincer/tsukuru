package provider

import (
	"encoding/json"
	"testing"
)

func i64(v int64) *int64     { return &v }
func f64(v float64) *float64 { return &v }

func TestUsageJSONOmitsAbsentFields(t *testing.T) {
	b, err := json.Marshal(Usage{Source: "session_total", InputTokens: i64(12), OutputTokens: i64(3)})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"source":"session_total","input_tokens":12,"output_tokens":3,"partial":false}`
	if string(b) != want {
		t.Fatalf("json = %s, want %s", b, want)
	}
}

func TestUsageJSONKeepsReportedZero(t *testing.T) {
	b, err := json.Marshal(Usage{Source: "session_total", InputTokens: i64(0), CostUSD: f64(0)})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"source":"session_total","input_tokens":0,"cost_usd":0,"partial":false}`
	if string(b) != want {
		t.Fatalf("json = %s, want %s", b, want)
	}
}

func TestUsageJSONNeverDefaultsAbsentToZero(t *testing.T) {
	b, err := json.Marshal(Usage{Source: "message_sum"})
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"input_tokens", "output_tokens", "reasoning_tokens", "cache_read_tokens", "cache_write_tokens", "cost_usd"} {
		if v, ok := m[k]; ok {
			t.Errorf("%s = %v is present, want absent", k, v)
		}
	}
	if v, ok := m["partial"]; !ok || v != false {
		t.Errorf("partial = %v (present=%v), want an always-serialized false", v, ok)
	}
	if m["source"] != "message_sum" {
		t.Errorf("source = %v, want message_sum", m["source"])
	}
}

func TestUsageJSONFullShape(t *testing.T) {
	u := Usage{Source: "session_total", InputTokens: i64(1), OutputTokens: i64(2), ReasoningTokens: i64(3),
		CacheReadTokens: i64(4), CacheWriteTokens: i64(5), CostUSD: f64(0.5), Partial: true}
	b, err := json.Marshal(u)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"source":"session_total","input_tokens":1,"output_tokens":2,"reasoning_tokens":3,"cache_read_tokens":4,"cache_write_tokens":5,"cost_usd":0.5,"partial":true}`
	if string(b) != want {
		t.Fatalf("json = %s, want %s", b, want)
	}
}

func TestCapabilitiesUsageSerialized(t *testing.T) {
	for _, on := range []bool{true, false} {
		b, err := json.Marshal(Capabilities{Usage: on})
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		if v, ok := m["usage"]; !ok || v != on {
			t.Errorf("usage = %v (present=%v) for %v, want it always serialized", v, ok, on)
		}
	}
}
