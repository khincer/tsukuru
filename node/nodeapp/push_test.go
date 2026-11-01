package nodeapp

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"tsukuru/node/internal/commands"
	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/fake"
)

const (
	sentinelPush   = "ExponentPushToken[sentinel-push-token]"
	sentinelAccess = "expo-access-sentinel-9"
	sentinelPerm   = "perm-SENTINEL-77"
)

// expoStub records every request Expo would have received and answers each message "ok".
type expoStub struct {
	mu     sync.Mutex
	bodies []string
	auth   []string
}

func (e *expoStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	e.mu.Lock()
	e.bodies, e.auth = append(e.bodies, string(b)), append(e.auth, r.Header.Get("Authorization"))
	e.mu.Unlock()
	_, _ = io.WriteString(w, `{"data":[{"status":"ok","id":"t1"}]}`)
}

func (e *expoStub) count() int { e.mu.Lock(); defer e.mu.Unlock(); return len(e.bodies) }

func useExpo(t *testing.T) *expoStub {
	t.Helper()
	e := &expoStub{}
	srv, old := httptest.NewServer(e), expoBaseURL
	expoBaseURL = srv.URL
	t.Cleanup(func() { expoBaseURL = old; srv.Close() })
	return e
}

// S-PD-1/5/12, X-2: one fixed-text post per ask even while the embedder hook is stuck; no leaks.
func TestRunAskPushesOnceAndLeaksNothing(t *testing.T) {
	expo := useExpo(t)
	f := fake.New()
	swapProvider(t, func() (provider.Provider, error) { return f, nil })
	entered, release := make(chan struct{}, 1), make(chan struct{})
	t.Cleanup(func() { close(release) })
	n := begin(t, map[string]string{"TSUKURU_EXPO_ACCESS_TOKEN": sentinelAccess}, func(o *Options) {
		o.OnApprovalAsked = func(_, _ string) { entered <- struct{}{}; <-release }
	})
	base, code := n.pair()
	st, _, cred := exchange(t, base, code)
	if st != 201 {
		t.Fatalf("exchange: %d", st)
	}
	if put, body := call(t, "PUT", base+"/api/v1/auth/push-token", cred, `{"token":"`+sentinelPush+`"}`); put != 204 || body != "" {
		t.Fatalf("register: %d %q", put, body)
	}

	f.Ask("s1", sentinelPerm)
	n.eventually(func() bool { return expo.count() >= 1 })
	<-entered // the embedder's hook ran too, and is still stuck
	time.Sleep(100 * time.Millisecond)
	if expo.count() != 1 {
		t.Fatalf("expo requests = %d, want 1", expo.count())
	}
	sent := expo.bodies[0]
	if !strings.Contains(sent, `"to":"`+sentinelPush+`"`) || !strings.Contains(sent, `"body":"An agent is waiting for your approval"`) ||
		!strings.Contains(sent, `"data":{"kind":"approvals"}`) || strings.Contains(sent, sentinelPerm) || strings.Contains(sent, "s1") {
		t.Fatalf("payload %s", sent)
	}
	if expo.auth[0] != "Bearer "+sentinelAccess {
		t.Fatalf("authorization %q", expo.auth[0])
	}
	for _, secret := range []string{sentinelPush, sentinelAccess} {
		if strings.Contains(n.out.String(), secret) {
			t.Errorf("%q reached the log sink:\n%s", secret, n.out.String())
		}
	}
}

func TestRunAskWithoutTokenIsInert(t *testing.T) {
	expo := useExpo(t)
	f := fake.New()
	swapProvider(t, func() (provider.Provider, error) { return f, nil })
	var h hookRec
	n := begin(t, nil, withHooks(&h))
	n.open()
	f.Ask("s1", "p1")
	n.eventually(h.has(1))
	time.Sleep(200 * time.Millisecond)
	if expo.count() != 0 {
		t.Fatalf("expo requests = %d, want 0", expo.count())
	}
}

func TestFanoutSkipsNilAndCallsAll(t *testing.T) {
	if fanout(nil, nil) != nil {
		t.Fatal("fanout of nothing must be nil")
	}
	var got []string
	a := func(e commands.ApprovalEvent) { got = append(got, "a:"+e.PermissionID) }
	b := func(e commands.ApprovalEvent) { got = append(got, "b:"+e.PermissionID) }
	fanout(nil, a, nil, b)(commands.ApprovalEvent{PermissionID: "p"})
	if strings.Join(got, ",") != "a:p,b:p" {
		t.Fatalf("calls %v", got)
	}
}
