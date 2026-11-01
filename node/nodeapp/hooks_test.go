package nodeapp

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/fake"
)

// hookRec records every approval hook call, in order, as "asked|resolved:session/permission".
type hookRec struct {
	mu    sync.Mutex
	calls []string
}

func (h *hookRec) add(kind string) func(sid, pid string) {
	return func(sid, pid string) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.calls = append(h.calls, kind+":"+sid+"/"+pid)
	}
}

func (h *hookRec) all() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.calls)
}

func (h *hookRec) has(n int) func() bool { return func() bool { return len(h.all()) >= n } }

func withHooks(h *hookRec) func(*Options) {
	return func(o *Options) {
		o.OnApprovalAsked, o.OnApprovalResolved = h.add("asked"), h.add("resolved")
	}
}

func wantCalls(t *testing.T, h *hookRec, want ...string) {
	t.Helper()
	if got := h.all(); !slices.Equal(got, want) {
		t.Fatalf("hook calls:\n got %v\nwant %v", got, want)
	}
}

// NE-7.S1/S2 through Run: a live ask and a live reply reach the embedder's hooks, in order.
func TestRunApprovalHooksLiveAskAndReply(t *testing.T) {
	f := fake.New()
	swapProvider(t, func() (provider.Provider, error) { return f, nil })
	var h hookRec
	n := begin(t, nil, withHooks(&h))
	n.open()

	f.Ask("sA", "pA")
	n.eventually(h.has(1))
	f.ResolveExternally("pA")
	n.eventually(h.has(2))
	wantCalls(t, &h, "asked:sA/pA", "resolved:sA/pA")
}

// NE-7.S4: a hook that never returns must not stall ingest, and nothing is dropped or
// reordered once it does.
func TestRunBlockingApprovalHookDoesNotStallIngest(t *testing.T) {
	f := fake.New()
	swapProvider(t, func() (provider.Provider, error) { return f, nil })
	var h hookRec
	entered, release := make(chan struct{}, 1), make(chan struct{})
	open := sync.OnceFunc(func() { close(release) })
	t.Cleanup(open)
	asked := h.add("asked")
	n := begin(t, nil, func(o *Options) {
		o.OnApprovalAsked = func(sid, pid string) {
			select {
			case entered <- struct{}{}:
			default:
			}
			<-release
			asked(sid, pid)
		}
	})
	base, tok, _ := strings.Cut(n.url(), "/#token=")

	f.Ask("s1", "p1")
	select {
	case <-entered:
	case <-time.After(waitBound):
		t.Fatal("the asked hook was never called")
	}
	f.Ask("s2", "p2")
	f.Ask("s3", "p3")
	n.eventually(func() bool { return len(approvals(t, base, tok)) == 3 }) // ingested behind a blocked hook
	if got := h.all(); len(got) != 0 {
		t.Fatalf("a blocked hook recorded %v", got)
	}
	open()
	n.eventually(h.has(3))
	wantCalls(t, &h, "asked:s1/p1", "asked:s2/p2", "asked:s3/p3")
}

// NE-7.S5/S6: what a previous run left (replay) and what the reconcile expires fire nothing.
// A live ask afterwards is the barrier: the queue is ordered, so a stray earlier call would
// show up ahead of it.
func TestRunApprovalHooksNeverFireForReplayOrReconcile(t *testing.T) {
	for _, tc := range []struct {
		name      string
		truthDown bool // the reconcile fails, so the pending card is replayed state that stays
	}{{"reconcile expires the card", false}, {"pending card replayed", true}} {
		t.Run(tc.name, func(t *testing.T) {
			db := filepath.Join(t.TempDir(), "tsukuru.db")
			ghost(t, db, "old", "pOld")
			f := fake.New()
			if tc.truthDown {
				f.UnresolvedPermissionsErr = errors.New("the truth endpoint is down")
			}
			swapProvider(t, func() (provider.Provider, error) { return f, nil })
			var h hookRec
			n := begin(t, map[string]string{"TSUKURU_DB_PATH": db}, withHooks(&h))
			base, tok, _ := strings.Cut(n.url(), "/#token=")
			if got, want := len(approvals(t, base, tok)), map[bool]int{false: 0, true: 1}[tc.truthDown]; got != want {
				t.Fatalf("pending approvals after boot = %d, want %d", got, want)
			}
			f.Ask("live", "pLive")
			n.eventually(h.has(1))
			wantCalls(t, &h, "asked:live/pLive")
		})
	}
}

// NE-7.S7: nil hooks are a no-op.
func TestRunNilApprovalHooksNoOp(t *testing.T) {
	f := fake.New()
	swapProvider(t, func() (provider.Provider, error) { return f, nil })
	n := begin(t, nil, nil)
	base, tok, _ := strings.Cut(n.url(), "/#token=")
	f.Ask("s1", "p1")
	f.ResolveExternally("p1")
	f.Ask("s2", "p2")
	n.eventually(func() bool { return slices.Equal(approvals(t, base, tok), []string{"s2"}) })
}

// NE-7.S9: a panicking hook neither stops the Node nor the queue, the event is stored, and the
// panic value is never logged.
func TestRunPanickingApprovalHookIsContained(t *testing.T) {
	const secret = "PANIC-VALUE-SENTINEL-9f2c"
	f := fake.New()
	swapProvider(t, func() (provider.Provider, error) { return f, nil })
	var h hookRec
	recorded := h.add("asked")
	n := begin(t, nil, func(o *Options) {
		o.OnApprovalAsked = func(sid, pid string) {
			recorded(sid, pid)
			panic(secret)
		}
	})
	base, tok, _ := strings.Cut(n.url(), "/#token=")

	f.Ask("s1", "p1")
	f.Ask("s2", "p2")
	n.eventually(h.has(2)) // the second call still arrives after the first one panicked
	n.eventually(func() bool { return len(approvals(t, base, tok)) == 2 })
	if out := n.out.String(); strings.Contains(out, secret) {
		t.Fatalf("the panic value reached the log:\n%s", out)
	}
	n.cancel()
	if code := n.exit(); code != 0 {
		t.Fatalf("exit %d; stderr:\n%s", code, n.out)
	}
}
