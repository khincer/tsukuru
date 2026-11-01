package push

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

const (
	pollEvery   = 5 * time.Minute  // how often pending receipts are looked at
	receiptWait = 15 * time.Minute // a ticket is asked about only once it is this old
	receiptDrop = 24 * time.Hour   // Expo keeps receipts about a day; later ones are forgotten
)

// TokenStore is the part of the event store the sender needs.
type TokenStore interface {
	ActivePushTokens(ctx context.Context) ([]string, error)
	DeletePushTokenByValue(ctx context.Context, token string) error
}

// Service sends the approvals push to every active device token and prunes the tokens Expo
// reports as unregistered, from the tickets of a send and later from its receipts. With no
// token registered it does nothing at all. Receipt state is in memory: a restart forgets it,
// and the next send surfaces a dead token in its ticket again.
type Service struct {
	Store  TokenStore
	Client *Client
	Clock  Clock // default: the real clock
	Log    *slog.Logger
	Ctx    context.Context // bounds every request; default: Background

	mu      sync.Mutex
	pending map[string]pendingReceipt // ticket id -> where it went
	timer   func() bool               // non-nil while a poll is armed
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

// Notify sends body to every active token. It reports false when there was nobody to address
// (so the policy keeps its gap), true once a send was attempted, even if Expo failed it.
func (s *Service) Notify(body string) bool {
	ctx := s.ctx()
	tokens, err := s.Store.ActivePushTokens(ctx)
	if err != nil {
		s.log().Warn("push tokens unavailable")
		return false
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

// arm starts the next poll when receipts are pending and none is armed. Callers hold s.mu.
func (s *Service) arm() {
	if s.timer == nil && len(s.pending) > 0 {
		s.timer = s.clock().AfterFunc(pollEvery, s.poll)
	}
}

// Stop cancels the armed poll.
func (s *Service) Stop() {
	s.mu.Lock()
	stop := s.timer
	s.timer, s.pending = nil, nil
	s.mu.Unlock()
	if stop != nil {
		stop()
	}
}

// poll asks for the receipts of tickets old enough, drops the ones past receiptDrop, and
// re-arms while any ticket is still unanswered.
func (s *Service) poll() {
	now := s.clock().Now()
	var ids []string
	s.mu.Lock()
	s.timer = nil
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
