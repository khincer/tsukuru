package fake

import (
	"context"
	"errors"
	"testing"

	"tsukuru/node/internal/provider"
)

// CreateSession lists a new session in the folder, records the call and starts the run the
// prompt scripts, like SendPrompt.
func TestFakeCreateSession(t *testing.T) {
	f, ch := connect(t)
	if !f.Capabilities().StartSession {
		t.Fatal("the fake must report start_session")
	}
	id, err := f.CreateSession(context.Background(), "/work/repo", "build it")
	if err != nil || id != "fake-ses-1" {
		t.Fatalf("CreateSession = %q, %v; want fake-ses-1", id, err)
	}
	ss, _ := f.Sessions(context.Background())
	if len(ss) != 1 || ss[0].ID != id || ss[0].Directory != "/work/repo" {
		t.Fatalf("sessions = %+v, want the new one in /work/repo", ss)
	}
	if len(f.Calls) != 1 || f.Calls[0] != (Call{Method: "CreateSession", Dir: "/work/repo", Text: "build it"}) {
		t.Fatalf("calls = %+v", f.Calls)
	}
	evs := next(t, ch, 2)
	if evs[0].Type != provider.SessionStatus || evs[0].SessionID != id || evs[1].Type != provider.PermissionAsked {
		t.Fatalf("events = %+v, want busy then asked for the new session", evs)
	}
	if id2, _ := f.CreateSession(context.Background(), "/work/repo", "again"); id2 != "fake-ses-2" {
		t.Fatalf("second id = %q, want fake-ses-2", id2)
	}
}

// CreateSessionErr fails before anything exists; a failing OnPrompt leaves the session
// listed and returns its id with the error.
func TestFakeCreateSessionErr(t *testing.T) {
	f, _ := connect(t)
	f.CreateSessionErr = errors.New("boom")
	if id, err := f.CreateSession(context.Background(), "/w", "x"); id != "" || err == nil {
		t.Fatalf("CreateSession = %q, %v; want an error and no id", id, err)
	}
	if ss, _ := f.Sessions(context.Background()); len(ss) != 0 {
		t.Fatalf("sessions = %+v, want none", ss)
	}
	f.CreateSessionErr = nil
	f.OnPrompt = func(Call) ([]provider.Event, error) { return nil, errors.New("prompt failed") }
	if id, err := f.CreateSession(context.Background(), "/w", "x"); id == "" || err == nil {
		t.Fatalf("CreateSession = %q, %v; want the id and the error", id, err)
	}
}
