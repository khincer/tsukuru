package opencode

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/opencode/ocstub"
)

var bg = context.Background()

func TestReplyErrors(t *testing.T) {
	tests := []struct {
		name         string
		status       int
		body         string
		resolved     bool
		wantContains []string
	}{
		{"lost race", 404, `{"_tag":"PermissionNotFoundError","requestID":"per_1","message":"SECRETBODY"}`, true, []string{"POST", "/permission/per_1/reply", "404"}},
		{"other 404", 404, `{"_tag":"SessionNotFoundError","message":"SECRETBODY"}`, false, []string{"404", "SessionNotFoundError"}},
		{"untagged 404", 404, `not json SECRETBODY`, false, []string{"404"}},
		{"server error", 500, `{"_tag":"StubFailure","message":"SECRETBODY"}`, false, []string{"500", "StubFailure"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			err := newClient(srv.URL, "s3cret").ReplyPermission(bg, "s1", "per_1", provider.Once)
			if err == nil {
				t.Fatal("want error")
			}
			if errors.Is(err, provider.ErrAlreadyResolved) != tc.resolved {
				t.Fatalf("Is(ErrAlreadyResolved)=%v, want %v (%v)", !tc.resolved, tc.resolved, err)
			}
			for _, s := range tc.wantContains {
				if !strings.Contains(err.Error(), s) {
					t.Errorf("error %q lacks %q", err, s)
				}
			}
			for _, s := range []string{"SECRETBODY", "s3cret", "Authorization", "Basic"} {
				if strings.Contains(err.Error(), s) {
					t.Errorf("error %q leaks %q", err, s)
				}
			}
		})
	}
}

func TestRequestShape(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := new(strings.Builder)
		b := make([]byte, 512)
		n, _ := r.Body.Read(b)
		buf.Write(b[:n])
		got = append(got, r.Method+" "+r.URL.Path+" "+buf.String())
		if strings.HasSuffix(r.URL.Path, "prompt_async") {
			w.WriteHeader(204)
			return
		}
		w.Write([]byte("true"))
	}))
	defer srv.Close()
	c := newClient(srv.URL, "")
	for _, err := range []error{
		c.ReplyPermission(bg, "s1", "per 1", provider.Reject),
		c.SendPrompt(bg, "s1", "hi"),
		c.Abort(bg, "s1"),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	want := []string{
		`POST /permission/per 1/reply {"reply":"reject"}`,
		`POST /session/s1/prompt_async {"parts":[{"text":"hi","type":"text"}]}`,
		`POST /session/s1/abort `,
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestAuthHeader(t *testing.T) {
	for _, tc := range []struct{ pw, wantUser, wantPass string }{{"", "", ""}, {"s3cret", "opencode", "s3cret"}} {
		var hdr string
		var user, pass string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hdr = r.Header.Get("Authorization")
			user, pass, _ = r.BasicAuth()
			w.Write([]byte(`{"healthy":true,"version":"1.18.33"}`))
		}))
		h, err := newClient(srv.URL, tc.pw).Health(bg)
		srv.Close()
		if err != nil || !h.Healthy || h.Version != "1.18.33" {
			t.Fatalf("health %+v err %v", h, err)
		}
		if tc.pw == "" && hdr != "" {
			t.Fatalf("empty password must send no Authorization header, got %q", hdr)
		}
		if user != tc.wantUser || pass != tc.wantPass {
			t.Fatalf("basic auth %q:%q, want %q:%q", user, pass, tc.wantUser, tc.wantPass)
		}
	}
}

func TestHealth401(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) }))
	defer srv.Close()
	_, err := newClient(srv.URL, "wrong").Health(bg)
	if err == nil || !strings.Contains(err.Error(), "401") || strings.Contains(err.Error(), "wrong") {
		t.Fatalf("err %v", err)
	}
}

// A real-shaped GET /session body: extra fields are ignored, the mapped ones kept.
func TestSessionsDecode(t *testing.T) {
	var gotReq string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotReq = r.Method + " " + r.URL.RequestURI()
		w.Write([]byte(`[
{"id":"ses_1","slug":"a-b","projectID":"prj_1","directory":"/work/a","title":"First","version":"1.18.33","time":{"created":10,"updated":20},"summary":{"files":1}},
{"id":"ses_2","slug":"c-d","projectID":"prj_2","directory":"/work/b","title":"Second","version":"1.18.33","parentID":"ses_1","time":{"created":30,"updated":40}}]`))
	}))
	defer srv.Close()
	got, err := newClient(srv.URL, "").Sessions(bg)
	if err != nil {
		t.Fatal(err)
	}
	want := []provider.Session{
		{ID: "ses_1", ProjectID: "prj_1", Directory: "/work/a", Title: "First", Updated: 20},
		{ID: "ses_2", ProjectID: "prj_2", Directory: "/work/b", Title: "Second", Updated: 40},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
	if gotReq != "GET /session" { // no scoping params
		t.Fatalf("request %q", gotReq)
	}

	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`[]`)) }))
	defer srv2.Close()
	if got, err := newClient(srv2.URL, "").Sessions(bg); err != nil || len(got) != 0 {
		t.Fatalf("empty list: %+v %v", got, err)
	}
}

func TestSessionsAuthFailure(t *testing.T) {
	stub := ocstub.New("right")
	defer stub.Close()
	stub.AddSession("ses_1")
	_, err := newClient(stub.URL(), "wrong-secret").Sessions(bg)
	if err == nil || !strings.Contains(err.Error(), "401") || strings.Contains(err.Error(), "wrong-secret") {
		t.Fatalf("err %v", err)
	}
	if got, err := newClient(stub.URL(), "right").Sessions(bg); err != nil || len(got) != 1 || got[0].ID != "ses_1" {
		t.Fatalf("right password: %+v %v", got, err)
	}
}

func TestMessages(t *testing.T) {
	stub := ocstub.New("")
	defer stub.Close()
	stub.Ask("s1", "p1")
	stub.Fail("s1")
	c := newClient(stub.URL(), "")
	msgs, err := c.Messages(bg, "s1")
	if err != nil || len(msgs) != 2 || msgs[0].Info.Role != "user" || msgs[1].Info.Role != "assistant" ||
		!strings.Contains(string(msgs[1].Info.Error), "MessageAbortedError") {
		t.Fatalf("%+v %v", msgs, err)
	}
	_, err = c.Messages(bg, "nope")
	if !errors.Is(err, errNotFound) || !strings.HasPrefix(err.Error(), "opencode: GET /session/nope/message: status 404") {
		t.Fatalf("404: %v", err)
	}
	stub.FailMessages(500)
	if _, err = c.Messages(bg, "s1"); err == nil || errors.Is(err, errNotFound) {
		t.Fatalf("500: %v", err)
	}
}

func TestStatusErrorClasses(t *testing.T) {
	tests := []struct {
		name                             string
		status                           int
		body                             string
		notFound, resolved, unauth, gone bool
		text                             string
	}{
		{"session not found", 404, `{"_tag":"SessionNotFoundError","sessionID":"s1","message":"SECRETBODY"}`, true, false, false, true, "opencode: GET /p: status 404 (SessionNotFoundError)"},
		{"location not found", 404, `{"_tag":"LocationNotFoundError","message":"SECRETBODY"}`, true, false, false, false, "opencode: GET /p: status 404 (LocationNotFoundError)"},
		{"permission not found", 404, `{"_tag":"PermissionNotFoundError","requestID":"p1","message":"SECRETBODY"}`, false, true, false, false, "opencode: GET /p: status 404 (PermissionNotFoundError): " + provider.ErrAlreadyResolved.Error()},
		{"untagged 404", 404, `not json SECRETBODY`, true, false, false, false, "opencode: GET /p: status 404"},
		{"unauthorized", 401, `{"_tag":"UnauthorizedError","message":"SECRETBODY"}`, false, false, true, false, "opencode: GET /p: status 401 (UnauthorizedError)"},
		{"unauthorized empty", 401, ``, false, false, true, false, "opencode: GET /p: status 401"},
		{"server error", 500, `{"_tag":"StubFailure","message":"SECRETBODY"}`, false, false, false, false, "opencode: GET /p: status 500 (StubFailure)"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			err := newClient(srv.URL, "s3cret").call(bg, "GET", "/p", nil, nil)
			if err == nil {
				t.Fatal("want error")
			}
			if err.Error() != tc.text {
				t.Errorf("text = %q, want %q", err, tc.text)
			}
			for _, c := range []struct {
				what string
				got  bool
				want bool
			}{
				{"errNotFound", errors.Is(err, errNotFound), tc.notFound},
				{"ErrAlreadyResolved", errors.Is(err, provider.ErrAlreadyResolved), tc.resolved},
				{"errUnauthorized", errors.Is(err, errUnauthorized), tc.unauth},
				{"sessionGone", sessionGone(err), tc.gone},
			} {
				if c.got != c.want {
					t.Errorf("%s = %v, want %v", c.what, c.got, c.want)
				}
			}
			for _, s := range []string{"SECRETBODY", "s3cret", "Authorization", "Basic"} {
				if strings.Contains(err.Error(), s) {
					t.Errorf("error %q leaks %q", err, s)
				}
			}
		})
	}
}

// sessionGone sees through wrapping and ignores every non-status error.
func TestSessionGone(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(404)
		w.Write([]byte(`{"_tag":"SessionNotFoundError"}`))
	}))
	defer srv.Close()
	err := newClient(srv.URL, "").call(bg, "GET", "/p", nil, nil)
	if !sessionGone(fmt.Errorf("resync: %w", err)) {
		t.Error("wrapped SessionNotFoundError must be gone")
	}
	if sessionGone(nil) || sessionGone(errors.New("opencode: GET /p: status 404 (SessionNotFoundError)")) {
		t.Error("nil and plain text errors are never gone")
	}
}
