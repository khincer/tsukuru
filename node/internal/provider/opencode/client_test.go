package opencode

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"tsukuru/node/internal/provider"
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
