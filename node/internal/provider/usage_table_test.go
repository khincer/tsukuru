package provider_test

import (
	"context"
	"errors"
	"testing"

	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/claude"
	"tsukuru/node/internal/provider/fake"
	"tsukuru/node/internal/provider/opencode"
	"tsukuru/node/internal/provider/opencode/ocstub"
)

// connected returns an OpenCode adapter that has probed the given stub URL.
func connected(t *testing.T, url string) *opencode.Adapter {
	t.Helper()
	a, err := opencode.New(opencode.NewConfig(url, ""))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if _, err := a.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	return a
}

// TestCapabilitiesUsageTable pins which providers claim usage. Claude always does (it reads
// the transcript); OpenCode only on a 2.x server, and only once Connect has probed the version.
func TestCapabilitiesUsageTable(t *testing.T) {
	oc, err := opencode.New(opencode.NewConfig("http://127.0.0.1:1", ""))
	if err != nil {
		t.Fatal(err)
	}
	v2stub, v1stub := ocstub.NewV2(""), ocstub.New("")
	defer v2stub.Close()
	defer v1stub.Close()
	cases := []struct {
		name string
		p    provider.Provider
		want bool
	}{
		{"fake", fake.New(), true},
		{"opencode before Connect", oc, false},
		{"opencode v2", connected(t, v2stub.URL()), true},
		{"opencode v1", connected(t, v1stub.URL()), false},
		{"claude", claude.New(claude.Config{}), true},
	}
	for _, c := range cases {
		if got := c.p.Capabilities().Usage; got != c.want {
			t.Errorf("%s: Capabilities().Usage = %v, want %v", c.name, got, c.want)
		}
	}
}

// TestUsageStubsAreUnsupported: while the flag is off, the real adapter answers
// ErrUnsupported, never data and never a made-up zero.
func TestUsageStubsAreUnsupported(t *testing.T) {
	oc, err := opencode.New(opencode.NewConfig("http://127.0.0.1:1", ""))
	if err != nil {
		t.Fatal(err)
	}
	u, err := oc.Usage(context.Background(), "s1")
	if u != nil || !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("opencode: Usage = %+v, %v; want nil and ErrUnsupported", u, err)
	}
}

// TestClaudeUsageUnknownSession: the Claude flag is on, so an id with no transcript is a
// plain unknown session, not an unsupported provider.
func TestClaudeUsageUnknownSession(t *testing.T) {
	u, err := claude.New(claude.Config{}).Usage(context.Background(), "s1")
	if u != nil || !errors.Is(err, provider.ErrSessionNotFound) {
		t.Errorf("claude: Usage = %+v, %v; want nil and ErrSessionNotFound", u, err)
	}
}
