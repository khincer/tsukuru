package push

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

const sentinel = "ExponentPushToken[SENTINEL-abc_123]"

func TestTokenNeverPrintsRaw(t *testing.T) {
	tok := Token(sentinel)
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	log.Info("x", "token", tok)
	log.Info("y", slog.Any("token", tok))
	outs := []string{
		buf.String(),
		fmt.Sprintf("%v", tok),
		fmt.Sprintf("%s", tok),
		fmt.Sprintf("%+v", tok),
		fmt.Sprintf("%#v", tok),
		fmt.Sprintf("%q", tok),
		fmt.Sprintf("%v", []Token{tok}),
		fmt.Sprintf("%v", struct{ T Token }{tok}),
		tok.String(),
		tok.GoString(),
	}
	for i, o := range outs {
		if strings.Contains(o, "SENTINEL") {
			t.Fatalf("output %d leaks token: %q", i, o)
		}
	}
	if !strings.Contains(outs[1], "[push-token]") || !strings.Contains(outs[4], "[push-token]") {
		t.Fatalf("want redaction marker, got %q %q", outs[1], outs[4])
	}
}

func TestTokenMarshalJSONEmitsRaw(t *testing.T) {
	b, err := json.Marshal(map[string]Token{"to": Token(sentinel)})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), sentinel) {
		t.Fatalf("wire form must carry the raw token, got %s", b)
	}
}

func TestValidToken(t *testing.T) {
	for _, tt := range []struct {
		in   string
		want bool
	}{
		{"ExponentPushToken[abc-DEF_123]", true},
		{"ExpoPushToken[abc]", true},
		{"ExponentPushToken[]", false},
		{"ExponentPushToken[a b]", false},
		{"ExponentPushToken[a]x", false},
		{"xExponentPushToken[a]", false},
		{"ExponentPushToken[" + strings.Repeat("a", 201) + "]", false},
		{"", false},
		{"garbage", false},
	} {
		if got := ValidToken(tt.in); got != tt.want {
			t.Errorf("ValidToken(%q) = %v, want %v", tt.in, got, tt.want)
		}
	}
}
