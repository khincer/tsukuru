package opencode

import (
	"errors"
	"strings"
	"testing"

	"tsukuru/node/internal/provider"
)

func TestV2StubsReturnUnsupported(t *testing.T) {
	var b backend = v2{newClient("http://127.0.0.1:1", "")}
	calls := map[string]func() error{
		"subscribe":     func() error { _, err := b.subscribe(bg); return err },
		"permissions":   func() error { _, err := b.permissions(bg); return err },
		"status":        func() error { _, err := b.status(bg); return err },
		"sessions":      func() error { _, err := b.sessions(bg); return err },
		"lastRun":       func() error { _, err := b.lastRun(bg, "s1"); return err },
		"reply":         func() error { return b.reply(bg, "s1", "p1", provider.Once) },
		"prompt":        func() error { return b.prompt(bg, "s1", "hi") },
		"interrupt":     func() error { return b.interrupt(bg, "s1") },
		"messages":      func() error { _, err := b.messages(bg, "s1", 10); return err },
		"createSession": func() error { _, err := b.createSession(bg, nil); return err },
	}
	for op, call := range calls {
		err := call()
		if !errors.Is(err, errors.ErrUnsupported) {
			t.Errorf("%s: err = %v, want ErrUnsupported", op, err)
		}
		if want := "opencode: v2 " + op + ": "; err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("%s: err = %v, want prefix %q", op, err, want)
		}
	}
	// decode and idle have no error to return: v2 frames are ignored until their slice, and the
	// provisional silence limit is longer than v1's.
	if typ, _, sid, resync := b.decode(`{"type":"session.status"}`); typ != "" || sid != "" || resync {
		t.Errorf("decode = %q %q %v, want zero", typ, sid, resync)
	}
	if got := b.idle(); got != idleV2 {
		t.Errorf("idle() = %v, want %v", got, idleV2)
	}
}
