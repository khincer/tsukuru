package folders

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestGateRuns(t *testing.T) {
	g := NewGate(2, time.Second)
	ran := false
	if err := g.Run(context.Background(), func() { ran = true }); err != nil || !ran {
		t.Fatalf("Run = %v, ran %v", err, ran)
	}
}

func TestGateTimesOut(t *testing.T) {
	g := NewGate(1, 20*time.Millisecond)
	release := make(chan struct{})
	defer close(release)
	start := time.Now()
	if err := g.Run(context.Background(), func() { <-release }); !errors.Is(err, ErrSlow) {
		t.Fatalf("Run = %v, want ErrSlow", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("Run waited %v for a hung read", d)
	}
}

func TestGateBusy(t *testing.T) {
	g := NewGate(1, 10*time.Millisecond)
	release := make(chan struct{})
	defer close(release)
	g.Run(context.Background(), func() { <-release }) // times out, keeps its slot
	ran := false
	if err := g.Run(context.Background(), func() { ran = true }); !errors.Is(err, ErrBusy) || ran {
		t.Fatalf("Run = %v (ran %v), want ErrBusy without running", err, ran)
	}
}

func TestGateFreesTheSlot(t *testing.T) {
	g := NewGate(1, 10*time.Millisecond)
	release, done := make(chan struct{}), make(chan struct{})
	g.Run(context.Background(), func() { <-release; close(done) })
	close(release)
	<-done
	deadline := time.Now().Add(time.Second)
	for {
		err := g.Run(context.Background(), func() {})
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the slot was not freed: %v", err)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestGateCancelled(t *testing.T) {
	g := NewGate(1, time.Minute)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	release := make(chan struct{})
	defer close(release)
	if err := g.Run(ctx, func() { <-release }); !errors.Is(err, ErrSlow) {
		t.Fatalf("Run = %v, want ErrSlow on a done context", err)
	}
}
