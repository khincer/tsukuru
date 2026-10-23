package commands

import (
	"errors"
	"strings"
	"testing"
	"time"

	"tsukuru/node/internal/provider/fake"
)

func TestScrubTextRedactsServiceSecret(t *testing.T) {
	svc, _ := newService(t, fake.New())
	svc.AddSecret("node-pairing-secret-value")
	got, cut := svc.ScrubText("pair with node-pairing-secret-value now")
	if strings.Contains(got, "node-pairing-secret-value") || !strings.Contains(got, "[scrubbed]") || cut {
		t.Fatalf("got %q, %v", got, cut)
	}
}

func TestScrubTextRedactsSkToken(t *testing.T) {
	svc, _ := newService(t, fake.New())
	got, _ := svc.ScrubText("export KEY=sk-abcdef1234567890 && curl -H 'Authorization: Bearer abc.def'\npassword=hunter2")
	for _, bad := range []string{"abcdef1234567890", "abc.def", "hunter2"} {
		if strings.Contains(got, bad) {
			t.Fatalf("still has %q: %q", bad, got)
		}
	}
	if !strings.Contains(got, "\n") {
		t.Fatalf("newlines must survive the round trip: %q", got)
	}
}

func TestScrubTextPreservesPlain(t *testing.T) {
	svc, _ := newService(t, fake.New())
	in := "line one <b>&</b>\n\ttabbed \"quoted\" \\ back é世"
	got, cut := svc.ScrubText(in)
	if got != in || cut {
		t.Fatalf("got %q, %v; want the input verbatim", got, cut)
	}
}

func TestScrubTextReportsScrubCap(t *testing.T) {
	svc, _ := newService(t, fake.New())
	got, cut := svc.ScrubText(strings.Repeat("x\n", maxCapLines+50))
	if !cut || !strings.HasSuffix(got, truncatedMarker) {
		t.Fatalf("cut=%v tail=%q, want cut with the marker", cut, got[max(0, len(got)-20):])
	}
}

func TestScrubTextFailsClosed(t *testing.T) {
	svc, _ := newService(t, fake.New())
	old := scrubDecode
	scrubDecode = func([]byte, any) error { return errors.New("boom") }
	defer func() { scrubDecode = old }()
	got, cut := svc.ScrubText("anything")
	if got != "[scrubbed]" || !cut {
		t.Fatalf("got %q, %v; want [scrubbed], true", got, cut)
	}
}

func TestScrubTextInvalidUTF8(t *testing.T) {
	svc, _ := newService(t, fake.New())
	got, _ := svc.ScrubText("ok \xff\xfe sk-planted123456")
	if strings.Contains(got, "planted123456") {
		t.Fatalf("leak: %q", got)
	}
}

// ScrubText takes secretsMu.RLock only: a held mu (an Ingest in a provider call) must not stall it.
func TestScrubTextUsesSecretsRLockNotMu(t *testing.T) {
	svc, _ := newService(t, fake.New())
	svc.mu.Lock()
	defer svc.mu.Unlock()
	done := make(chan struct{})
	go func() { svc.ScrubText("x"); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("ScrubText waited on Service.mu")
	}
}

func TestScrubToolInputJSONPassword(t *testing.T) {
	svc, _ := newService(t, fake.New())
	got, _ := svc.ScrubToolInput(`{"password":"hunter2-planted"}`)
	if strings.Contains(got, "hunter2-planted") || got != `{"password":"[scrubbed]"}` {
		t.Fatalf("got %q", got)
	}
}

func TestScrubToolInputNestedArrayCaseInsensitive(t *testing.T) {
	svc, _ := newService(t, fake.New())
	got, _ := svc.ScrubToolInput(`{"a":{"b":[{"Api_Key":"planted-1"}]},"TOKEN":"planted-2","keep":"yes","n":7}`)
	if strings.Contains(got, "planted-") {
		t.Fatalf("leak: %q", got)
	}
	for _, want := range []string{`"Api_Key":"[scrubbed]"`, `"TOKEN":"[scrubbed]"`, `"keep":"yes"`, `"n":7`} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %s in %q", want, got)
		}
	}
}

func TestScrubToolInputNonJSON(t *testing.T) {
	svc, _ := newService(t, fake.New())
	got, _ := svc.ScrubToolInput(`curl -H x --password=planted-3`)
	if strings.Contains(got, "planted-3") || !strings.Contains(got, "--password=[scrubbed]") {
		t.Fatalf("got %q", got)
	}
}

func TestScrubToolInputMalformedJSON(t *testing.T) {
	svc, _ := newService(t, fake.New())
	// malformed JSON is text: no error, no JSON redaction, and the regular scrub still runs
	got, _ := svc.ScrubToolInput(`{"secret":"x", "cmd":"mysql --password=planted-4"`)
	if strings.Contains(got, "planted-4") || !strings.Contains(got, `"secret":"x"`) {
		t.Fatalf("got %q", got)
	}
}

func TestScrubToolInputNonStringValue(t *testing.T) {
	svc, _ := newService(t, fake.New())
	got, _ := svc.ScrubToolInput(`{"token":12345,"secret":{"x":1},"apikey":null,"api_key":["a"]}`)
	for _, bad := range []string{"12345", `"x"`, `"a"`} {
		if strings.Contains(got, bad) {
			t.Fatalf("leak %s: %q", bad, got)
		}
	}
	if strings.Count(got, `"[scrubbed]"`) != 4 {
		t.Fatalf("want four replaced values: %q", got)
	}
}

func TestScrubToolInputKeysSecretApikey(t *testing.T) {
	svc, _ := newService(t, fake.New())
	got, _ := svc.ScrubToolInput(`{"secret":"p1","apikey":"p2","api_key":"p3","Password":"p4"}`)
	if strings.Contains(got, `"p`) {
		t.Fatalf("leak: %q", got)
	}
}

func TestScrubToolInputNoRemarshalWhenNoMatch(t *testing.T) {
	svc, _ := newService(t, fake.New())
	in := `{"z":1.50,"a":"<x>&","big":12345678901234567890}`
	got, cut := svc.ScrubToolInput(in)
	if got != in || cut {
		t.Fatalf("got %q, %v; want the bytes unchanged", got, cut)
	}
}

func TestScrubToolInputTrailingDataIsNotJSON(t *testing.T) {
	svc, _ := newService(t, fake.New())
	got, _ := svc.ScrubToolInput(`{"password":"p1"} then --password=planted-5`)
	// not one JSON value: handled as text, so nothing is dropped and the key=value rule still runs
	if strings.Contains(got, "planted-5") || !strings.Contains(got, "then --password=[scrubbed]") {
		t.Fatalf("got %q", got)
	}
}

// A JSON input past the 50 KiB cap whose password sits before the cut: redaction runs on the whole text.
func TestScrubToolInputLargeJSONRedactedBeforeCap(t *testing.T) {
	svc, _ := newService(t, fake.New())
	in := `{"password":"hunter2-planted","pad":"` + strings.Repeat("a", 60<<10) + `"}`
	got, _ := svc.ScrubToolInput(in)
	if strings.Contains(got, "hunter2-planted") {
		t.Fatalf("leak in %d bytes", len(got))
	}
	if len(got) > 50<<10+len(truncatedMarker) {
		t.Fatalf("not capped: %d bytes", len(got))
	}
}

// A JSON-escaped control character glues to the token after it ("\n" then "sk-" is n then s, no word
// boundary), so a token that starts a line must still be found, in scrub itself and in ScrubText.
func TestScrubTokenAfterEscapedControlChar(t *testing.T) {
	for _, sep := range []string{`\n`, `\r`, `\t`, `\b`, `\f`, `<`, `\u0001`} {
		raw := `{"cmd":"echo` + sep + `sk-planted-abc123 ` + sep + `ghp_plantedtoken99"}`
		got := string(scrub([]byte(raw), nil))
		if strings.Contains(got, "planted") || !strings.Contains(got, sep+"sk-[scrubbed]") || !strings.Contains(got, sep+"ghp_[scrubbed]") {
			t.Fatalf("scrub(%s): %s", sep, got)
		}
	}
	svc, _ := newService(t, fake.New())
	got, _ := svc.ScrubText("a\nsk-planted-abc123\n\tghp_plantedtoken99\r<sk-planted-zzz>")
	if strings.Contains(got, "planted") || !strings.Contains(got, "\n") {
		t.Fatalf("ScrubText: %q", got)
	}
}
