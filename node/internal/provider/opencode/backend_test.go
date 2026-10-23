package opencode

import (
	"errors"
	"testing"
)

// v1 must satisfy the backend seam; the adapter routes every call through it.
var _ backend = v1{}

func TestBackendV1Satisfied(t *testing.T) {
	var b backend = v1{newClient("http://127.0.0.1:1", "")}
	if got := b.idle(); got != idleDefault {
		t.Fatalf("idle() = %v, want %v", got, idleDefault)
	}
	typ, props, sid, resync := b.decode(`{"payload":{"type":"session.status","properties":{"sessionID":"s1"}}}`)
	if typ != "session.status" || string(props) != `{"sessionID":"s1"}` || sid != "" || resync {
		t.Fatalf("decode = %q %s %q %v", typ, props, sid, resync)
	}
	if typ, _, _, _ = b.decode("not json"); typ != "" {
		t.Fatalf("decode(garbage) type = %q, want empty", typ)
	}
	_, err := b.messages(bg, "s1", 10)
	if !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("messages err = %v, want ErrUnsupported", err)
	}
}
