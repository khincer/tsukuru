package commands

import (
	"encoding/json"
	"io"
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
	// startRe is where a token prefix may begin: a word boundary, or right after a JSON escape
	// (\n, \t, < ...), which glues to the next letter and so has no boundary of its own.
	startRe = `(\b|\\(?:[nrtbf]|u[0-9a-fA-F]{4}))`
	// ghTokenRe matches GitHub personal-access-token prefixes and the token run that follows.
	ghTokenRe = regexp.MustCompile(startRe + `gh([pousr])_[^\s"\\]+`)
	// skRe matches OpenAI/Anthropic-style secret-key prefixes at a word boundary so
	// innocuous words like "task-" or "desk-" do not trigger it.
	skRe = regexp.MustCompile(startRe + `sk-[^\s"\\]+`)
	// pushTokenRe matches an Expo push token wherever it appears; no boundary is needed because
	// the literal prefix is distinctive and a JSON escape may glue to it.
	pushTokenRe = regexp.MustCompile(`Expo(?:nent)?PushToken\[[^\]\s"\\]+\]`)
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
	s = ghTokenRe.ReplaceAllString(s, "${1}gh${2}_"+scrubbedMarker)
	s = skRe.ReplaceAllString(s, "${1}sk-[scrubbed]")
	s = pushTokenRe.ReplaceAllString(s, "ExponentPushToken[scrubbed]")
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

// scrubDecode decodes ScrubText's JSON string back to text. It is a variable only so a test can
// force the failure path, which a string that was just marshalled never reaches.
var scrubDecode = json.Unmarshal

// sensitiveKeys are the JSON object keys whose value ScrubToolInput always replaces.
var sensitiveKeys = map[string]bool{"password": true, "token": true, "secret": true, "api_key": true, "apikey": true}

// ScrubText scrubs free text with the same rules as the log (Secrets, token shapes, key=value) by
// running it through scrub as one JSON string. The bool reports that scrub's own length cap cut the
// text (the result gained a "[truncated]" suffix the input lacked). A decode failure fails closed:
// "[scrubbed]", true. It takes secretsMu only, never mu, so it cannot wait on a provider call.
func (s *Service) ScrubText(text string) (string, bool) {
	b, err := json.Marshal(text) // invalid UTF-8 becomes U+FFFD; a string never fails to marshal
	if err != nil {
		return scrubbedMarker, true
	}
	s.secretsMu.RLock()
	b = scrub(b, s.Secrets)
	s.secretsMu.RUnlock()
	var out string
	if err := scrubDecode(b, &out); err != nil {
		return scrubbedMarker, true
	}
	cut := out != text && strings.HasSuffix(out, truncatedMarker) && !strings.HasSuffix(text, truncatedMarker)
	return out, cut
}

// ScrubToolInput is ScrubText for a tool call's input. keyValueRe only sees key=value, so a JSON
// input first has the value of every password, token, secret, api_key and apikey key (any depth,
// any case, any value type) replaced with "[scrubbed]". Text that is not exactly one JSON value goes
// to ScrubText alone, and an input with no such key is not re-marshalled.
func (s *Service) ScrubToolInput(text string) (string, bool) {
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err == nil {
		if _, err := dec.Token(); err == io.EOF {
			if red, hit := redactKeys(v); hit {
				if b, err := json.Marshal(red); err == nil {
					text = string(b)
				}
			}
		}
	}
	return s.ScrubText(text)
}

// redactKeys replaces the value of every sensitive key in place and reports whether it replaced any.
func redactKeys(v any) (any, bool) {
	hit := false
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			if sensitiveKeys[strings.ToLower(k)] {
				x[k], hit = scrubbedMarker, true
				continue
			}
			c, h := redactKeys(val)
			x[k], hit = c, hit || h
		}
	case []any:
		for i, val := range x {
			c, h := redactKeys(val)
			x[i], hit = c, hit || h
		}
	}
	return v, hit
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
