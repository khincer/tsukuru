package push

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeExpo records requests and answers through a per-call handler.
type fakeExpo struct {
	mu      sync.Mutex
	bodies  [][]byte
	auths   []string
	paths   []string
	handler func(call int, body []byte, w http.ResponseWriter)
	srv     *httptest.Server
}

func newFakeExpo(t *testing.T, h func(call int, body []byte, w http.ResponseWriter)) *fakeExpo {
	t.Helper()
	f := &fakeExpo{handler: h}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.bodies = append(f.bodies, b)
		f.auths = append(f.auths, r.Header.Get("Authorization"))
		f.paths = append(f.paths, r.URL.Path)
		call := len(f.bodies)
		f.mu.Unlock()
		f.handler(call, b, w)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeExpo) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.bodies)
}

// okTickets answers every message in a send body with an ok ticket.
func okTickets(call int, body []byte, w http.ResponseWriter) {
	var msgs []map[string]any
	_ = json.Unmarshal(body, &msgs)
	out := make([]map[string]any, len(msgs))
	for i := range msgs {
		out[i] = map[string]any{"status": "ok", "id": fmt.Sprintf("t%d-%d", call, i)}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": out})
}

type sleeper struct{ got []time.Duration }

func (s *sleeper) sleep(_ context.Context, d time.Duration) error {
	s.got = append(s.got, d)
	return nil
}

func logCapture() (*slog.Logger, *bytes.Buffer) {
	var buf bytes.Buffer
	return slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})), &buf
}

func newClient(f *fakeExpo, s *sleeper, lg *slog.Logger) *Client {
	return &Client{BaseURL: f.srv.URL, Sleep: s.sleep, Logger: lg}
}

func messages(n int) []Message {
	ms := make([]Message, n)
	for i := range ms {
		ms[i] = Message{To: Token(fmt.Sprintf("ExponentPushToken[tok%d]", i)), Title: "Tsukuru", Body: "b"}
	}
	return ms
}

func TestSendBatchesAtMost100AndKeepsTicketOrder(t *testing.T) {
	f := newFakeExpo(t, okTickets)
	c := newClient(f, &sleeper{}, nil)
	tickets, err := c.Send(context.Background(), messages(250))
	if err != nil {
		t.Fatal(err)
	}
	if f.calls() != 3 {
		t.Fatalf("requests = %d, want 3", f.calls())
	}
	for i, b := range f.bodies {
		var ms []map[string]any
		if err := json.Unmarshal(b, &ms); err != nil {
			t.Fatal(err)
		}
		if len(ms) > 100 {
			t.Fatalf("request %d carries %d messages", i, len(ms))
		}
	}
	if f.paths[0] != "/--/api/v2/push/send" {
		t.Fatalf("path = %q", f.paths[0])
	}
	if len(tickets) != 250 {
		t.Fatalf("tickets = %d", len(tickets))
	}
	if tickets[0].ID != "t1-0" || tickets[100].ID != "t2-0" || tickets[249].ID != "t3-49" {
		t.Fatalf("tickets out of order: %q %q %q", tickets[0].ID, tickets[100].ID, tickets[249].ID)
	}
}

func TestSendWireFormat(t *testing.T) {
	f := newFakeExpo(t, okTickets)
	c := newClient(f, &sleeper{}, nil)
	m := Message{To: Token(sentinel), Title: "Tsukuru", Body: "hi", Data: map[string]string{"kind": "approvals"}, ChannelID: "approvals", Priority: "high"}
	if _, err := c.Send(context.Background(), []Message{m}); err != nil {
		t.Fatal(err)
	}
	var got []map[string]any
	_ = json.Unmarshal(f.bodies[0], &got)
	g := got[0]
	if g["to"] != sentinel || g["title"] != "Tsukuru" || g["body"] != "hi" || g["channelId"] != "approvals" || g["priority"] != "high" {
		t.Fatalf("wire message = %v", g)
	}
	if d, _ := g["data"].(map[string]any); d["kind"] != "approvals" {
		t.Fatalf("data = %v", g["data"])
	}
}

func TestSendEmptyMakesNoRequest(t *testing.T) {
	f := newFakeExpo(t, okTickets)
	tk, err := newClient(f, &sleeper{}, nil).Send(context.Background(), nil)
	if err != nil || len(tk) != 0 || f.calls() != 0 {
		t.Fatalf("tickets=%v err=%v calls=%d", tk, err, f.calls())
	}
}

func TestSendBearerOnlyWhenConfigured(t *testing.T) {
	const access = "ACCESS-SENTINEL-xyz"
	f := newFakeExpo(t, okTickets)
	lg, buf := logCapture()
	c := newClient(f, &sleeper{}, lg)
	if _, err := c.Send(context.Background(), messages(1)); err != nil {
		t.Fatal(err)
	}
	if f.auths[0] != "" {
		t.Fatalf("Authorization without access token = %q", f.auths[0])
	}
	c.AccessToken = access
	if _, err := c.Send(context.Background(), messages(1)); err != nil {
		t.Fatal(err)
	}
	if f.auths[1] != "Bearer "+access {
		t.Fatalf("Authorization = %q", f.auths[1])
	}
	if strings.Contains(buf.String(), access) {
		t.Fatalf("access token logged: %s", buf.String())
	}
}

func TestSendRetriesOn429And5xxWithBackoff(t *testing.T) {
	for _, code := range []int{429, 500, 503} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			f := newFakeExpo(t, func(call int, body []byte, w http.ResponseWriter) {
				if call < 3 {
					w.WriteHeader(code)
					return
				}
				okTickets(call, body, w)
			})
			s := &sleeper{}
			tickets, err := newClient(f, s, nil).Send(context.Background(), messages(2))
			if err != nil {
				t.Fatal(err)
			}
			if f.calls() != 3 || len(tickets) != 2 || tickets[0].Status != "ok" {
				t.Fatalf("calls=%d tickets=%+v", f.calls(), tickets)
			}
			if len(s.got) != 2 || s.got[0] != time.Second || s.got[1] != 2*time.Second {
				t.Fatalf("backoff = %v, want [1s 2s]", s.got)
			}
		})
	}
}

func TestSendGivesUpAfterThreeAttempts(t *testing.T) {
	f := newFakeExpo(t, func(_ int, _ []byte, w http.ResponseWriter) { w.WriteHeader(500) })
	s := &sleeper{}
	tickets, err := newClient(f, s, nil).Send(context.Background(), messages(2))
	if err == nil {
		t.Fatal("want error")
	}
	var se *StatusError
	if !errors.As(err, &se) || se.Status != 500 {
		t.Fatalf("err = %v, want StatusError 500", err)
	}
	if f.calls() != 3 || len(s.got) != 2 {
		t.Fatalf("calls=%d sleeps=%v", f.calls(), s.got)
	}
	if len(tickets) != 2 || tickets[0].Status != "error" || tickets[1].Status != "error" {
		t.Fatalf("failed chunk must yield aligned error tickets, got %+v", tickets)
	}
}

func TestSendDoesNotRetryOtherClientErrors(t *testing.T) {
	f := newFakeExpo(t, func(_ int, _ []byte, w http.ResponseWriter) { w.WriteHeader(400) })
	s := &sleeper{}
	_, err := newClient(f, s, nil).Send(context.Background(), messages(1))
	if err == nil || f.calls() != 1 || len(s.got) != 0 {
		t.Fatalf("err=%v calls=%d sleeps=%v", err, f.calls(), s.got)
	}
}

func TestSendNeverLeaksBodyOrTokenInLogsOrErrors(t *testing.T) {
	echo := func(code int, body string) func(int, []byte, http.ResponseWriter) {
		return func(_ int, _ []byte, w http.ResponseWriter) {
			w.WriteHeader(code)
			_, _ = io.WriteString(w, strings.ReplaceAll(body, "TOKEN", sentinel))
		}
	}
	cases := map[string]func(int, []byte, http.ResponseWriter){
		"500 echo":      echo(500, `{"errors":[{"message":"bad TOKEN"}]}`),
		"400 echo":      echo(400, `{"errors":[{"message":"bad TOKEN"}]}`),
		"200 garbage":   echo(200, `not json TOKEN`),
		"200 mismatch":  echo(200, `{"data":[]}`),
		"200 top error": echo(200, `{"errors":[{"message":"TOKEN"}]}`),
	}
	for name, h := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFakeExpo(t, h)
			lg, buf := logCapture()
			c := newClient(f, &sleeper{}, lg)
			c.AccessToken = "ACCESS-SENTINEL"
			tickets, err := c.Send(context.Background(), []Message{{To: Token(sentinel)}})
			if err == nil {
				t.Fatal("want error")
			}
			surfaces := buf.String() + err.Error() + fmt.Sprintf("%+v", tickets)
			for _, secret := range []string{"SENTINEL", "ExponentPushToken", "errors", "garbage"} {
				if strings.Contains(surfaces, secret) {
					t.Fatalf("%q leaked in %q", secret, surfaces)
				}
			}
			if name == "500 echo" && !strings.Contains(buf.String(), "status=500") {
				t.Fatalf("status code must be logged, got %q", buf.String())
			}
		})
	}
}

func TestSendTransportErrorIsFixed(t *testing.T) {
	f := newFakeExpo(t, okTickets)
	url := f.srv.URL
	f.srv.Close()
	lg, buf := logCapture()
	c := &Client{BaseURL: url, Sleep: (&sleeper{}).sleep, Logger: lg}
	_, err := c.Send(context.Background(), []Message{{To: Token(sentinel)}})
	if err == nil {
		t.Fatal("want error")
	}
	if strings.Contains(err.Error(), "127.0.0.1") || strings.Contains(buf.String(), "127.0.0.1") {
		t.Fatalf("transport detail leaked: %v %s", err, buf.String())
	}
}

func TestSendSurfacesDeviceNotRegisteredTicket(t *testing.T) {
	f := newFakeExpo(t, func(_ int, _ []byte, w http.ResponseWriter) {
		_, _ = io.WriteString(w, `{"data":[{"status":"ok","id":"a"},{"status":"error","message":"echo `+sentinel+`","details":{"error":"DeviceNotRegistered"}}]}`)
	})
	tickets, err := newClient(f, &sleeper{}, nil).Send(context.Background(), messages(2))
	if err != nil {
		t.Fatal(err)
	}
	if tickets[0].DeviceNotRegistered() || !tickets[1].DeviceNotRegistered() {
		t.Fatalf("tickets = %+v", tickets)
	}
	if strings.Contains(fmt.Sprintf("%+v %#v", tickets[1], tickets[1]), "SENTINEL") {
		t.Fatal("ticket kept the Expo message")
	}
}

func TestSendReadsAtMost1MiB(t *testing.T) {
	f := newFakeExpo(t, func(_ int, _ []byte, w http.ResponseWriter) {
		_, _ = io.WriteString(w, `{"data":[{"status":"ok","id":"`)
		_, _ = w.Write(bytes.Repeat([]byte("a"), 2<<20))
		_, _ = io.WriteString(w, `"}]}`)
	})
	_, err := newClient(f, &sleeper{}, nil).Send(context.Background(), messages(1))
	if err == nil {
		t.Fatal("oversized body must fail, not be parsed")
	}
}

func TestSendStopsOnContextCancelDuringBackoff(t *testing.T) {
	f := newFakeExpo(t, func(_ int, _ []byte, w http.ResponseWriter) { w.WriteHeader(500) })
	ctx, cancel := context.WithCancel(context.Background())
	c := newClient(f, &sleeper{}, nil)
	c.Sleep = func(context.Context, time.Duration) error { cancel(); return ctx.Err() }
	_, err := c.Send(ctx, messages(1))
	if !errors.Is(err, context.Canceled) || f.calls() != 1 {
		t.Fatalf("err=%v calls=%d", err, f.calls())
	}
}
