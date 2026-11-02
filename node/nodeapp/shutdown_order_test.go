package nodeapp

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/fake"
)

// The shutdown order is: cancel, srv.Shutdown (stops accepting, drains HTTP including
// detached POSTs), h.Wait (WS handlers), wait for Run, provider drain, heartbeat stop,
// lease release, store close. Shutdown closes the listener first thing, so while a WS
// handler is still inside its close handshake (h.Wait) the port must already refuse
// connections. If h.Wait ran before srv.Shutdown, the listener would stay open for as
// long as the handler lingers.
func TestShutdownStopsAcceptingBeforeWaitingForWSHandlers(t *testing.T) {
	n := start(t, nil)
	u, err := url.Parse(n.open())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, "ws://"+u.Host+"/api/v1/ws",
		&websocket.DialOptions{Subprotocols: []string{"tsukuru.v1", "bearer." + n.tok}})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.CloseNow()

	n.cancel()
	// The client does not read, so it cannot answer the server's close frame: the WS handler
	// stays in its close handshake and run keeps waiting in h.Wait.
	deadline := time.Now().Add(2 * time.Second)
	for !refused(u.Host) {
		select {
		case <-n.done:
			t.Fatalf("run returned %d while a WS handler was still closing; stderr:\n%s", n.code, n.out)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("the listener still accepts connections while the WS handler drains: h.Wait ran before srv.Shutdown; stderr:\n%s", n.out)
		}
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case <-n.done:
		t.Fatalf("run returned %d before the WS handler finished closing; stderr:\n%s", n.code, n.out)
	default: // still draining: the listener closed first, then h.Wait is waiting
	}
	if _, _, err := c.Read(ctx); websocket.CloseStatus(err) != websocket.StatusGoingAway {
		t.Fatalf("WS read after shutdown: %v, want a 1001 going-away close", err)
	}
	if code := n.exit(); code != 0 {
		t.Errorf("exit %d, want 0; stderr:\n%s", code, n.out)
	}
}

// When srv.Shutdown outlives the budget a handler may still be writing, so the store stays
// open and the lease unreleased (both are skipped together under keepStore), and the exit
// code is 1. A released lease is the observable sign of a store that was closed.
func TestShutdownTimeoutKeepsStoreOpenAndLeaseHeld(t *testing.T) {
	old := shutdownTimeout
	shutdownTimeout = 200 * time.Millisecond
	t.Cleanup(func() { shutdownTimeout = old })

	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	f := fake.New()
	f.OnReply = func(fake.Call) ([]provider.Event, error) {
		once.Do(func() { close(entered) })
		<-release // a provider call that outlives the shutdown budget
		return nil, nil
	}
	f.AddSession(provider.Session{ID: "s1"})
	swapProvider(t, func() (provider.Provider, error) { return f, nil })
	dir, err := os.MkdirTemp("", "tsukuru-keepstore")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) }) // the store stays open, so Windows may not free it at once
	path := filepath.Join(dir, "t.db")
	n := start(t, map[string]string{"TSUKURU_DB_PATH": path})
	base, tok, _ := strings.Cut(n.url(), "/#token=")
	sessions(t, base, tok)
	call(t, "POST", base+"/api/v1/sessions/s1/prompt", tok, `{"text":"hi"}`)
	eventually(t, func() bool { return len(approvals(t, base, tok)) == 1 })
	db := rawDB(t, path)
	if inst, _, _ := leaseRow(t, db); inst == "" {
		t.Fatal("no lease held while the Node runs")
	}
	go call2(base+"/api/v1/approvals/p-1/reply", tok)
	<-entered
	t.Cleanup(func() { close(release) }) // runs before start's cleanup, so the handler can finish
	n.cancel()
	if code := n.exit(); code != 1 {
		t.Fatalf("exit %d when an in-flight POST outlived the shutdown budget, want 1; stderr:\n%s", code, n.out)
	}
	if inst, _, _ := leaseRow(t, db); inst == "" {
		t.Errorf("the lease was released after a shutdown timeout: the store was closed under a handler that may still write; stderr:\n%s", n.out)
	}
}
