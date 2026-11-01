// Package push delivers approval notifications to paired phones through the
// Expo Push service. Push tokens and the optional Expo access token are
// secrets: they travel in typed values that redact themselves, and nothing in
// this package logs an Expo response body.
package push

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
)

const redacted = "[push-token]"

// tokenRe is the shape of an Expo push token.
var tokenRe = regexp.MustCompile(`^Expo(nent)?PushToken\[[A-Za-z0-9_-]{1,200}\]$`)

// ValidToken reports whether s has the Expo push token shape.
func ValidToken(s string) bool { return tokenRe.MatchString(s) }

// Token is an Expo push token. Every textual rendering is redacted; only
// MarshalJSON emits the raw value, because the Expo API needs it on the wire.
type Token string

// LogValue redacts the token in structured logs.
func (Token) LogValue() slog.Value { return slog.StringValue(redacted) }

// String redacts the token.
func (Token) String() string { return redacted }

// GoString redacts the token under %#v.
func (Token) GoString() string { return redacted }

// Format redacts the token under every fmt verb.
func (Token) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(redacted)) }

// MarshalJSON emits the raw token for the Expo request body.
func (t Token) MarshalJSON() ([]byte, error) {
	return json.Marshal(string(t))
}
