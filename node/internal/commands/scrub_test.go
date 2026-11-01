package commands

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestScrubRules(t *testing.T) {
	secrets := []string{"supersecrettoken", "short"}
	for _, tc := range []struct {
		name    string
		secrets []string
		raw     string
		want    string
	}{
		{
			name:    "token= scrubs value",
			secrets: secrets,
			raw:     `{"cmd":"token=abc123secret"}`,
			want:    `{"cmd":"token=[scrubbed]"}`,
		},
		{
			name:    "secret= scrubs value",
			secrets: secrets,
			raw:     `{"cmd":"secret=abc123secret"}`,
			want:    `{"cmd":"secret=[scrubbed]"}`,
		},
		{
			name:    "password= scrubs value",
			secrets: secrets,
			raw:     `{"cmd":"password=abc123secret"}`,
			want:    `{"cmd":"password=[scrubbed]"}`,
		},
		{
			name:    "api_key= scrubs value",
			secrets: secrets,
			raw:     `{"cmd":"api_key=abc123secret"}`,
			want:    `{"cmd":"api_key=[scrubbed]"}`,
		},
		{
			name:    "apikey= scrubs value",
			secrets: secrets,
			raw:     `{"cmd":"apikey=abc123secret"}`,
			want:    `{"cmd":"apikey=[scrubbed]"}`,
		},
		{
			name:    "bare key= is not a scrub rule",
			secrets: secrets,
			raw:     `{"cmd":"psql --key=name -c \"PRIMARY KEY=...\" plus api_key=zzz"}`,
			want:    `{"cmd":"psql --key=name -c \"PRIMARY KEY=...\" plus api_key=[scrubbed]"}`,
		},
		{
			name:    "ghp_ scrubs token run",
			secrets: secrets,
			raw:     `{"cmd":"ghp_abc1234567890abc1234567890abc1234567"}`,
			want:    `{"cmd":"ghp_[scrubbed]"}`,
		},
		{
			name:    "gho_ scrubs token run",
			secrets: secrets,
			raw:     `{"cmd":"gho_abc123"}`,
			want:    `{"cmd":"gho_[scrubbed]"}`,
		},
		{
			name:    "ghu_ scrubs token run",
			secrets: secrets,
			raw:     `{"cmd":"ghu_abc123"}`,
			want:    `{"cmd":"ghu_[scrubbed]"}`,
		},
		{
			name:    "ghs_ scrubs token run",
			secrets: secrets,
			raw:     `{"cmd":"ghs_abc123"}`,
			want:    `{"cmd":"ghs_[scrubbed]"}`,
		},
		{
			name:    "ghr_ scrubs token run",
			secrets: secrets,
			raw:     `{"cmd":"ghr_abc123"}`,
			want:    `{"cmd":"ghr_[scrubbed]"}`,
		},
		{
			name:    "sk- with word boundary scrubs",
			secrets: secrets,
			raw:     `{"cmd":"sk-abc123"}`,
			want:    `{"cmd":"sk-[scrubbed]"}`,
		},
		{
			name:    "sk- without word boundary does not fire",
			secrets: secrets,
			raw:     `{"cmd":"task- desk- flask-"}`,
			want:    `{"cmd":"task- desk- flask-"}`,
		},
		{
			name:    "Bearer scrubs run",
			secrets: secrets,
			raw:     `{"cmd":"Authorization: Bearer abc123secret"}`,
			want:    `{"cmd":"Authorization: Bearer [scrubbed]"}`,
		},
		{
			name:    "Bearer is case-insensitive",
			secrets: secrets,
			raw:     `{"cmd":"bearer abc123secret"}`,
			want:    `{"cmd":"bearer [scrubbed]"}`,
		},
		{
			name:    "node-known secret scrubs verbatim",
			secrets: secrets,
			raw:     `{"cmd":"before supersecrettoken after"}`,
			want:    `{"cmd":"before [scrubbed] after"}`,
		},
		{
			name:    "short node-known secret is ignored",
			secrets: secrets,
			raw:     `{"cmd":"before short after"}`,
			want:    `{"cmd":"before short after"}`,
		},
		{
			name:    "idempotence",
			secrets: secrets,
			raw:     `{"cmd":"password=[scrubbed] and token=[scrubbed]"}`,
			want:    `{"cmd":"password=[scrubbed] and token=[scrubbed]"}`,
		},
		{
			name:    "risk tokens survive",
			secrets: secrets,
			raw:     `{"command":"rm -rf /tmp/x --token=abc123secret"}`,
			want:    `{"command":"rm -rf /tmp/x --token=[scrubbed]"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := string(scrub(json.RawMessage(tc.raw), tc.secrets))
			if got != tc.want {
				t.Fatalf("scrub(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestScrubCapsLongStringValues(t *testing.T) {
	long := strings.Repeat("line\n", 600) + "secret=leaked"
	raw := json.RawMessage(`{"patterns":` + jsonQuote(long) + `}`)
	got := string(scrub(raw, nil))

	var out struct {
		Patterns string `json:"patterns"`
	}
	if err := json.Unmarshal([]byte(got), &out); err != nil {
		t.Fatalf("scrub produced invalid JSON: %v\n%s", err, got)
	}
	if strings.Count(out.Patterns, "\n") > 500 {
		t.Fatalf("patterns has %d newlines, want <= 500", strings.Count(out.Patterns, "\n"))
	}
	if !strings.HasSuffix(out.Patterns, "[truncated]") {
		t.Fatalf("patterns does not end with [truncated]: %q", out.Patterns)
	}
	if strings.Contains(out.Patterns, "secret=leaked") {
		t.Fatalf("secret leaked past the cap")
	}
}

// The byte cap is a separate branch from the line cap: a value longer than maxCapBytes with
// no line boundary inside the budget collapses to the marker. Without this test only the
// line branch runs and the byte branch is dead code under test.
func TestScrubCapsByteHeavyStringValue(t *testing.T) {
	long := strings.Repeat("a", maxCapBytes+100) + "secret=leaked"
	raw := json.RawMessage(`{"patterns":` + jsonQuote(long) + `}`)
	got := string(scrub(raw, nil))

	var out struct {
		Patterns string `json:"patterns"`
	}
	if err := json.Unmarshal([]byte(got), &out); err != nil {
		t.Fatalf("scrub produced invalid JSON: %v\n%s", err, got)
	}
	if len(out.Patterns) > maxCapBytes {
		t.Fatalf("patterns is %d bytes, want <= %d", len(out.Patterns), maxCapBytes)
	}
	if !strings.HasSuffix(out.Patterns, truncatedMarker) {
		t.Fatalf("patterns does not end with %q: %q", truncatedMarker, out.Patterns)
	}
	if strings.Contains(out.Patterns, "secret=leaked") {
		t.Fatalf("secret leaked past the byte cap")
	}
}

// A payload that needs no scrub and no cap must come back byte-identical: re-marshalling it
// would sort keys, HTML-escape and round numbers, silently rewriting the provider's bytes.
func TestScrubLeavesUntouchedPayloadVerbatim(t *testing.T) {
	raw := `{"z":"a<b>&c","a":2,"big":12345678901234567890,"n":3.50}`
	if got := string(scrub(json.RawMessage(raw), nil)); got != raw {
		t.Fatalf("scrub rewrote an untouched payload:\n got %s\nwant %s", got, raw)
	}
}

func jsonQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestScrubPushTokens(t *testing.T) {
	for _, tc := range []struct{ name, raw, want string }{
		{"exponent", `{"cmd":"curl ExponentPushToken[abc-DEF_123] now"}`, `{"cmd":"curl ExponentPushToken[scrubbed] now"}`},
		{"expo", `{"cmd":"ExpoPushToken[xyz9]"}`, `{"cmd":"ExponentPushToken[scrubbed]"}`},
		{"escaped boundary", `{"cmd":"a\nExponentPushToken[q1]\tb"}`, `{"cmd":"a\nExponentPushToken[scrubbed]\tb"}`},
		{"no token", `{"cmd":"ExponentPushToken is a word"}`, `{"cmd":"ExponentPushToken is a word"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := string(scrub(json.RawMessage(tc.raw), nil)); got != tc.want {
				t.Fatalf("got %s\nwant %s", got, tc.want)
			}
		})
	}
}
