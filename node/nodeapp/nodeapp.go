// Package nodeapp is the Node: it wires config, store, service, provider and the
// loopback API, and serves until its context is cancelled. cmd/tsukuru is a thin wrapper
// around Run.
package nodeapp

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"tsukuru/node/internal/api"
	"tsukuru/node/internal/commands"
	"tsukuru/node/internal/config"
	"tsukuru/node/internal/events"
	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/claude"
	"tsukuru/node/internal/provider/fake"
	"tsukuru/node/internal/provider/opencode"
)

// shutdownTimeout covers the provider call of one in-flight detached POST (30s) plus
// slack; POSTs queued behind it on Service.mu each get their own 30s once they hold the
// lock, so a deep queue can outlast it (the timeout path exits 1, see Run). It is a
// variable so a test can shorten it.
var shutdownTimeout = 35 * time.Second

// heartbeatEvery is how often the Node refreshes its lease; three beats fit in
// events.LeaseTTL. It is a variable so a test can shorten it.
var heartbeatEvery = 5 * time.Second

// version is the build version, set with -ldflags "-X tsukuru/node/nodeapp.version=1.2.3".
var version = "dev"

// routerRetry is how long after a failed Connect a provider is tried again. It is a
// variable so a test can shorten it.
var routerRetry = 30 * time.Second

// newProvider builds a Router over the providers config.Providers names, in that order,
// with opts. It is a variable so a test can substitute members that observe the startup
// order. Its error is only ever invalid configuration: a provider that cannot connect is
// the Router's business, not a refusal.
var newProvider = func(opts provider.RouterOptions) (*provider.Router, error) {
	names, err := config.Providers()
	if err != nil {
		return nil, err
	}
	members := make([]provider.Member, 0, len(names))
	for _, name := range names {
		p, err := newMember(name)
		if err != nil {
			return nil, err
		}
		members = append(members, provider.Member{Name: name, P: p})
	}
	return provider.NewRouter(members, opts), nil
}

// newMember builds the one provider called name.
func newMember(name string) (provider.Provider, error) {
	switch name {
	case "fake":
		f := fake.New()
		// One session, so a fresh client opens onto something instead of an empty list.
		// Seeded once, here: an Ask for the same id is deduped by the fake, not appended.
		f.AddSession(provider.Session{ID: "ses_demo", ProjectID: "fake", Directory: ".", Title: "demo"})
		return f, nil
	case "claude":
		// The binary (TSUKURU_CLAUDE_BIN) and the config dir (CLAUDE_CONFIG_DIR) are read by
		// the adapter itself; Connect resolves the binary and gates its version.
		mode, err := config.ClaudePermissionMode()
		if err != nil {
			return nil, err
		}
		return claude.New(claude.Config{PermissionMode: mode}), nil
	}
	return opencode.New(opencode.NewConfig(config.OpenCodeURL(), config.OpenCodePassword()))
}

// lateRecovery is what a member that comes up after startup is recovered with.
type lateRecovery struct {
	ctx context.Context
	svc *commands.Service
}

// newService builds the command service. It is a variable for the same reason newProvider
// is: a test wraps the service Run builds, to reach the per-command hook RunRecovery
// calls between two stranded commands.
var newService = func(st *events.Store, p provider.Provider, creds *api.Creds) *commands.Service {
	svc := commands.New(st, p, time.Now)
	svc.Secrets = []string{config.Token(), config.OpenCodePassword(), creds.Code(), config.ExpoAccessToken()}
	return svc
}

// openWeb validates TSUKURU_WEB_DIR and opens it as an os.Root, so the static handler can
// never name a file outside the tree. It is called before the store is opened, so a value
// that cannot be served leaves no DB file and no listener behind. An empty value is the
// absence of one and yields a nil root: the API serves no static files at all.
func openWeb(dir string) (*os.Root, error) {
	if dir == "" {
		return nil, nil
	}
	bad := func(err error) error { return fmt.Errorf("TSUKURU_WEB_DIR %q: %w", dir, err) }
	abs, err := filepath.Abs(dir) // the refusal and the log must both name one real tree
	if err != nil {
		return nil, bad(err)
	}
	st, err := os.Stat(abs)
	if err != nil {
		return nil, bad(err)
	}
	if !st.IsDir() {
		return nil, fmt.Errorf("TSUKURU_WEB_DIR %q is not a directory", dir)
	}
	root, err := os.OpenRoot(abs)
	if err != nil {
		return nil, bad(err)
	}
	// A regular index.html is the whole contract: without one there is no client to serve,
	// and a directory by that name would reach the handler as an empty 200.
	fi, err := root.Stat("index.html")
	if err != nil || !fi.Mode().IsRegular() {
		root.Close()
		return nil, fmt.Errorf("TSUKURU_WEB_DIR %q has no index.html", dir)
	}
	return root, nil
}

// checkWebFS holds an embedder's FS to the same contract as the directory: a regular
// index.html, or there is no client to serve.
func checkWebFS(f fs.FS) error {
	fi, err := fs.Stat(f, "index.html")
	if err != nil || !fi.Mode().IsRegular() {
		return errors.New("web FS has no index.html")
	}
	return nil
}

// webFS is the built client, or nil when TSUKURU_WEB_DIR is unset.
func webFS(r *os.Root) fs.FS {
	if r == nil {
		return nil
	}
	return r.FS()
}

var tokenRe = regexp.MustCompile(`^[A-Za-z0-9_-]{32,}$`)

// loopbackAddr accepts only 127.0.0.1 and ::1 with a port: those are the hosts the API's
// Host allowlist knows, so a bind can never answer 403 to its own printed URL. A name
// could resolve elsewhere, and P0 has no opt-out.
func loopbackAddr(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("TSUKURU_ADDR: %w", err)
	}
	if host != "127.0.0.1" && host != "::1" {
		return fmt.Errorf("TSUKURU_ADDR host %q must be 127.0.0.1 or ::1", host)
	}
	return nil
}

// newToken validates the supplied token. An unset TSUKURU_TOKEN is the absence of one, not
// an absence to fill: the Node mints no token, so a client gets in with the pairing code
// (or with a credential that code handed it). Errors never echo the token.
func newToken(supplied string) (string, error) {
	if supplied == "" {
		return "", nil
	}
	if !tokenRe.MatchString(supplied) {
		return "", errors.New("TSUKURU_TOKEN must match " + tokenRe.String())
	}
	return supplied, nil
}

// newHTTPServer is the http.Server run serves on. Every request context derives from
// base, so cancelling it reaches the handlers. There is no Read/WriteTimeout: WS
// connections are hijacked and live as long as the client does.
func newHTTPServer(h http.Handler, base context.Context) *http.Server {
	return &http.Server{
		Handler: h, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 120 * time.Second,
		BaseContext: func(net.Listener) context.Context { return base },
	}
}

// keepLease runs beat (a lease refresh) `every` after the previous one ended, until ctx ends. The first failure of any
// kind (a lost lease or an unwritable store) is sent on errc and then calls abort, so
// the Node stops rather than run unguarded. The returned channel closes when it has stopped.
func keepLease(ctx context.Context, beat func(context.Context) error, every time.Duration, errc chan<- error, abort func()) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		// A timer re-armed after each beat, not a ticker: a beat slower than `every` must
		// not be followed at once by the next, or back-to-back writes starve every other
		// connection of the database (SQLITE_BUSY once their busy_timeout runs out).
		t := time.NewTimer(every)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			err := beat(wctx)
			cancel()
			if err != nil {
				if ctx.Err() == nil { // a write cut short by shutdown is not a failure
					errc <- err // buffered(1) and we return after the first
					abort()
				}
				return
			}
			t.Reset(every)
		}
	}()
	return done
}

// Options is what an embedder hands to Run.
type Options struct {
	Stderr io.Writer // required: the log and the open/pair lines
	Stdin  io.Reader // carries the `pair` re-mint lines

	// Web, when non-nil, is the built client; TSUKURU_WEB_DIR is then not read. It needs a
	// regular index.html, or Run returns 2.
	Web fs.FS
	// OnReady is called once, after the server is serving, with the loopback base URL and the
	// current pairing code. It must not block. Nil is allowed.
	OnReady func(base, code string)
	// Quiet keeps the pairing code out of Stderr: no pair line at startup, none on a re-mint.
	Quiet bool
	// Version is what /node reports; empty means the build's default, "dev".
	Version string
	// OnApprovalAsked and OnApprovalResolved hear, in order, each permission the provider asks
	// for and each one replied or settled, once the event is durably in the log. They carry
	// identifiers only. They fire for live events only: nothing found in the database at
	// startup, and nothing the startup reconcile expires, ever reaches them. They run on one
	// goroutine of their own, so a slow hook delays later hooks but never the Node; a panic
	// in one is contained. Nil is allowed.
	OnApprovalAsked, OnApprovalResolved func(sessionID, permissionID string)
}

// Run is the Node. It returns 0 after a clean shutdown, 2 for a configuration
// refused before anything was opened, 3 when another Node holds the database's lease
// (nothing was recovered or printed), and 1 for any runtime failure, including a lease
// lost while running. Cancelling ctx is the shutdown signal.
func Run(ctx context.Context, o Options) int {
	if o.Stderr == nil { // nowhere to log a refusal to: refuse before anything else
		return 2
	}
	stderr, stdin := o.Stderr, o.Stdin
	nodeVersion := o.Version
	if nodeVersion == "" {
		nodeVersion = version
	}
	startedAt := time.Now()
	log := slog.New(slog.NewTextHandler(stderr, nil))
	refuse := func(err error) int { log.Error("config", "err", err); return 2 }
	fail := func(what string, err error) int { log.Error(what, "err", err); return 1 }

	// 1. Everything that can be refused without side effects.
	addr := config.Addr()
	if err := loopbackAddr(addr); err != nil {
		return refuse(err)
	}
	tok, err := newToken(config.Token())
	if err != nil {
		return refuse(err)
	}
	origins, err := config.AllowedOrigins()
	if err != nil {
		return refuse(err)
	}
	public, err := config.PublicURL()
	if err != nil {
		return refuse(err)
	}
	dbPath, err := config.DBPath()
	if err != nil {
		return refuse(err)
	}
	// The web tree is refused here, before the store exists and before anything binds. An
	// embedder's FS wins and TSUKURU_WEB_DIR is then not read at all.
	var webTree fs.FS
	if o.Web != nil {
		if err := checkWebFS(o.Web); err != nil {
			return refuse(err)
		}
		webTree = o.Web
	} else {
		web, err := openWeb(config.WebDir())
		if err != nil {
			return refuse(err)
		}
		if web != nil {
			defer web.Close()
			fmt.Fprintln(stderr, "tsukuru: web: serving", web.Name())
		}
		webTree = webFS(web)
	}
	// newProvider refuses an unknown provider name and a bad claude permission mode here,
	// before the store opens. The Router is built before the service, so a member that comes
	// up later reaches the service through late, which is set once the service exists.
	var late atomic.Pointer[lateRecovery]
	p, err := newProvider(provider.RouterOptions{Log: log, Retry: routerRetry, OnAvailable: func(name string) {
		// Before the service exists the startup RunRecovery and ReconcileApprovals cover the
		// member; once shutdown began there is nothing left to recover into.
		l := late.Load()
		if l == nil || l.ctx.Err() != nil {
			return
		}
		if err := l.svc.RecoverMember(l.ctx, name); err != nil {
			log.Error("recovery", "provider", name) // fixed text: the error can carry the provider's URL
		}
	}})
	if err != nil {
		return refuse(err)
	}
	// What /node/config reports of the providers' settings: each configured member's own.
	var members []string
	var claudeMode, openCodeURL string
	for _, s := range p.Statuses() {
		members = append(members, s.Name)
		switch s.Name {
		case "claude":
			if claudeMode, err = config.ClaudePermissionMode(); err != nil {
				return refuse(err)
			}
		case "opencode":
			openCodeURL = config.OpenCodeURL() // api serves its origin only
		}
	}

	// 2. The store.
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		return fail("db dir", err)
	}
	// Create the file at 0600 before SQLite does (it would use 0644), so the log is private
	// from the first byte; SQLite gives -wal/-journal the DB file's mode. An existing file
	// is the user's: it is opened, never chmodded.
	f, err := os.OpenFile(dbPath, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return fail("db file", err)
	}
	f.Close()
	st, err := events.Open(dbPath)
	if err != nil {
		return fail("open store", err)
	}
	keepStore := false
	defer func() {
		if !keepStore {
			st.Close()
		}
	}()

	// 3. Take the lease before anything that recovers or talks to the provider: a second
	// Node on this database is refused (exit 3) with no token printed. The heartbeat starts
	// at once, not after startup: Connect and recovery can outlast the lease TTL.
	instance := events.NewInstanceID()
	if err := st.AcquireLease(ctx, instance, os.Getpid()); err != nil {
		if errors.Is(err, events.ErrLeaseHeld) {
			log.Error("lease", "err", err)
			return 3
		}
		return fail("lease", err)
	}
	root, cancel := context.WithCancel(ctx)
	defer cancel()
	leaseErr := make(chan error, 1)
	beat := func(ctx context.Context) error { return st.Heartbeat(ctx, instance) }
	hbDone := keepLease(root, beat, heartbeatEvery, leaseErr, cancel)
	defer func() {
		cancel()
		<-hbDone // no heartbeat may touch a released lease or a closed store
		if !keepStore {
			rctx, rcancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer rcancel()
			if err := st.ReleaseLease(rctx, instance); err != nil {
				log.Error("release lease", "err", err)
			}
		}
	}()
	// Read now, not when serving: a shutdown signal during recovery must not turn into a failure here.
	nodeID, err := st.NodeID(ctx)
	if err != nil {
		return fail("node id", err)
	}
	// After the lease: this Node is the only writer, so the in-memory credential cache is
	// authoritative, and a refused (exit 3) Node never mints or prints a code.
	creds, err := api.NewCreds(ctx, st, log)
	if err != nil {
		return fail("credentials", err)
	}
	// A lease lost while starting cancels root, which aborts Connect or recovery: report the
	// lost lease, not the cancellation it caused.
	lost := func() (int, bool) {
		select {
		case err := <-leaseErr:
			return fail("lease lost", err), true
		default:
			return 0, false
		}
	}

	// 4. Seed, connect and reconcile BEFORE listening: no client ever sees an unrecovered
	// log. The log's owners are seeded first, so recovery knows whose each row is before any
	// member reports. Connect never fails for a provider that is down: that one is logged
	// once by the Router and retried in the background, and the Node starts without it.
	owners, err := st.SessionProviders(root)
	if err != nil {
		if code, ok := lost(); ok {
			return code
		}
		return fail("session providers", err)
	}
	p.Seed(owners)
	ch, err := p.Connect(root)
	if err != nil { // only a second Connect fails, never a provider that is down
		return fail("connect", err)
	}
	if code, ok := lost(); ok {
		return code
	}
	// /node names the first provider that came up now, or none.
	var providerName string
	if up := p.Available(); len(up) > 0 {
		providerName = up[0]
	}
	svc := newService(st, p, creds)
	// From here a member that comes up late is recovered and reconciled on its own, even one
	// that comes up while the startup pass below runs. One that came up during Connect may be
	// recovered twice: both passes take the service's lock and are idempotent.
	late.Store(&lateRecovery{ctx: root, svc: svc})
	// Recovery trouble caused by the provider must not hold the Node hostage: the stranded
	// command is left exactly as it is and the next start retries it, so this is logged and
	// startup continues. RecoveryTimeout is left zero, which is its 10s default — the same
	// wiring ProviderTimeout gets, which nothing here overrides either.
	if err := svc.RunRecovery(root); err != nil {
		log.Error("recovery", "err", err)
		// A recovery that failed left a command exactly as it was, and the approval it is
		// waiting on must stay with it: expiring that card now would strand the command.
		// The next start runs both again.
		log.Warn("reconcile skipped", "reason", "recovery failed")
	} else if err := svc.ReconcileApprovals(root); err != nil {
		// Expire the approvals the provider no longer holds before any client can see
		// them. A failing query writes nothing: the cards stay and the next start retries.
		log.Error("reconcile", "err", err)
	}
	if code, ok := lost(); ok {
		return code
	}
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return fail("listen", err)
	}

	// 5. Serve. The Port is the one actually bound: Host and Origin are checked against it.
	runErr := make(chan error, 1)
	// Installed only now, after recovery and the reconcile: what they replayed or expired can
	// never reach an embedder's hook, and nothing ingests before Run starts.
	// Two independent queues: the embedder's is unchanged and cannot slow the push one.
	svc.OnApproval = fanout(startApprovalQueue(root, o.OnApprovalAsked, o.OnApprovalResolved), startPush(root, st, log))
	go func() { runErr <- svc.Run(root, ch) }()
	h := api.New(api.Config{Port: l.Addr().(*net.TCPAddr).Port, Token: tok, ExtraOrigins: origins, PublicOrigin: public, Web: webTree, Log: log,
		NodeID: nodeID, Version: nodeVersion, StartedAt: startedAt, ProviderName: providerName, Creds: creds,
		ListenAddr: l.Addr().String(), WebEmbedded: o.Web != nil, Members: members, ClaudePermissionMode: claudeMode,
		OpenCodeURL: openCodeURL}, svc, st, p)
	srv := newHTTPServer(h, root)
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(l) }()
	// No token is printed, in any mode: a static TSUKURU_TOKEN stays in the operator's
	// shell and the pairing code below is the only secret that ever reaches a terminal.
	// With a public URL the pair line carries it instead of the loopback base, so the code
	// is still printed exactly once.
	pairBase := "http://" + l.Addr().String()
	fmt.Fprintln(stderr, "tsukuru: open "+pairBase+"/")
	if public != "" {
		pairBase = public
		fmt.Fprintln(stderr, "tsukuru: open "+pairBase+"/")
	}
	if !o.Quiet {
		printPair(stderr, pairBase, creds.Code()) // the only place the code is ever printed
	}
	if stdin != nil {
		go pairLoop(root, stdin, creds, svc, pairBase, stderr, o.Quiet)
	}
	// The one other way the code leaves the Node: handed to the embedder, with the loopback
	// base (never the public URL), once the server is serving.
	if o.OnReady != nil {
		o.OnReady("http://"+l.Addr().String(), creds.Code())
	}

	code, runDone := 0, false
	select {
	case <-ctx.Done():
	case err := <-runErr: // Run only returns early on a store failure: fatal
		runDone = true
		if ctx.Err() == nil {
			code = fail("service stopped", err)
		}
	case err := <-serveErr:
		code = fail("server stopped", err)
	case err := <-leaseErr:
		code = fail("lease lost", err)
	}
	// The lease verdict wins over the cancellation it caused (ctx.Done, "service stopped").
	if c, ok := lost(); ok {
		code = c
	}

	// 6. Shutdown: cancel, drain HTTP (covers detached POSTs), drain WS handlers, wait for Run,
	// stop the heartbeat, release the lease, close the store (the deferred calls, in that order).
	cancel()
	sctx, stop := context.WithTimeout(context.Background(), shutdownTimeout)
	defer stop()
	if err := srv.Shutdown(sctx); err != nil {
		srv.Close()
		keepStore = true // a handler may still be writing; SQLite is crash-safe
		return fail("shutdown", err)
	}
	h.Wait()
	if !runDone {
		<-runErr
	}
	// The provider closes its stream once its own processes are gone (Claude ends each
	// child with a grace). Wait for that within the same budget, draining what it still
	// sends: nothing reads the stream any more.
	if !drained(sctx, ch) {
		log.Warn("provider did not stop", "within", shutdownTimeout)
	}
	return code
}

// drained reads ch until it is closed (true) or ctx ends first (false).
func drained(ctx context.Context, ch <-chan provider.Event) bool {
	for {
		select {
		case _, ok := <-ch:
			if !ok {
				return true
			}
		case <-ctx.Done():
			return false
		}
	}
}

// printPair prints the one pair line, the shape startup and a re-mint share.
func printPair(w io.Writer, base, code string) {
	fmt.Fprintln(w, "tsukuru: pair "+base+"/#code="+code)
}

// pairLoop re-mints on a stdin line whose TrimSpace is exactly "pair" (case-sensitive).
// Every other line is silent. EOF or ctx.Done ends the loop only: the Node keeps
// serving and its exit code never depends on stdin. AddSecret precedes printPair, so
// the new code is scrub-listed before it reaches stderr.
func pairLoop(ctx context.Context, stdin io.Reader, creds *api.Creds, svc *commands.Service, base string, stderr io.Writer, quiet bool) {
	sc := bufio.NewScanner(stdin)
	for sc.Scan() {
		select {
		case <-ctx.Done():
			return
		default:
		}
		if strings.TrimSpace(sc.Text()) != "pair" {
			continue
		}
		code := creds.Mint()
		svc.AddSecret(code)
		if !quiet {
			printPair(stderr, base, code)
		}
	}
}
