package api

import (
	"context"
	"errors"
	"strings"
	"testing"

	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/fake"
	"tsukuru/node/internal/schematest"
)

// unreachable is a member whose Connect always fails, the way a provider that is not
// running does.
type unreachable struct{ *fake.Fake }

func (unreachable) Connect(context.Context) (<-chan provider.Event, error) {
	return nil, errors.New("dial http://127.0.0.1:4096: connection refused")
}

// routerRig is newRig over a connected Router whose members are the rig's fake, as "a",
// and extra, in that order.
func routerRig(t *testing.T, extra provider.Member) *rig {
	t.Helper()
	cctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return newRig(t, func(f *fake.Fake) provider.Provider {
		r := provider.NewRouter([]provider.Member{{Name: "a", P: f}, extra}, provider.RouterOptions{})
		if _, err := r.Connect(cctx); err != nil {
			t.Fatal(err)
		}
		return r
	})
}

// GET /providers lists every member in order with its state; the reason is fixed text,
// never the member's error, and the route is authenticated like every other.
func TestProvidersEndpoint(t *testing.T) {
	g := routerRig(t, provider.Member{Name: "b", P: unreachable{fake.New()}})
	rec := g.call("GET", "/providers", "")
	g.want(rec, 200, "ProvidersResponse")
	want := `{"providers":[{"name":"a","status":"available"},{"name":"b","status":"unavailable","reason":"not reachable"}]}`
	if got := strings.TrimSpace(rec.Body.String()); got != want {
		t.Errorf("body\n got %s\nwant %s", got, want)
	}
	if strings.Contains(rec.Body.String(), "4096") {
		t.Errorf("the body carries the member's error: %s", rec.Body)
	}
	for _, kv := range [][]string{{"Authorization", ""}, {"Authorization", "Bearer wrong"}} {
		rec := g.call("GET", "/providers", "", kv...)
		g.wantErr(rec, 401, "unauthorized")
		if strings.Contains(rec.Body.String(), `"a"`) {
			t.Errorf("a 401 body names a member: %s", rec.Body)
		}
	}
	g.wantErr(g.call("POST", "/providers", "{}"), 405, "method_not_allowed")
}

func TestProvidersDocumented(t *testing.T) {
	doc := schematest.Doc(t)
	item, _ := doc["paths"].(map[string]any)["/api/v1/providers"].(map[string]any)
	op, _ := item["get"].(map[string]any)
	if len(item) != 1 || op == nil || op["operationId"] != "listProviders" || op["security"] == nil {
		t.Errorf("/api/v1/providers = %v, want only a secured get named listProviders", item)
	}
	if schematest.Valid(t, "ProviderStatus", []byte(`{"name":"a","status":"maybe"}`)) == nil {
		t.Error("ProviderStatus accepted an unknown status")
	}
	if schematest.Valid(t, "ProviderStatus", []byte(`{"name":"a","status":"available","err":"x"}`)) == nil {
		t.Error("ProviderStatus accepted an extra field")
	}
}

// Each listed session names the member it belongs to.
func TestSessionsCarryProvider(t *testing.T) {
	b := fake.New()
	b.AddSession(provider.Session{ID: "sb", ProjectID: "p", Directory: ".", Title: "b"})
	g := routerRig(t, provider.Member{Name: "b", P: b})
	g.f.AddSession(provider.Session{ID: "sa", ProjectID: "p", Directory: ".", Title: "a"})
	rec := g.call("GET", "/sessions", "")
	g.want(rec, 200, "SessionsResponse")
	var body struct {
		Sessions []struct{ ID, Provider string }
	}
	decode(t, rec, &body)
	got := map[string]string{}
	for _, s := range body.Sessions {
		got[s.ID] = s.Provider
	}
	if len(got) != 2 || got["sa"] != "a" || got["sb"] != "b" {
		t.Errorf("session providers = %v, want sa->a and sb->b", got)
	}
}
