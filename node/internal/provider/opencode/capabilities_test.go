package opencode

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/opencode/ocstub"
)

func TestCapabilitiesConstantBeforeConnect(t *testing.T) {
	a, err := New(NewConfig("http://127.0.0.1:1", ""))
	if err != nil {
		t.Fatal(err)
	}
	want := provider.Capabilities{StartSession: true, PermissionsDurable: true, Transcripts: true}
	if got := a.Capabilities(); got != want {
		t.Fatalf("Capabilities() before Connect = %+v, want %+v", got, want)
	}
}

func TestCapabilitiesQueuedPromptsV2True(t *testing.T) {
	stub := ocstub.NewV2("")
	defer stub.Close()
	a := probeAdapter(t, v2Front(t, stub, "2.0.29"), "")
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	if _, err := a.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	want := provider.Capabilities{StartSession: true, PermissionsDurable: true, Transcripts: true, QueuedPrompts: true, Usage: true}
	if got := a.Capabilities(); got != want {
		t.Fatalf("Capabilities() after v2 Connect = %+v, want %+v", got, want)
	}
}

func TestCapabilitiesQueuedPromptsV1False(t *testing.T) {
	stub := ocstub.New("")
	defer stub.Close()
	a := probeAdapter(t, stub.URL(), "")
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	if _, err := a.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	want := provider.Capabilities{StartSession: true, PermissionsDurable: true, Transcripts: true}
	if got := a.Capabilities(); got != want {
		t.Fatalf("Capabilities() after v1 Connect = %+v, want %+v", got, want)
	}
}

func TestCapabilitiesNoIO(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer srv.Close()
	for name, url := range map[string]string{"reachable": srv.URL, "unreachable": "http://127.0.0.1:1"} {
		t.Run(name, func(t *testing.T) {
			a, err := New(NewConfig(url, ""))
			if err != nil {
				t.Fatal(err)
			}
			if got := a.Capabilities(); !got.PermissionsDurable || !got.Transcripts || !got.StartSession || got.AlwaysReply {
				t.Fatalf("Capabilities() = %+v", got)
			}
		})
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("Capabilities issued %d requests, want 0", n)
	}
}
