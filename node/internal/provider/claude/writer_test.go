package claude

import (
	"bytes"
	"context"
	"errors"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// chunkWriter records what it is given. Each Write is stored in two halves
// with a yield between them and flags any overlap, so frames written from
// more than one goroutine would show up as interleaved or overlapping.
type chunkWriter struct {
	mu       sync.Mutex
	buf      bytes.Buffer
	inFlight atomic.Int32
	overlap  atomic.Bool
	writes   atomic.Int32
}

func (c *chunkWriter) Write(p []byte) (int, error) {
	if c.inFlight.Add(1) > 1 {
		c.overlap.Store(true)
	}
	defer c.inFlight.Add(-1)
	c.writes.Add(1)
	half := len(p) / 2
	c.mu.Lock()
	c.buf.Write(p[:half])
	c.mu.Unlock()
	runtime.Gosched()
	c.mu.Lock()
	c.buf.Write(p[half:])
	c.mu.Unlock()
	return len(p), nil
}

func (c *chunkWriter) String() string { c.mu.Lock(); defer c.mu.Unlock(); return c.buf.String() }

func TestWriterFramesNeverInterleave(t *testing.T) {
	cw := &chunkWriter{}
	w := newWriter(cw, func() {})
	const n = 40
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			frame := []byte(strings.Repeat(string(rune('a'+i%26)), 50+i) + "\n")
			if err := w.send(context.Background(), frame); err != nil {
				t.Errorf("send: %v", err)
			}
		}()
	}
	wg.Wait()
	if cw.overlap.Load() {
		t.Error("two Write calls overlapped: more than one goroutine owns the pipe")
	}
	lines := strings.Split(strings.TrimSuffix(cw.String(), "\n"), "\n")
	if len(lines) != n || int(cw.writes.Load()) != n {
		t.Fatalf("%d lines and %d writes, want %d of each", len(lines), cw.writes.Load(), n)
	}
	for _, l := range lines {
		if strings.Trim(l, string(l[0])) != "" {
			t.Fatalf("an interleaved frame: %q", l)
		}
	}
}

// gateWriter blocks every Write until released and records what it wrote.
type gateWriter struct {
	gate    chan struct{}
	entered chan struct{}
	mu      sync.Mutex
	got     []string
}

func newGateWriter() *gateWriter {
	return &gateWriter{gate: make(chan struct{}), entered: make(chan struct{}, 8)}
}

func (g *gateWriter) Write(p []byte) (int, error) {
	g.entered <- struct{}{}
	<-g.gate
	g.mu.Lock()
	g.got = append(g.got, string(p))
	g.mu.Unlock()
	return len(p), nil
}

func (g *gateWriter) written() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.got...)
}

func TestWriteTimeoutRetiresAndNeverDeliversLate(t *testing.T) {
	g := newGateWriter()
	var retired atomic.Int32
	w := newWriter(g, func() { retired.Add(1) })

	// Frame A reaches the blocked pipe; frame B queues behind it.
	aCtx, aCancel := context.WithCancel(context.Background())
	aErr := make(chan error, 1)
	go func() { aErr <- w.send(aCtx, []byte("A\n")) }()
	<-g.entered
	bErr := make(chan error, 1)
	go func() { bErr <- w.send(context.Background(), []byte("B\n")) }()
	waitFor(t, func() bool { return len(w.q) == 1 })

	aCancel() // the write deadline of A
	if err := <-aErr; !errors.Is(err, errWriteTimeout) {
		t.Fatalf("A err = %v, want errWriteTimeout", err)
	}
	if retired.Load() != 1 {
		t.Fatalf("retire ran %d times, want once", retired.Load())
	}
	close(g.gate) // the pipe unblocks late
	if err := <-bErr; !errors.Is(err, errPipeClosed) {
		t.Fatalf("B err = %v, want errPipeClosed (it was never written)", err)
	}
	waitFor(t, func() bool { return len(g.written()) >= 1 })
	if got := g.written(); len(got) != 1 || got[0] != "A\n" {
		t.Fatalf("written = %q: a frame was delivered after the timeout", got)
	}
	if err := w.send(context.Background(), []byte("C\n")); !errors.Is(err, errPipeClosed) {
		t.Fatalf("send after retire err = %v, want errPipeClosed", err)
	}
	if got := g.written(); len(got) != 1 {
		t.Fatalf("written after retire = %q", got)
	}
	if retired.Load() != 1 {
		t.Fatalf("retire ran %d times, want once", retired.Load())
	}
}

func TestWriteTimeoutWhenQueueIsFull(t *testing.T) {
	g := newGateWriter()
	var retired atomic.Int32
	w := newWriter(g, func() { retired.Add(1) })
	defer close(g.gate)
	go func() { _ = w.send(context.Background(), []byte("first\n")) }()
	<-g.entered
	for i := 0; i < cap(w.q); i++ {
		go func() { _ = w.send(context.Background(), []byte("q\n")) }()
	}
	waitFor(t, func() bool { return len(w.q) == cap(w.q) })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := w.send(ctx, []byte("late\n")); !errors.Is(err, errWriteTimeout) {
		t.Fatalf("err = %v, want errWriteTimeout", err)
	}
	if retired.Load() != 1 {
		t.Fatalf("retire ran %d times, want once", retired.Load())
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) {
	return 0, errors.New("write C:\\secret\\path: The pipe is being closed.")
}

func TestWriteClosedPipeClassifiedForRespawn(t *testing.T) {
	w := newWriter(failWriter{}, func() { t.Error("a closed pipe is not a timeout: nothing to retire") })
	err := w.send(context.Background(), []byte("x\n"))
	if !errors.Is(err, errPipeClosed) {
		t.Fatalf("err = %v, want errPipeClosed", err)
	}
	if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "pipe is being") {
		t.Errorf("the underlying error text leaked: %v", err)
	}
	if errors.Is(err, errWriteTimeout) {
		t.Error("a closed pipe must not look like a timeout")
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition never became true")
		}
		runtime.Gosched()
		time.Sleep(time.Millisecond)
	}
}
