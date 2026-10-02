package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"tsukuru/node/internal/events"
)

// touchEvery is the minimum gap between two last_used_at writes of one credential.
const touchEvery = time.Minute

// Creds owns the single-use bootstrap code and the in-memory cache of the active
// credentials. The Node is single-instance by lease, so the cache is authoritative; the
// secrets (code, credentials) are never logged, stored or rendered, only their sha256.
type Creds struct {
	st  *events.Store
	log *slog.Logger
	now func() time.Time // in-package tests replace it

	codeMu sync.Mutex // held across compare + insert + used, so there is exactly one winner
	code   string
	used   bool

	mu     sync.RWMutex
	byHash map[string]*credEntry            // sha256 hex of the credential -> entry; active credentials only
	socks  map[string]map[*sockReg]struct{} // credential id -> its open sockets
}

type credEntry struct {
	id      string
	touched atomic.Int64 // unix ms of the last last_used_at write; 0 until the first
}

type credKey struct{}

// credID is the id of the stored credential that authenticated the request, "" for the static token.
func credID(ctx context.Context) string {
	id, _ := ctx.Value(credKey{}).(string)
	return id
}

func randToken(n int) string {
	b := make([]byte, n)
	rand.Read(b) // crypto/rand.Read never returns an error
	return base64.RawURLEncoding.EncodeToString(b)
}

func hashOf(secret string) string {
	h := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(h[:])
}

// NewCreds generates the bootstrap code and loads the active credentials; call it only
// once the single-instance lease is held.
func NewCreds(ctx context.Context, st *events.Store, log *slog.Logger) (*Creds, error) {
	active, err := st.ActiveCredentials(ctx)
	if err != nil {
		return nil, err
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	c := &Creds{st: st, log: log, now: time.Now, code: randToken(16), byHash: map[string]*credEntry{}}
	for _, a := range active {
		c.byHash[a.Hash] = &credEntry{id: a.ID}
	}
	return c, nil
}

// Code is the bootstrap code, for the one printed pair line.
func (c *Creds) Code() string { return c.code }

func (c *Creds) String() string   { return "api.Creds{***}" }
func (c *Creds) GoString() string { return c.String() }
func (c *Creds) LogValue() slog.Value {
	return slog.StringValue(c.String())
}

// lookup finds the active credential by the hash of what the caller presented.
func (c *Creds) lookup(tok string) (*credEntry, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	e, ok := c.byHash[hashOf(tok)]
	return e, ok
}

// touch records last_used_at, at most once per touchEvery. A failure is logged, never returned.
func (c *Creds) touch(ctx context.Context, e *credEntry) {
	at := c.now()
	last := e.touched.Load()
	if at.UnixMilli()-last < touchEvery.Milliseconds() || !e.touched.CompareAndSwap(last, at.UnixMilli()) {
		return
	}
	if err := c.st.TouchCredential(ctx, e.id, at); err != nil {
		c.log.Warn("credential touch failed", "credential_id", e.id, "err", err)
	}
}

// revoke marks the credential revoked in the DB first (a failed write must not leave a
// memory-only revoke that comes back on restart), then drops it from the cache. found is
// false for an unknown id; an already-revoked id is found and unchanged.
func (c *Creds) revoke(ctx context.Context, id string) (found bool, err error) {
	if found, err = c.st.RevokeCredential(ctx, id); err != nil || !found {
		return found, err
	}
	c.mu.Lock()
	for h, e := range c.byHash { // ponytail: linear scan, a Node has a handful of devices
		if e.id == id {
			delete(c.byHash, h)
		}
	}
	regs := c.socks[id]
	delete(c.socks, id)
	c.mu.Unlock()
	for r := range regs { // outside the lock: a cancel must never run under mu
		r.cancel()
	}
	return true, nil
}

type sockReg struct{ cancel func() }

// watch registers an open socket of credential id so revoke can end it. revoked is true
// when the credential is no longer active: the socket passed auth, then was revoked before
// it registered, and the caller must close it (this re-check is what closes that race).
func (c *Creds) watch(id string, cancel func()) (stop func(), revoked bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	active := false
	for _, e := range c.byHash { // ponytail: linear scan, a Node has a handful of devices
		active = active || e.id == id
	}
	if !active {
		return func() {}, true
	}
	if c.socks == nil {
		c.socks = map[string]map[*sockReg]struct{}{}
	}
	if c.socks[id] == nil {
		c.socks[id] = map[*sockReg]struct{}{}
	}
	r := &sockReg{cancel}
	c.socks[id][r] = struct{}{}
	return func() {
		c.mu.Lock()
		delete(c.socks[id], r)
		c.mu.Unlock()
	}, false
}

// exchange trades the bootstrap code for a new credential. A wrong or used code gives
// ok=false; only a successful insert consumes the code, so neither a wrong code nor a
// store error burns it.
func (c *Creds) exchange(ctx context.Context, code, name string) (id, cred string, ok bool, err error) {
	c.codeMu.Lock()
	defer c.codeMu.Unlock()
	if c.used || subtle.ConstantTimeCompare([]byte(code), []byte(c.code)) != 1 {
		return "", "", false, nil
	}
	cred = randToken(32)
	row, err := c.st.CreateCredential(ctx, name, hashOf(cred))
	if err != nil {
		return "", "", false, err
	}
	c.used = true
	c.mu.Lock()
	c.byHash[row.Hash] = &credEntry{id: row.ID}
	c.mu.Unlock()
	return row.ID, cred, true, nil
}
