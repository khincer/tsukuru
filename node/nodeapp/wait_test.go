package nodeapp

import (
	"strings"
	"testing"
	"time"
)

// The loaded Windows CI runner runs this package about five times slower than a
// workstation, so a node that prints its lines in 1 s here took past 5 s there. The wait
// bound must cover that, and a node that already returned must end the wait at once.
func TestWaitBoundCoversSlowRunner(t *testing.T) {
	if waitBound < 30*time.Second {
		t.Fatalf("waitBound = %s, want at least 30s", waitBound)
	}
}

func TestWaitForMetAfterDelay(t *testing.T) {
	ready := time.Now().Add(100 * time.Millisecond)
	if err := waitFor(2*time.Second, nil, func() bool { return time.Now().After(ready) }); err != nil {
		t.Fatalf("waitFor = %v, want nil", err)
	}
}

func TestWaitForBoundElapses(t *testing.T) {
	err := waitFor(100*time.Millisecond, nil, func() bool { return false })
	if err == nil || !strings.Contains(err.Error(), "within 100ms") {
		t.Fatalf("waitFor = %v, want the bound in the error", err)
	}
}

func TestWaitForStopsWhenRunReturns(t *testing.T) {
	done := make(chan struct{})
	time.AfterFunc(50*time.Millisecond, func() { close(done) })
	began := time.Now()
	err := waitFor(10*time.Second, done, func() bool { return false })
	if err == nil || !strings.Contains(err.Error(), "run returned") {
		t.Fatalf("waitFor = %v, want a run-returned error", err)
	}
	if took := time.Since(began); took > time.Second {
		t.Fatalf("waitFor took %s after run returned, want under 1s", took)
	}
}

// A line printed just before run returned still counts: the check after done is final.
// The first check misses the line and the second, made once done is seen, finds it.
func TestWaitForAcceptsTheLastLineBeforeReturn(t *testing.T) {
	done := make(chan struct{})
	close(done)
	calls := 0
	if err := waitFor(time.Second, done, func() bool { calls++; return calls > 1 }); err != nil {
		t.Fatalf("waitFor = %v, want nil", err)
	}
}
