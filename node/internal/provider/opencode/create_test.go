package opencode

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"tsukuru/node/internal/provider"
)

// connectedV2Adapter is connectedV2 returning the adapter too.
func connectedV2Adapter(t *testing.T) (*Adapter, func() []string, func(string), func(int)) {
	t.Helper()
	var a *Adapter
	stub, _ := connectedV2(t, func(x *Adapter) { a = x })
	return a, stub.Bodies, stub.Conflict, stub.FailCreate
}

// 2.x creates the session bound to the folder through location.directory, with the empty
// rule list the adapter always sends, then queues the prompt on the existing prompt route.
func TestCreateSessionV2InDir(t *testing.T) {
	a, bodies, _, _ := connectedV2Adapter(t)
	dir := `C:\work\repo`
	id, err := a.CreateSession(bg, dir, "build it")
	if err != nil || id != "ses_1" {
		t.Fatalf("CreateSession = %q, %v; want ses_1", id, err)
	}
	want := []string{
		`POST /api/session {"location":{"directory":"C:\\work\\repo"},"permissions":[]}`,
		`POST /api/session/ses_1/prompt {"delivery":"queue","text":"build it"}`,
	}
	if got := bodies(); !slices.Equal(got, want) {
		t.Fatalf("requests\n got %q\nwant %q", got, want)
	}
	ss, err := a.Sessions(bg)
	if err != nil || len(ss) != 1 || ss[0].ID != id || ss[0].Directory != dir {
		t.Fatalf("sessions = %+v, %v; want the new session in the folder", ss, err)
	}
}

// A session whose prompt fails is returned with a fixed error; a failed creation has no id.
// Neither error carries the folder, the prompt or the server's answer.
func TestCreateSessionV2Failures(t *testing.T) {
	a, _, conflict, failCreate := connectedV2Adapter(t)
	conflict("ses_1")
	id, err := a.CreateSession(bg, `C:\SECRET-DIR`, "SECRET-PROMPT")
	if id != "ses_1" || !errors.Is(err, errFirstPrompt) {
		t.Fatalf("prompt fails: %q, %v; want ses_1 and errFirstPrompt", id, err)
	}
	failCreate(500)
	id, err = a.CreateSession(bg, `C:\SECRET-DIR`, "SECRET-PROMPT")
	if id != "" || !errors.Is(err, errCreate) {
		t.Fatalf("create fails: %q, %v; want errCreate", id, err)
	}
	for _, e := range []error{errFirstPrompt, errCreate} {
		if strings.Contains(e.Error(), "SECRET") || strings.Contains(e.Error(), "/api/") {
			t.Fatalf("error %q is not fixed text", e)
		}
	}
}

// 1.x (unverified live) scopes the creation by a directory query parameter and sends the
// prompt with prompt_async.
func TestCreateSessionV1(t *testing.T) {
	stub, a, _ := connected(t, "")
	dir := `C:\work\repo`
	id, err := a.CreateSession(bg, dir, "build it")
	if err != nil || id == "" {
		t.Fatalf("CreateSession = %q, %v", id, err)
	}
	if got := stub.Sessions(); len(got) != 1 || strings.TrimSpace(got[0]) != `{"permission":[]}` {
		t.Fatalf("create bodies = %q", got)
	}
	if got := stub.CreatedIn(); !slices.Equal(got, []string{dir}) {
		t.Fatalf("created in %q, want %q", got, dir)
	}
	if stub.Prompts() != 1 {
		t.Fatalf("prompts = %d, want 1", stub.Prompts())
	}
	ss, _ := a.Sessions(bg)
	if len(ss) != 1 || ss[0].Directory != dir {
		t.Fatalf("sessions = %+v", ss)
	}
}

// The 1.x folder travels in the query string, which the client's errors would otherwise
// name: the creation error is fixed text.
func TestCreateSessionV1ErrorHidesDirectory(t *testing.T) {
	stub, a, _ := connected(t, "")
	stub.FailCreate(500)
	id, err := a.CreateSession(bg, `C:\SECRET-DIR`, "SECRET-PROMPT")
	if id != "" || !errors.Is(err, errCreate) || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("CreateSession = %q, %v; want errCreate without the folder", id, err)
	}
}

func TestOpenCodeCanStartSessions(t *testing.T) {
	a, _, _, _ := connectedV2Adapter(t)
	if !a.Capabilities().StartSession {
		t.Fatal("OpenCode must report start_session")
	}
	var _ provider.Provider = a
}
