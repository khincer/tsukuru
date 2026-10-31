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
	"os"
	"strings"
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

// Window is the part of the native window the shell drives.
type Window interface {
	SetURL(url string)
	Show()
	Focus()
	SetTitle(title string)
}

// Shell holds the seams the adapter and the tests replace.
type Shell struct {
	Run     func(ctx context.Context, o nodeapp.Options) int
	Probe   func(addr string) error
	Web     fs.FS
	Sink    io.Writer
	Version string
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
	exit := s.Run(ctx, nodeapp.Options{
		Stderr:  s.Sink,
		Stdin:   nil,
		Web:     s.Web,
		Quiet:   true,
		Version: s.Version,
		OnReady: func(base, code string) {
			w.SetURL(BuildURL(base, code))
			w.Show()
		},
	})
	return exit, nil
}
