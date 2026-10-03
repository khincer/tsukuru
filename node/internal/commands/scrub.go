package commands

import (
	"encoding/json"
	"regexp"
	"strings"
)

const (
	scrubbedMarker  = "[scrubbed]"
	truncatedMarker = "[truncated]"
	minSecretLength = 8
	maxCapLines     = 500
	maxCapBytes     = 50 << 10
)

var (
	// ghTokenRe matches GitHub personal-access-token prefixes and the token run that follows.
	ghTokenRe = regexp.MustCompile(`\bgh([pousr])_[^\s"\\]+`)
	// skRe matches OpenAI/Anthropic-style secret-key prefixes at a word boundary so
	// innocuous words like "task-" or "desk-" do not trigger it.
	skRe = regexp.MustCompile(`\bsk-[^\s"\\]+`)
	// bearerRe matches a "Bearer " authorization prefix case-insensitively.
	bearerRe = regexp.MustCompile(`(?i)Bearer [^\s"\\]+`)
	// keyValueRe matches key=value pairs for common secret keys. Bare "key=" is
	// deliberately excluded: it appears in ordinary shell text (--key=name, PRIMARY KEY=).
	keyValueRe = regexp.MustCompile(`(?i)(password|token|secret|api_key|apikey)=[^\s"\\]+`)
)

// scrub removes secret-shaped substrings from a JSON payload while keeping it valid JSON
// and preserving structural fields the risk engine needs. Node-known secrets are replaced
// first, then common secret prefixes and key=value pairs. A length cap is applied last.
func scrub(raw json.RawMessage, secrets []string) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	s := string(raw)

	// Node-known secrets first, including their JSON-escaped forms.
	for _, sec := range secrets {
		if len(sec) < minSecretLength {
			continue
		}
		s = strings.ReplaceAll(s, sec, scrubbedMarker)
		s = strings.ReplaceAll(s, jsonEscape(sec), scrubbedMarker)
	}

	// Common secret prefixes and key=value pairs.
	s = ghTokenRe.ReplaceAllStringFunc(s, func(match string) string {
		return match[:4] + scrubbedMarker
	})
	s = skRe.ReplaceAllString(s, "sk-[scrubbed]")
	s = bearerRe.ReplaceAllStringFunc(s, func(match string) string {
		i := strings.IndexByte(match, ' ')
		return match[:i+1] + scrubbedMarker
	})
	s = keyValueRe.ReplaceAllString(s, "$1=[scrubbed]")

	// Cap long string values inside the JSON object, but rewrite the payload only when the
	// cap actually cut something. Re-marshalling unconditionally would sort keys, HTML-escape
	// < > &, and round every number through float64 — silently rewriting a payload that had
	// nothing to scrub or cap, in a log meant to keep the provider's bytes. Invalid JSON is
	// left as-is: Marshal then fails exactly where it would have before scrubbing.
	var v any
	if err := decodeNumbers(s, &v); err == nil {
		if capped, cut := capValues(v); cut {
			if b, err := json.Marshal(capped); err == nil {
				s = string(b)
			}
		}
	}

	return json.RawMessage(s)
}

// jsonEscape returns the escaped form of s as encoding/json would write it inside a JSON
// string. Escaping only `\` and `"` by hand missed the HTML escapes Marshal applies to
// <, > and &, so a node-known secret containing one of those survived in escaped form.
func jsonEscape(s string) string {
	b, err := json.Marshal(s)
	if err != nil || len(b) < 2 {
		return s
	}
	return string(b[1 : len(b)-1])
}

// decodeNumbers decodes JSON into v keeping numbers as json.Number, so a re-marshal cannot
// round an integer past float64's 2^53 bound or rewrite 3.50 as 3.5.
func decodeNumbers(s string, v any) error {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	return dec.Decode(v)
}

// capValues recursively caps string values at maxCapLines / maxCapBytes and reports whether
// it cut anything, so an untouched payload can be left byte-identical.
func capValues(v any) (any, bool) {
	switch x := v.(type) {
	case string:
		c := capString(x)
		return c, c != x
	case map[string]any:
		cut := false
		for k, val := range x {
			c, c2 := capValues(val)
			x[k], cut = c, cut || c2
		}
		return x, cut
	case []any:
		cut := false
		for i, val := range x {
			c, c2 := capValues(val)
			x[i], cut = c, cut || c2
		}
		return x, cut
	default:
		return v, false
	}
}

// capString mirrors api.capDiff but on a single string value: it cuts at the earlier of
// maxCapBytes bytes or maxCapLines lines, always on a line boundary, and appends a marker.
func capString(s string) string {
	out := s
	if len(out) > maxCapBytes {
		if i := strings.LastIndexByte(out[:maxCapBytes], '\n'); i >= 0 {
			out = out[:i+1]
		} else { // not even one line fits
			out = ""
		}
	}
	if strings.Count(out, "\n") > maxCapLines {
		var b strings.Builder
		n := 0
		for line := range strings.Lines(out) {
			if n == maxCapLines {
				break
			}
			b.WriteString(line)
			n++
		}
		out = strings.TrimSuffix(b.String(), "\n")
	}
	if out != s {
		out += truncatedMarker
	}
	return out
}
