package provider_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/fake"
)

// creators is a connected Router over two quiet fakes that can start sessions, so only
// CreateSessionOn itself claims an id.
func creators(t *testing.T) (*provider.Router, *fake.Fake, *fake.Fake) {
	t.Helper()
	a, b := fake.New(), fake.New()
	a.SessionPrefix, b.SessionPrefix = "a-ses-", "b-ses-"
	r := provider.NewRouter([]provider.Member{{Name: "a", P: quiet{a}}, {Name: "b", P: quiet{b}}}, provider.RouterOptions{})
	connect(t, r)
	return r, a, b
}

// The new id belongs to the member that created it: the next prompt goes there before any
// listing or event has named the session.
func TestRouterCreateSessionOnClaims(t *testing.T) {
	r, a, b := creators(t)
	id, err := r.CreateSessionOn(context.Background(), "b", "/work", "hi")
	if err != nil || id != "b-ses-1" {
		t.Fatalf("CreateSessionOn = %q, %v; want b-ses-1", id, err)
	}
	if o, ok := r.Owner(id); !ok || o != "b" {
		t.Fatalf("Owner = %q, %v; want b", o, ok)
	}
	if err := r.SendPrompt(context.Background(), id, "again"); err != nil {
		t.Fatal(err)
	}
	if got := methods(b); !slices.Equal(got, []string{"CreateSession:", "SendPrompt:" + id}) {
		t.Fatalf("b calls = %v", got)
	}
	if c := b.Calls[0]; c.Dir != "/work" || c.Text != "hi" {
		t.Fatalf("b create call = %+v, want the folder and the prompt", c)
	}
	if len(a.Calls) != 0 {
		t.Fatalf("a calls = %v, want none", methods(a))
	}
}

// An unknown name, a member that is down and one without the capability are all
// ErrUnavailable, without calling anyone; the refusal does not echo the requested name.
func TestRouterCreateSessionOnRefuses(t *testing.T) {
	a, b, c := fake.New(), fake.New(), fake.New()
	c.SetCapabilities(provider.Capabilities{Transcripts: true})
	r := provider.NewRouter([]provider.Member{{Name: "a", P: quiet{a}}, {Name: "b", P: down{b}}, {Name: "c", P: quiet{c}}},
		provider.RouterOptions{})
	connect(t, r)
	for _, name := range []string{"nope-SENTINEL", "b", "c", ""} {
		id, err := r.CreateSessionOn(context.Background(), name, "/work", "hi")
		if id != "" || !errors.Is(err, provider.ErrUnavailable) {
			t.Fatalf("%q: CreateSessionOn = %q, %v; want ErrUnavailable", name, id, err)
		}
		if strings.Contains(err.Error(), "SENTINEL") {
			t.Fatalf("the refusal echoes the name: %v", err)
		}
	}
	if len(a.Calls)+len(b.Calls)+len(c.Calls) != 0 {
		t.Fatalf("calls a=%v b=%v c=%v, want none", methods(a), methods(b), methods(c))
	}
}

// down is a member whose Connect always fails.
type down struct{ *fake.Fake }

func (down) Connect(context.Context) (<-chan provider.Event, error) {
	return nil, errors.New("connection refused")
}

// A session that exists although its first prompt failed is still claimed.
func TestRouterCreateSessionPartialClaims(t *testing.T) {
	r, _, b := creators(t)
	b.OnPrompt = func(fake.Call) ([]provider.Event, error) { return nil, errors.New("prompt failed") }
	id, err := r.CreateSessionOn(context.Background(), "b", "/work", "hi")
	if id != "b-ses-1" || err == nil {
		t.Fatalf("CreateSessionOn = %q, %v; want the id and the error", id, err)
	}
	if o, ok := r.Owner(id); !ok || o != "b" {
		t.Fatalf("Owner = %q, %v; want b", o, ok)
	}
}

// CreateSession on the Router (the Provider method) works only when one member is
// configured: with several, a caller must name one.
func TestRouterCreateSessionNeedsOneMember(t *testing.T) {
	r, _, _ := creators(t)
	if _, err := r.CreateSession(context.Background(), "/work", "hi"); !errors.Is(err, provider.ErrUnavailable) {
		t.Fatalf("two members: %v, want ErrUnavailable", err)
	}
	f := fake.New()
	one := provider.NewRouter([]provider.Member{{Name: "a", P: quiet{f}}}, provider.RouterOptions{})
	connect(t, one)
	if id, err := one.CreateSession(context.Background(), "/work", "hi"); err != nil || id == "" {
		t.Fatalf("one member: %q, %v", id, err)
	}
}

func TestRouterCapabilitiesStartSession(t *testing.T) {
	r, _, _ := creators(t)
	if !r.Capabilities().StartSession {
		t.Fatal("a Router whose members can start sessions reports it cannot")
	}
}
