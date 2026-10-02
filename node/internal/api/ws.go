package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"tsukuru/node/internal/events"
)

const (
	subprotocol  = "tsukuru.v1"
	wsReadLimit  = 1024 // the client sends nothing in P0
	tailPageSize = 500
)

// source is what tail needs from the store; a seam so a test can commit inside the
// window between the read and the wait.
type source interface {
	Changed() <-chan struct{}
	ReadN(ctx context.Context, fromSeq int64, limit int) ([]events.Event, error)
}

// tail sends every event with seq > from in order, then waits for commits and sends
// the new ones. It cannot gap or duplicate: SQLite has one writer so seqs commit in
// order, and Changed is taken BEFORE the read, so a commit landing after the read
// closes the channel already held. The DB is the buffer; a coalesced wake costs nothing.
func tail(ctx context.Context, st source, from int64, send func(context.Context, events.Event) error) error {
	for last := from; ; {
		ch := st.Changed()
		evs, err := st.ReadN(ctx, last, tailPageSize) // rows are materialized: the conn is free before any socket write
		if err != nil {
			return err
		}
		for _, e := range evs {
			if err := send(ctx, e); err != nil {
				return err
			}
			last = e.Seq
		}
		if len(evs) == tailPageSize {
			continue
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// ws upgrades to a WebSocket that streams the log from from_seq. Everything that can
// still answer with the error envelope happens before Accept: the slot, from_seq and the
// subprotocol. The Host, Origin and token checks already ran in the chain.
func (h *handlers) ws(w http.ResponseWriter, r *http.Request) {
	select {
	case h.sem <- struct{}{}:
		defer func() { <-h.sem }()
	default:
		writeErr(w, 503, "too_many_connections", "too many WebSocket connections")
		return
	}
	h.wg.Add(1) // http.Server.Shutdown does not track a hijacked handler
	defer h.wg.Done()
	from, err := intParam(r.URL.Query(), "from_seq", 0, 0)
	if err != nil {
		writeErr(w, 400, "bad_request", err.Error())
		return
	}
	head, err := h.st.Head(r.Context())
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if from > head {
		writeErr(w, 400, "bad_request", "from_seq is ahead of the log")
		return
	}
	if !slices.Contains(offered(r), subprotocol) {
		writeErr(w, 400, "bad_request", "subprotocol "+subprotocol+" is required")
		return
	}
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{subprotocol}, OriginPatterns: h.origins})
	if err != nil {
		return // Accept already answered
	}
	defer c.CloseNow()
	if c.Subprotocol() != subprotocol { // the library matches case-insensitively and echoes the client's spelling
		c.Close(websocket.StatusProtocolError, "unsupported subprotocol")
		return
	}
	c.SetReadLimit(wsReadLimit)
	ctx, cancel := context.WithCancel(r.Context()) // ends with the request (shutdown) or with the connection
	defer cancel()
	var rev atomic.Bool                      // set when this socket's credential is revoked
	if id := credID(r.Context()); id != "" { // the static token has no id and is never revoked
		stop, gone := h.creds.watch(id, func() { rev.Store(true); cancel() })
		defer stop()
		if gone {
			rev.Store(true)
			cancel()
		}
	}
	// The only reader: it answers pings, pongs and close frames, and a data frame ends
	// the connection (over the read limit the library closes it with 1009, otherwise 1008).
	// It is not c.CloseRead: that helper's own Close waits 15s for its goroutine to end
	// (itself), which would hold the slot that long. It reads on a context that survives
	// shutdown, or the library would drop the connection before the 1001 handshake.
	go func() {
		defer cancel()
		if _, _, err := c.Read(context.WithoutCancel(ctx)); err == nil {
			c.Close(websocket.StatusPolicyViolation, "client data is not accepted")
		}
	}()
	go h.keepalive(ctx, c)

	var werr error
	err = tail(ctx, h.st, from, func(ctx context.Context, e events.Event) error {
		b, err := json.Marshal(e)
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(ctx, h.writeTimeout)
		defer cancel()
		werr = c.Write(ctx, websocket.MessageText, b)
		return werr
	})
	switch {
	case rev.Load():
		c.Close(websocket.StatusPolicyViolation, "revoked")
	case r.Context().Err() != nil: // shutdown: the base context is the root
		c.Close(websocket.StatusGoingAway, "shutting down")
	case errors.Is(werr, context.DeadlineExceeded):
		// The library already dropped the connection when the write deadline passed, so
		// a close frame can no longer be sent; only this connection is affected.
		h.log.Warn("slow consumer closed", "path", r.URL.Path)
	case ctx.Err() != nil: // the client left
	default:
		h.log.Error("ws stream failed", "path", r.URL.Path, "err", err)
		c.Close(websocket.StatusInternalError, "internal error")
	}
}

// keepalive pings every interval and waits one interval for the pong; the reader
// goroutine is what receives it. A dead peer is dropped.
func (h *handlers) keepalive(ctx context.Context, c *websocket.Conn) {
	t := time.NewTicker(h.ping)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			pctx, cancel := context.WithTimeout(ctx, h.ping)
			err := c.Ping(pctx)
			cancel()
			if err != nil {
				if ctx.Err() == nil { // not a shutdown or a departure: the peer is unresponsive
					c.CloseNow()
				}
				return
			}
		}
	}
}

// originPatterns turns the allowed origins into the library's own check (defense in
// depth: the chain's exact match already ran). A pattern with "://" is matched against
// scheme://host, and path.Match metacharacters (an IPv6 "[") are escaped.
func originPatterns(c Config) []string {
	esc := strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`)
	var out []string
	for _, o := range allowedOrigins(c) {
		out = append(out, esc.Replace(o))
	}
	return out
}
