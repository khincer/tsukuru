package provider_test

import (
	"context"
	"errors"
	"testing"

	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/claude"
	"tsukuru/node/internal/provider/fake"
	"tsukuru/node/internal/provider/opencode"
)

// TestCapabilitiesUsageTable pins which providers claim usage. The OpenCode and Claude
// rows turn true in their own slices; until then their Usage is a stub.
func TestCapabilitiesUsageTable(t *testing.T) {
	oc, err := opencode.New(opencode.NewConfig("http://127.0.0.1:1", ""))
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		p    provider.Provider
		want bool
	}{
		{"fake", fake.New(), true},
		{"opencode", oc, false},
		{"claude", claude.New(claude.Config{}), false},
	}
	for _, c := range cases {
		if got := c.p.Capabilities().Usage; got != c.want {
			t.Errorf("%s: Capabilities().Usage = %v, want %v", c.name, got, c.want)
		}
	}
}

// TestUsageStubsAreUnsupported: while the flag is off, the real adapters answer
// ErrUnsupported, never data and never a made-up zero.
func TestUsageStubsAreUnsupported(t *testing.T) {
	oc, err := opencode.New(opencode.NewConfig("http://127.0.0.1:1", ""))
	if err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]provider.Provider{"opencode": oc, "claude": claude.New(claude.Config{})} {
		u, err := p.Usage(context.Background(), "s1")
		if u != nil || !errors.Is(err, errors.ErrUnsupported) {
			t.Errorf("%s: Usage = %+v, %v; want nil and ErrUnsupported", name, u, err)
		}
	}
}
