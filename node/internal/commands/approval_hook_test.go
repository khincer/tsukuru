package commands

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/fake"
)

// hooked is a Service whose OnApproval records every call, in order. The hook runs on the
// caller's goroutine under mu, so the slice needs no lock.
func hooked(t *testing.T) (*Service, *fake.Fake, *[]ApprovalEvent) {
	t.Helper()
	f := fake.New()
	svc, _ := newService(t, f)
	var got []ApprovalEvent
	svc.OnApproval = func(e ApprovalEvent) { got = append(got, e) }
	return svc, f, &got
}

func idle(sid string) provider.Event {
	return provider.Event{Type: provider.SessionStatus, SessionID: sid, Raw: []byte(`{"status":{"type":"idle"}}`)}
}

func replied(sid, pid string) provider.Event {
	return provider.Event{Type: provider.PermissionReplied, SessionID: sid, PermissionID: pid}
}

func wantHooks(t *testing.T, got []ApprovalEvent, want ...ApprovalEvent) {
	t.Helper()
	if !reflect.DeepEqual(got, want) && (len(got) != 0 || len(want) != 0) {
		t.Fatalf("hook calls:\n got %+v\nwant %+v", got, want)
	}
}

// NE-7.S1
func TestApprovalHookAskedFiresOnceAfterAppend(t *testing.T) {
	svc, _, got := hooked(t)
	ask(t, svc, "s1", "p1")
	wantHooks(t, *got, ApprovalEvent{Asked: true, SessionID: "s1", PermissionID: "p1"})
}

// NE-7.S2
func TestApprovalHookLiveRepliedResolvesOnce(t *testing.T) {
	svc, _, got := hooked(t)
	ask(t, svc, "s1", "p1")
	if err := svc.Ingest(ctx, replied("s1", "p1")); err != nil {
		t.Fatal(err)
	}
	wantHooks(t, *got,
		ApprovalEvent{Asked: true, SessionID: "s1", PermissionID: "p1"},
		ApprovalEvent{SessionID: "s1", PermissionID: "p1"})
}

// A replied with an open command goes through the transactional path; it still resolves once.
func TestApprovalHookRepliedWithOpenCommandResolvesOnce(t *testing.T) {
	svc, f, got := hooked(t)
	ackCommand(t, svc, f)
	*got = nil
	if err := svc.Ingest(ctx, replied("s1", "p1")); err != nil {
		t.Fatal(err)
	}
	wantHooks(t, *got, ApprovalEvent{SessionID: "s1", PermissionID: "p1"})
}

// The command reaching SUCCEEDED settles the card even when no replied event was seen.
func TestApprovalHookSucceededWithoutRepliedResolves(t *testing.T) {
	svc, f, got := hooked(t)
	ackCommand(t, svc, f)
	*got = nil
	if err := svc.Ingest(ctx, idle("s1")); err != nil {
		t.Fatal(err)
	}
	wantHooks(t, *got, ApprovalEvent{SessionID: "s1", PermissionID: "p1"})
}

// replied then idle (the usual order) must not resolve twice.
func TestApprovalHookRepliedThenSucceededResolvesOnce(t *testing.T) {
	svc, f, got := hooked(t)
	ackCommand(t, svc, f)
	*got = nil
	for _, ev := range []provider.Event{replied("s1", "p1"), idle("s1")} {
		if err := svc.Ingest(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	wantHooks(t, *got, ApprovalEvent{SessionID: "s1", PermissionID: "p1"})
}

// A command REJECTED because the provider says the permission is already resolved settles it.
func TestApprovalHookAlreadyResolvedFromProviderResolves(t *testing.T) {
	svc, f, got := hooked(t)
	ask(t, svc, "s1", "p1")
	f.ResolveExternally("p1") // the provider now answers ErrAlreadyResolved; its event stays queued
	*got = nil
	if _, err := svc.Approve(ctx, "p1", provider.Once); err != nil {
		t.Fatal(err)
	}
	wantHooks(t, *got, ApprovalEvent{SessionID: "s1", PermissionID: "p1"})
}

// A permission the log already settles fires nothing again.
func TestApprovalHookAlreadyResolvedFromLogDoesNotFire(t *testing.T) {
	svc, _, got := hooked(t)
	ask(t, svc, "s1", "p1")
	if err := svc.Ingest(ctx, replied("s1", "p1")); err != nil {
		t.Fatal(err)
	}
	*got = nil
	if _, err := svc.Approve(ctx, "p1", provider.Once); err != nil {
		t.Fatal(err)
	}
	wantHooks(t, *got)
}

// Deviation A1: FAILED and CANCELLED keep the card retryable (Store.Pending), so neither
// resolves, and node.abort alone resolves nothing.
func TestApprovalHookAbortAndFailureDoNotResolve(t *testing.T) {
	t.Run("abort", func(t *testing.T) {
		svc, f, got := hooked(t)
		ackCommand(t, svc, f)
		*got = nil
		if _, _, err := svc.AbortKeyed(ctx, "", "s1"); err != nil {
			t.Fatal(err)
		}
		wantHooks(t, *got)
	})
	t.Run("session error fails the command", func(t *testing.T) {
		svc, f, got := hooked(t)
		ackCommand(t, svc, f)
		*got = nil
		if err := svc.Ingest(ctx, provider.Event{Type: provider.SessionError, SessionID: "s1", Raw: []byte(`{"error":{"data":{"message":"x"}}}`)}); err != nil {
			t.Fatal(err)
		}
		wantHooks(t, *got)
	})
	t.Run("provider failure", func(t *testing.T) {
		svc, f, got := hooked(t)
		ask(t, svc, "s1", "p1")
		f.OnReply = func(fake.Call) ([]provider.Event, error) { return nil, errors.New("boom") }
		*got = nil
		if _, err := svc.Approve(ctx, "p1", provider.Once); err != nil {
			t.Fatal(err)
		}
		wantHooks(t, *got)
	})
}

// NE-7.S8: the event carries identifiers only, and a sentinel in Raw never reaches it.
func TestApprovalEventCarriesIdentifiersOnly(t *testing.T) {
	typ := reflect.TypeOf(ApprovalEvent{})
	want := map[string]reflect.Kind{"Asked": reflect.Bool, "SessionID": reflect.String, "PermissionID": reflect.String}
	if typ.NumField() != len(want) {
		t.Fatalf("ApprovalEvent has %d fields, want %d", typ.NumField(), len(want))
	}
	for i := range typ.NumField() {
		f := typ.Field(i)
		if k, ok := want[f.Name]; !ok || f.Type.Kind() != k {
			t.Fatalf("unexpected field %s %s", f.Name, f.Type)
		}
	}

	svc, _, got := hooked(t)
	const sentinel = "SENTINEL-RAW-0123"
	raw := []byte(`{"title":"` + sentinel + `","tool":{"input":"` + sentinel + `"}}`)
	if err := svc.Ingest(ctx, provider.Event{Type: provider.PermissionAsked, SessionID: "s1", PermissionID: "p1", Raw: raw}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Ingest(ctx, provider.Event{Type: provider.PermissionReplied, SessionID: "s1", PermissionID: "p1", Raw: raw}); err != nil {
		t.Fatal(err)
	}
	if len(*got) != 2 {
		t.Fatalf("hook calls = %+v, want 2", *got)
	}
	if s := fmt.Sprintf("%+v %#v", *got, *got); strings.Contains(s, sentinel) {
		t.Fatalf("the Raw sentinel reached the hook: %s", s)
	}
}

// NE-7.S10: an append or commit that fails fires nothing. (The store has no duplicate
// rejection, so a failed write is the only case: duplicate asks are deduped by the shell.)
func TestApprovalHookNotCalledWhenWriteFails(t *testing.T) {
	t.Run("asked append fails", func(t *testing.T) {
		svc, _, got := hooked(t)
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		if err := svc.Ingest(cctx, provider.Event{Type: provider.PermissionAsked, SessionID: "s1", PermissionID: "p1"}); err == nil {
			t.Fatal("Ingest on a cancelled ctx succeeded")
		}
		wantHooks(t, *got)
	})
	t.Run("replied append fails", func(t *testing.T) {
		svc, _, got := hooked(t)
		ask(t, svc, "s1", "p1")
		*got = nil
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		if err := svc.Ingest(cctx, replied("s1", "p1")); err == nil {
			t.Fatal("Ingest on a cancelled ctx succeeded")
		}
		wantHooks(t, *got)
	})
	t.Run("replied transaction rolls back", func(t *testing.T) {
		svc, f, got := hooked(t)
		ackCommand(t, svc, f)
		*got = nil
		boom := errors.New("boom")
		svc.injectFault = func() error { return boom }
		if err := svc.Ingest(ctx, replied("s1", "p1")); !errors.Is(err, boom) {
			t.Fatalf("Ingest = %v, want boom", err)
		}
		wantHooks(t, *got)
	})
	t.Run("succeeded transaction rolls back", func(t *testing.T) {
		svc, f, got := hooked(t)
		ackCommand(t, svc, f)
		*got = nil
		boom := errors.New("boom")
		svc.injectFault = func() error { return boom }
		if err := svc.Ingest(ctx, idle("s1")); !errors.Is(err, boom) {
			t.Fatalf("Ingest = %v, want boom", err)
		}
		wantHooks(t, *got)
	})
}

// NE-7.S7 at the Service: a nil hook changes nothing.
func TestApprovalHookNilIsNoOp(t *testing.T) {
	f := fake.New()
	svc, _ := newService(t, f)
	ackCommand(t, svc, f)
	for _, ev := range []provider.Event{replied("s1", "p1"), idle("s1")} {
		if err := svc.Ingest(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
}

// Reconcile appends its synthetic replied rows without Ingest, so it never fires the hook (NE-7.S6).
func TestApprovalHookReconcileDoesNotFire(t *testing.T) {
	svc, _, got := hooked(t)
	ask(t, svc, "s1", "p1") // the fake never held p1, so reconcile expires it
	*got = nil
	if err := svc.ReconcileApprovals(ctx); err != nil {
		t.Fatal(err)
	}
	wantHooks(t, *got)
}
