// Package api is the loopback REST/WS surface of the Node. Every request passes
// logReq -> hostOK -> originOK -> web -> auth before it reaches a handler.
package api

import (
	"bufio"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Config holds the server settings. Token is masked in every formatted rendering.
type Config struct {
	Port         int      // the port the listener actually bound; Host, Origin and the CSP are checked against it
	Token        string   // bearer token; an empty token rejects every request
	ExtraOrigins []string // TSUKURU_ALLOWED_ORIGINS, matched exactly
	PublicOrigin string   // TSUKURU_PUBLIC_URL, https only; adds its Host, Origin and wss CSP source
	Log          *slog.Logger

	// Web is the built client, an os.Root.FS. A nil Web serves no static files: every
	// request then goes straight to auth.
	Web fs.FS

	MaxConns     int           // concurrent WS connections; 0 means 16
	WriteTimeout time.Duration // per WS message; 0 means 10s
	PingInterval time.Duration // WS keepalive period and pong wait; 0 means 25s

	// What GET /node reports: the persisted node id, the build version and the process start.
	NodeID, Version string
	StartedAt       time.Time
	ProviderName    string // the first provider available at startup, or ""; capabilities are read from the provider itself

	// What GET /node/config reports beyond what it derives from the fields above. None of
	// these is ever rendered by String, GoString or LogValue, and OpenCodeURL is served as
	// its origin only (it is the one that could carry a credential).
	ListenAddr           string   // the bound loopback address
	WebEmbedded          bool     // Web is the embedder's FS, not TSUKURU_WEB_DIR
	Members              []string // the configured provider names, available or not
	ClaudePermissionMode string   // reported only when claude is one of Members
	OpenCodeURL          string   // reported, as an origin, only when opencode is one of Members

	// Creds adds per-device credentials to the static token; nil accepts the static token only.
	// It is never rendered by String, GoString or LogValue.
	Creds *Creds
}

func (c Config) String() string {
	return fmt.Sprintf("api.Config{Port:%d, Token:***, ExtraOrigins:%q}", c.Port, c.ExtraOrigins)
}
func (c Config) GoString() string { return c.String() }
func (c Config) LogValue() slog.Value {
	return slog.GroupValue(slog.Int("port", c.Port), slog.String("token", "***"), slog.Any("extra_origins", c.ExtraOrigins))
}

// Server is the HTTP handler plus the bookkeeping shutdown needs.
type Server struct {
	h  http.Handler
	wg sync.WaitGroup // hijacked WS handlers, which http.Server.Shutdown does not track
}

// newServer builds the chain. The order is the security property: web sits after
// hostOK and originOK, so a rebinding Host or a foreign Origin on a static request is
// still a 403, and before auth, so the client is public while the API is not.
func newServer(c Config, mux http.Handler) *Server {
	if c.Log == nil {
		c.Log = slog.New(slog.DiscardHandler)
	}
	return &Server{h: logReq(c.Log, hostOK(c, originOK(c, web(c, auth(c.Token, c.Creds, canonical(mux))))))}
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.h.ServeHTTP(w, r) }

// Wait blocks until every hijacked handler returned; call it only after http.Server.Shutdown.
func (s *Server) Wait() { s.wg.Wait() }

// writeErr sends the error envelope {"error":{"code","message"}}.
func writeErr(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]map[string]string{"error": {"code": code, "message": msg}})
}

// newMux answers 404 in the envelope for anything no route claims.
func newMux() *http.ServeMux {
	m := http.NewServeMux()
	m.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { writeErr(w, 404, "not_found", "no such route") })
	return m
}

// canonical answers the 404 envelope for a path that is not already clean: ServeMux would
// redirect it (307, text/html), which is neither JSON nor a route of this API.
func canonical(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path.Clean(r.URL.Path) {
			writeErr(w, 404, "not_found", "no such route")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// route registers "METHOD path" plus a method-less fallback for the same path that
// answers 405 with Allow. Go's ServeMux lets the method pattern win for its own
// method. One call per path: registering a path twice panics at startup (use routes
// for a path with several methods).
func route(m *http.ServeMux, method, path string, h http.HandlerFunc) {
	routes(m, path, map[string]http.HandlerFunc{method: h})
}

// routes is route for a path served by several methods: one fallback, whose Allow lists them all.
func routes(m *http.ServeMux, path string, byMethod map[string]http.HandlerFunc) {
	allow := make([]string, 0, len(byMethod))
	for method, h := range byMethod {
		m.HandleFunc(method+" "+path, h)
		allow = append(allow, method)
	}
	slices.Sort(allow)
	allowed := strings.Join(allow, ", ")
	m.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Allow", allowed)
		writeErr(w, 405, "method_not_allowed", "method not allowed")
	})
}

// routeBeside is route for a literal path that a wildcard sibling also matches, such as
// /projects/suggestions beside /projects/{project_id}. A method-less fallback there would
// conflict with the sibling's method patterns in ServeMux, so each method in shadowed gets its
// own 405 handler instead: the request never reaches the sibling with the literal as its id.
func routeBeside(m *http.ServeMux, method, path string, h http.HandlerFunc, shadowed ...string) {
	m.HandleFunc(method+" "+path, h)
	for _, s := range shadowed {
		m.HandleFunc(s+" "+path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Allow", method)
			writeErr(w, 405, "method_not_allowed", "method not allowed")
		})
	}
}

// statusWriter records the status for the request log and keeps http.Hijacker
// reachable for the WS upgrade.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("api: response writer cannot hijack")
	}
	if w.status == 0 {
		w.status = http.StatusSwitchingProtocols
	}
	return h.Hijack()
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// logReq logs method, path, status and duration only: never the query or any header.
func logReq(log *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(sw, r)
		if sw.status == 0 {
			sw.status = http.StatusOK
		}
		log.Info("request", "method", r.Method, "path", r.URL.Path, "status", sw.status, "dur", time.Since(start))
	})
}

// loopbackHosts renders the three names a browser may use for this node.
func loopbackHosts(port int) []string {
	p := strconv.Itoa(port)
	return []string{"127.0.0.1:" + p, "localhost:" + p, "[::1]:" + p}
}

// hostOK defeats DNS rebinding: the Host must be one of the node's own loopback names,
// or the public one (also with :443 when the URL names no port). Forwarded headers are
// never read.
func hostOK(c Config, next http.Handler) http.Handler {
	allowed := loopbackHosts(c.Port)
	if h, ok := strings.CutPrefix(c.PublicOrigin, "https://"); ok {
		allowed = append(allowed, h)
		if _, _, err := net.SplitHostPort(h); err != nil {
			allowed = append(allowed, h+":443")
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !slices.Contains(allowed, r.Host) {
			writeErr(w, 403, "host_forbidden", "host not allowed")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// allowedOrigins are the node's own origins plus the configured extra ones and the public one.
func allowedOrigins(c Config) []string {
	allowed := slices.Clone(c.ExtraOrigins)
	for _, h := range loopbackHosts(c.Port) {
		allowed = append(allowed, "http://"+h)
	}
	if c.PublicOrigin != "" {
		allowed = append(allowed, c.PublicOrigin)
	}
	return allowed
}

// originOK allows a request with no Origin; otherwise the single Origin must be
// one of allowedOrigins. "null" never matches.
func originOK(c Config, next http.Handler) http.Handler {
	allowed := allowedOrigins(c)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if v, present := r.Header["Origin"]; present && (len(v) != 1 || !slices.Contains(allowed, v[0])) {
			writeErr(w, 403, "origin_forbidden", "origin not allowed")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// auth accepts the static token (constant-time compare) or an active stored credential,
// whose id then travels in the request context. The Authorization header wins; the WS
// subprotocol "bearer.<token>" is the fallback. The query is never read.
func auth(token string, cr *Creds, next http.Handler) http.Handler {
	want := []byte(token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The one public route: exact method and path equality (never a prefix), reached only
		// after hostOK and originOK, and only when credentials are enabled.
		if cr != nil && r.Method == http.MethodPost && r.URL.Path == prefix+"/auth/exchange" {
			next.ServeHTTP(w, r)
			return
		}
		got := presented(r)
		if len(want) > 0 && subtle.ConstantTimeCompare([]byte(got), want) == 1 {
			next.ServeHTTP(w, r)
			return
		}
		if cr != nil {
			if e, ok := cr.lookup(got); ok {
				cr.touch(r.Context(), e)
				next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), credKey{}, e.id)))
				return
			}
		}
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeErr(w, 401, "unauthorized", "missing or invalid token")
	})
}

func presented(r *http.Request) string {
	if h := r.Header.Get("Authorization"); h != "" {
		if len(h) >= 7 && strings.EqualFold(h[:7], "bearer ") {
			return h[7:]
		}
		return ""
	}
	for _, p := range offered(r) {
		if t, ok := strings.CutPrefix(p, "bearer."); ok {
			return t
		}
	}
	return ""
}

// offered lists the subprotocols the client offered, across header lines, trimmed.
func offered(r *http.Request) (out []string) {
	for _, line := range r.Header.Values("Sec-WebSocket-Protocol") {
		for _, p := range strings.Split(line, ",") {
			out = append(out, strings.TrimSpace(p))
		}
	}
	return out
}
