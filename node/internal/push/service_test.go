package push

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeStore struct {
	mu      sync.Mutex
	tokens  []string
	deleted []string
}

func (f *fakeStore) ActivePushTokens(context.Context) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.tokens...), nil
}

func (f *fakeStore) DeletePushTokenByValue(_ context.Context, tok string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, tok)
	return nil
}

func (f *fakeStore) gone() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.deleted...)
}

// stubExpo answers send and getReceipts and records every request body.
type stubExpo struct {
	mu       sync.Mutex
	sends    [][]map[string]any
	receipts int
	status   int                            // non-zero forces this status on sends
	ticket   func(i int) map[string]any     // ticket i of a send
	receipt  func(id string) map[string]any // nil = no receipt yet
}

func (e *stubExpo) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	e.mu.Lock()
	defer e.mu.Unlock()
	if strings.HasSuffix(r.URL.Path, "getReceipts") {
		e.receipts++
		var req struct {
			IDs []string `json:"ids"`
		}
		_ = json.Unmarshal(raw, &req)
		data := map[string]any{}
		for _, id := range req.IDs {
			if e.receipt != nil {
				if rc := e.receipt(id); rc != nil {
					data[id] = rc
				}
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
		return
	}
	var msgs []map[string]any
	_ = json.Unmarshal(raw, &msgs)
	e.sends = append(e.sends, msgs)
	if e.status != 0 {
		w.WriteHeader(e.status)
		_, _ = w.Write(raw) // an error body that echoes the tokens
		return
	}
	out := make([]map[string]any, len(msgs))
	for i := range msgs {
		out[i] = e.ticket(i)
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": out})
}

func okTicket(i int) map[string]any {
	return map[string]any{"status": "ok", "id": "r" + string(rune('0'+i))}
}

const tokA, tokB, tokC = "ExponentPushToken[aaa]", "ExponentPushToken[bbb]", "ExponentPushToken[ccc]"

func newService(t *testing.T, tokens []string, e *stubExpo) (*Service, *fakeStore, *fakeClock, *bytes.Buffer) {
	t.Helper()
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)
	st, clk, logs := &fakeStore{tokens: tokens}, newFakeClock(), &bytes.Buffer{}
	lg := slog.New(slog.NewTextHandler(logs, nil))
	c := &Client{BaseURL: srv.URL, Logger: lg, Sleep: func(context.Context, time.Duration) error { return nil }}
	return &Service{Store: st, Client: c, Clock: clk, Log: lg}, st, clk, logs
}

func TestServiceSendsFixedMessageToEveryActiveToken(t *testing.T) {
	e := &stubExpo{ticket: okTicket}
	s, _, _, _ := newService(t, []string{tokA, tokB}, e)
	if !s.Notify("2 approvals waiting") {
		t.Fatal("Notify = false with two tokens")
	}
	if len(e.sends) != 1 || len(e.sends[0]) != 2 {
		t.Fatalf("sends %v, want one request with two messages", e.sends)
	}
	for i, tok := range []string{tokA, tokB} {
		m := e.sends[0][i]
		data, _ := m["data"].(map[string]any)
		if m["to"] != tok || m["title"] != "Tsukuru" || m["body"] != "2 approvals waiting" ||
			m["channelId"] != "approvals" || m["priority"] != "high" || len(data) != 1 || data["kind"] != "approvals" {
			t.Fatalf("message %d = %v", i, m)
		}
	}
}

func TestServiceIsInertWithoutTokens(t *testing.T) {
	e := &stubExpo{ticket: okTicket}
	s, _, clk, _ := newService(t, nil, e)
	if s.Notify("x") {
		t.Fatal("Notify = true with no token")
	}
	clk.advance(48 * time.Hour)
	if len(e.sends) != 0 || e.receipts != 0 {
		t.Fatalf("requests sends=%d receipts=%d, want none", len(e.sends), e.receipts)
	}
}

func TestServiceRemovesTokenOnTicketDeviceNotRegistered(t *testing.T) {
	e := &stubExpo{ticket: func(i int) map[string]any {
		if i == 1 {
			return map[string]any{"status": "error", "message": "echo " + tokB, "details": map[string]any{"error": "DeviceNotRegistered"}}
		}
		return okTicket(i)
	}}
	s, st, _, _ := newService(t, []string{tokA, tokB, tokC}, e)
	s.Notify("x")
	if got := st.gone(); len(got) != 1 || got[0] != tokB {
		t.Fatalf("deleted %v, want only %s", got, tokB)
	}
}

func TestServicePollsReceiptsOnTheClock(t *testing.T) {
	e := &stubExpo{ticket: okTicket, receipt: func(id string) map[string]any {
		if id == "r1" {
			return map[string]any{"status": "error", "details": map[string]any{"error": "DeviceNotRegistered"}}
		}
		return map[string]any{"status": "ok"}
	}}
	s, st, clk, _ := newService(t, []string{tokA, tokB}, e)
	s.Notify("x")
	clk.advance(14 * time.Minute) // polls at 5 and 10 min: tickets are too young
	if e.receipts != 0 {
		t.Fatalf("receipt requests before 15 min = %d", e.receipts)
	}
	clk.advance(time.Minute)
	if e.receipts != 1 || len(st.gone()) != 1 || st.gone()[0] != tokB {
		t.Fatalf("receipts=%d deleted=%v, want 1 request and %s deleted", e.receipts, st.gone(), tokB)
	}
	clk.advance(time.Hour) // every ticket is answered: polling stops
	if e.receipts != 1 {
		t.Fatalf("receipt requests after answer = %d, want 1", e.receipts)
	}
}

func TestServiceDropsUnansweredTicketsAfter24Hours(t *testing.T) {
	e := &stubExpo{ticket: okTicket} // Expo never produces a receipt
	s, st, clk, _ := newService(t, []string{tokA}, e)
	s.Notify("x")
	clk.advance(24 * time.Hour)
	polled := e.receipts
	if polled == 0 {
		t.Fatal("never polled")
	}
	clk.advance(24 * time.Hour)
	if e.receipts != polled || len(st.gone()) != 0 {
		t.Fatalf("receipts %d -> %d, deleted %v: want polling to stop and nothing deleted", polled, e.receipts, st.gone())
	}
}

func TestServiceSendFailureNeverBlocksOrLeaks(t *testing.T) {
	e := &stubExpo{status: 500}
	s, st, _, logs := newService(t, []string{tokA}, e)
	if !s.Notify("x") { // an attempted send spends the gap
		t.Fatal("Notify = false after a failed send")
	}
	out := logs.String()
	if !strings.Contains(out, "push send failed") || strings.Contains(out, "aaa") || len(st.gone()) != 0 {
		t.Fatalf("logs %q deleted %v", out, st.gone())
	}
}
