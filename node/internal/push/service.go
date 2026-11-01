package push

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

const (
	pollEvery   = 5 * time.Minute
	receiptWait = 15 * time.Minute // a ticket is asked about only once this old
	receiptDrop = 24 * time.Hour   // Expo keeps receipts about a day
)

type TokenStore interface {
	ActivePushTokens(ctx context.Context) ([]string, error)
	DeletePushTokenByValue(ctx context.Context, token string) error
}

// Service sends the approvals push to every active token and prunes the ones Expo reports as
// unregistered (ticket, then receipt). Receipt state is in memory: a restart forgets it.
type Service struct {
	Store  TokenStore
	Client *Client
	Clock  Clock
	Log    *slog.Logger
	Ctx    context.Context

	mu      sync.Mutex
	pending map[string]pendingReceipt // ticket id -> where it went
	armed   bool                      // a poll is scheduled
}

type pendingReceipt struct {
	token Token
	at    time.Time
}

func (s *Service) clock() Clock {
	if s.Clock != nil {
		return s.Clock
	}
	return realClock{}
}

func (s *Service) ctx() context.Context {
	if s.Ctx != nil {
		return s.Ctx
	}
	return context.Background()
}

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.New(slog.DiscardHandler)
}

// Notify sends body to every active token: false when nobody was addressed (the gap stays
// unspent), true once a send was attempted, even if it failed.
func (s *Service) Notify(body string) bool {
	ctx := s.ctx()
	tokens, err := s.Store.ActivePushTokens(ctx)
	if err != nil {
		s.log().Warn("push tokens unavailable")
	}
	if len(tokens) == 0 {
		return false
	}
	msgs := make([]Message, len(tokens))
	for i, t := range tokens {
		msgs[i] = Message{To: Token(t), Title: "Tsukuru", Body: body,
			Data: map[string]string{"kind": "approvals"}, ChannelID: "approvals", Priority: "high"}
	}
	tickets, err := s.Client.Send(ctx, msgs)
	if err != nil {
		s.log().Warn("push send failed")
	}
	now := s.clock().Now()
	for i, tk := range tickets {
		switch {
		case tk.DeviceNotRegistered():
			s.forget(string(msgs[i].To))
		case tk.Status == "ok" && tk.ID != "":
			s.track(tk.ID, msgs[i].To, now)
		}
	}
	return true
}

func (s *Service) forget(token string) {
	if err := s.Store.DeletePushTokenByValue(s.ctx(), token); err != nil {
		s.log().Warn("push token cleanup failed")
	}
}

func (s *Service) track(id string, t Token, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending == nil {
		s.pending = map[string]pendingReceipt{}
	}
	s.pending[id] = pendingReceipt{token: t, at: now}
	s.arm()
}

// arm schedules a poll while receipts are pending; callers hold s.mu.
func (s *Service) arm() {
	if !s.armed && len(s.pending) > 0 && s.ctx().Err() == nil { // none after shutdown
		s.armed = true
		s.clock().AfterFunc(pollEvery, s.poll)
	}
}

// poll asks for receipts of old-enough tickets, drops those past receiptDrop and re-arms.
func (s *Service) poll() {
	now := s.clock().Now()
	var ids []string
	s.mu.Lock()
	s.armed = false
	for id, p := range s.pending {
		switch age := now.Sub(p.at); {
		case age >= receiptDrop:
			delete(s.pending, id)
		case age >= receiptWait:
			ids = append(ids, id)
		}
	}
	s.mu.Unlock()

	var got map[string]Receipt
	if len(ids) > 0 {
		var err error
		if got, err = s.Client.Receipts(s.ctx(), ids); err != nil {
			s.log().Warn("push receipts failed")
		}
	}
	s.mu.Lock()
	var dead []string
	for id, r := range got {
		if p, ok := s.pending[id]; ok {
			delete(s.pending, id)
			if r.DeviceNotRegistered() {
				dead = append(dead, string(p.token))
			}
		}
	}
	s.arm()
	s.mu.Unlock()
	for _, t := range dead {
		s.forget(t)
	}
}
