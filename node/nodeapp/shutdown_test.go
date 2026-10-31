package nodeapp

import (
	"context"
	"strings"
	"testing"
	"time"

	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/fake"
)

// lateClose is a provider whose stream closes only some time after its context ends,
// the way the Claude adapter closes it once its children have exited. A nil closed
// channel means the stream never closes at all.
type lateClose struct {
	*fake.Fake
	delay  time.Duration
	closed chan struct{}
}

func (p lateClose) Connect(ctx context.Context) (<-chan provider.Event, error) {
	ch := make(chan provider.Event)
	if p.closed == nil {
		return ch, nil
	}
	go func() {
		<-ctx.Done()
		time.Sleep(p.delay)
		close(ch)
		close(p.closed)
	}()
	return ch, nil
}

// Shutdown waits for the provider to close its stream, so a provider still ending its
// own processes is not cut short by the Node returning.
func TestRunWaitsForTheProviderToClose(t *testing.T) {
	p := lateClose{Fake: fake.New(), delay: 300 * time.Millisecond, closed: make(chan struct{})}
	swapProvider(t, func() (provider.Provider, error) { return p, nil })
	n := start(t, nil)
	n.open()
	n.cancel()
	if code := n.exit(); code != 0 {
		t.Fatalf("exit %d, want 0; stderr:\n%s", code, n.out)
	}
	select {
	case <-p.closed:
	default:
		t.Fatal("run returned before the provider closed its stream")
	}
}

// The wait is bounded by the shutdown budget: a provider that never closes its stream
// is logged and the Node still exits 0.
func TestRunProviderCloseWaitIsBounded(t *testing.T) {
	old := shutdownTimeout
	shutdownTimeout = 200 * time.Millisecond
	t.Cleanup(func() { shutdownTimeout = old })

	swapProvider(t, func() (provider.Provider, error) { return lateClose{Fake: fake.New()}, nil })
	n := start(t, nil)
	n.open()
	n.cancel()
	if code := n.exit(); code != 0 {
		t.Fatalf("exit %d, want 0; stderr:\n%s", code, n.out)
	}
	if !strings.Contains(n.out.String(), "provider did not stop") {
		t.Errorf("no 'provider did not stop' line:\n%s", n.out)
	}
}
