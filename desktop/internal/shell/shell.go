// Package shell is the headless core of the Tsukuru desktop app. It decides
// what to start and when, and drives a Window through a small interface; it
// never imports Wails, so every rule here runs under plain go test.
package shell

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"syscall"

	"tsukuru/desktop/internal/webdist"
	"tsukuru/node/nodeapp"
)

// Addr is the fixed loopback address of the embedded Node.
const Addr = "127.0.0.1:7878"

// AddrEnv is the environment variable the Node reads its listen address from.
const AddrEnv = "TSUKURU_ADDR"

// ErrPortBusy reports that Addr is already in use.
var ErrPortBusy = errors.New("shell: port is busy")

// ClosingTitle is the fixed window title shown while the Node drains.
const ClosingTitle = "Tsukuru - closing, waiting for agents to stop"

// SingleInstanceID identifies the desktop app to the single-instance lock.
const SingleInstanceID = "dev.tsukuru.desktop"

// Window is the part of the native window the shell drives.
type Window interface {
	SetURL(url string)
	Show()
	Focus()
	Restore()
	SetTitle(title string)
	Hide()
	Visible() bool
	Focused() bool
	Minimised() bool
}

// Shell holds the seams the adapter and the tests replace.
type Shell struct {
	Run     func(ctx context.Context, o nodeapp.Options) int
	Probe   func(addr string) error
	Web     fs.FS
	Sink    io.Writer
	Version string
	// OpenLog opens the file the Node logs to for one Run; it is closed when Run
	// returns. Nil, or an error, leaves the Node on Sink: a log is never a reason
	// not to start. Quiet keeps the pairing code out of it either way.
	OpenLog func() (io.WriteCloser, error)
	// Quit ends the app with the given process exit code. Serve calls it once,
	// and only after Run has returned.
	Quit func(exit int)
	// Alert shows one modal error dialog. Nil shows nothing.
	Alert func(title, text string)
	// WebView2 reports whether the WebView2 runtime is installed. Nil counts as missing.
	WebView2 func() bool
	// Marker remembers that the first-hide notice was shown. Nil means it cannot
	// be remembered: the notice then shows once per run.
	Marker Marker
	// Log receives fixed, payload-free messages. Nil logs nothing.
	Log func(msg string)
	// Clock drives the approvals toast rate limit. Nil uses real time.
	Clock Clock

	mu      sync.Mutex
	win     Window
	cancel  context.CancelFunc
	closing bool // the drain started; every close is vetoed
	done    bool // Run returned; closes are our own Quit

	tray     bool     // the tray exists: close hides instead of draining
	hidden   bool     // the window was hidden to the tray; the shell tracks it itself
	noticed  bool     // the first-hide notice was handled in this run
	notifier Notifier // nil sends nothing
	icons    func() (light, dark []byte)
	base     string // the Node's base URL once ready; never holds the code
	apv      approvals
}

// DenyAll answers 403 to every request and never calls next. It is the
// outermost layer of Wails' asset server, which hosts the runtime bridge.
func DenyAll(http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "forbidden", http.StatusForbidden)
	})
}

// OnClose reports whether the window close must be vetoed. In tray mode a
// close hides the window and the Node keeps running. Without a tray, the first
// close starts the drain (see beginDrain). A close during the drain is vetoed
// and does nothing else; one that arrives when no Node is running (before
// Serve, or after Run returned) is allowed.
//
// Window calls happen after the lock is released: they run on the main thread,
// where the tray and menu handlers also run (D9).
func (s *Shell) OnClose() bool {
	s.mu.Lock()
	if s.cancel == nil || s.done {
		s.mu.Unlock()
		return false
	}
	if s.closing {
		s.mu.Unlock()
		return true
	}
	tray := s.tray
	s.mu.Unlock()
	if tray {
		s.hideToTray()
	} else {
		s.beginDrain()
	}
	return true
}

// beginDrain starts the shutdown once: it cancels the Node's context, shows the
// window if it was hidden and sets ClosingTitle. The window stays open until
// Run returns and Serve quits.
func (s *Shell) beginDrain() {
	s.mu.Lock()
	if s.closing || s.done || s.cancel == nil {
		s.mu.Unlock()
		return
	}
	s.closing = true
	wasHidden := s.hidden
	s.hidden = false
	cancel, win := s.cancel, s.win
	s.mu.Unlock()
	s.stopToasts()
	cancel()
	if wasHidden {
		win.Show()
	}
	win.SetTitle(ClosingTitle)
}

// OnSecondInstance runs in the first instance when another launch is refused:
// it brings the window back. It never starts or touches the Node.
func (s *Shell) OnSecondInstance() { s.ShowWindow() }

// Serve is Start plus the lifecycle: it keeps w for OnClose and
// OnSecondInstance, and calls Quit with the exit code once Run has returned.
// A probe failure counts as exit 1.
func (s *Shell) Serve(ctx context.Context, w Window) int {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.mu.Lock()
	s.win, s.cancel = w, cancel
	s.mu.Unlock()

	exit, err := s.Start(ctx, w)
	switch {
	case errors.Is(err, ErrPortBusy):
		exit = ExitPortBusy
	case err != nil:
		exit = 1
	}
	s.mu.Lock()
	s.done = true
	closing := s.closing
	s.mu.Unlock()
	s.stopToasts()
	s.alertFor(exit, closing)
	if s.Quit != nil {
		s.Quit(exit)
	}
	return exit
}

// New returns a Shell wired to the real Node, the real probe and the embedded client.
func New() *Shell {
	return &Shell{Run: nodeapp.Run, Probe: ProbeAddr, Web: webdist.FS(), Sink: io.Discard}
}

// BuildURL returns the one navigation URL: base, a slash and the pairing fragment.
// It concatenates instead of formatting so the code never passes through fmt.
func BuildURL(base, code string) string {
	return strings.TrimRight(base, "/") + "/#code=" + code
}

// ProbeAddr reports ErrPortBusy when addr is taken and another error for any
// other failure. It binds and closes at once, so nothing stays listening.
func ProbeAddr(addr string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		var errno syscall.Errno
		// 10048 is WSAEADDRINUSE, which Go's Windows listener returns as is.
		if errors.As(err, &errno) && (errno == syscall.EADDRINUSE || errno == 10048) {
			return ErrPortBusy
		}
		return fmt.Errorf("shell: probe %s: %w", addr, err)
	}
	return ln.Close()
}

// Start probes the port, runs the Node and navigates w when it is ready. It
// blocks until Run returns and gives back Run's exit code. A busy or unusable
// port is an error and Run is never called.
func (s *Shell) Start(ctx context.Context, w Window) (int, error) {
	// The address is fixed: no fallback port, whatever the environment says.
	if err := os.Setenv(AddrEnv, Addr); err != nil {
		return 0, err
	}
	if err := s.Probe(Addr); err != nil {
		return 0, err
	}
	sink := s.Sink
	if s.OpenLog != nil {
		if f, err := s.OpenLog(); err == nil {
			defer f.Close()
			sink = f
		}
	}
	exit := s.Run(ctx, nodeapp.Options{
		Stderr:             sink,
		Stdin:              nil,
		Web:                s.Web,
		Quiet:              true,
		Version:            s.Version,
		OnApprovalAsked:    s.OnApprovalAsked,
		OnApprovalResolved: s.OnApprovalResolved,
		OnReady: func(base, code string) {
			s.mu.Lock()
			s.base = base
			s.mu.Unlock()
			w.SetURL(BuildURL(base, code))
			w.Show()
		},
	})
	return exit, nil
}
