package shell

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"tsukuru/desktop/internal/logfile"
	"tsukuru/node/nodeapp"
)

// recSink is a WriteCloser that records what it got and whether it was closed.
type recSink struct {
	mu     sync.Mutex
	buf    strings.Builder
	closed bool
}

func (r *recSink) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.buf.Write(p)
}

func (r *recSink) Close() error { r.mu.Lock(); r.closed = true; r.mu.Unlock(); return nil }

func (r *recSink) state() (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.buf.String(), r.closed
}

// The shell core never wires the real file itself: a test calling New must not
// write into the user's local app data. main wires it.
func TestNewLeavesTheLogFileUnwired(t *testing.T) {
	if New().OpenLog != nil {
		t.Error("New wires OpenLog; only the adapter may")
	}
}

// The opened log is the Node's Stderr, open for the whole Run and closed after it.
func TestOpenedLogIsTheNodesStderrAndClosedAfterRun(t *testing.T) {
	sink := &recSink{}
	s := New()
	s.Probe = func(string) error { return nil }
	s.OpenLog = func() (io.WriteCloser, error) { return sink, nil }
	closedDuringRun := true
	s.Run = func(_ context.Context, o nodeapp.Options) int {
		io.WriteString(o.Stderr, "tsukuru: hello\n")
		_, closedDuringRun = sink.state()
		return 0
	}
	if _, err := s.Start(context.Background(), &fakeWindow{}); err != nil {
		t.Fatal(err)
	}
	got, closed := sink.state()
	if got != "tsukuru: hello\n" || closedDuringRun || !closed {
		t.Errorf("sink=%q closedDuringRun=%v closedAfter=%v", got, closedDuringRun, closed)
	}
}

// A busy port opens no log: nothing would be written to it.
func TestBusyPortOpensNoLog(t *testing.T) {
	opened := false
	s := New()
	s.Probe = func(string) error { return ErrPortBusy }
	s.OpenLog = func() (io.WriteCloser, error) { opened = true; return &recSink{}, nil }
	s.Start(context.Background(), &fakeWindow{})
	if opened {
		t.Error("the log was opened for a busy port")
	}
}

// A log that cannot be opened is no reason to stop: the app starts on the
// discard sink, navigates, shows no dialog and exits as the Node did.
func TestUnopenableLogFallsBackToDiscardAndStillStarts(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	openers := map[string]func() (io.WriteCloser, error){
		"error":     func() (io.WriteCloser, error) { return nil, errors.New("no log") },
		"real file": func() (io.WriteCloser, error) { return logfile.Open(filepath.Join(file, "logs")) },
	}
	for name, opener := range openers {
		t.Run(name, func(t *testing.T) {
			var o nodeapp.Options
			s := fakeShell(&o, 0)
			s.OpenLog = opener
			var alerts []string
			s.Alert = func(_, text string) { alerts = append(alerts, text) }
			w := &fakeWindow{}
			if exit := s.Serve(context.Background(), w); exit != 0 {
				t.Errorf("Serve = %d, want 0", exit)
			}
			if o.Stderr == nil {
				t.Fatal("Run got a nil Stderr")
			}
			if _, err := io.WriteString(o.Stderr, "x"); err != nil {
				t.Errorf("fallback sink not writable: %v", err)
			}
			if got := strings.Join(w.log(), "|"); got != "url:http://127.0.0.1:7878/#code="+secretCode+"|show" {
				t.Errorf("window calls = %q", got)
			}
			if len(alerts) != 0 {
				t.Errorf("dialogs = %q, want none", alerts)
			}
		})
	}
}

// S1 end to end: the real Node, run through the shell into the real log file,
// leaves its startup line there and never the pairing code or the token, even
// after the code has been exchanged.
func TestRealNodeLogFileHoldsStartupButNoCodeOrToken(t *testing.T) {
	const tokenSentinel = "SENTINELtokenSENTINELtokenSENTINEL_42"
	for k, v := range map[string]string{
		"TSUKURU_PROVIDER": "fake", "TSUKURU_TOKEN": tokenSentinel, "TSUKURU_ADDR": "",
		"TSUKURU_DB_PATH":         filepath.Join(t.TempDir(), "db", "tsukuru.db"),
		"TSUKURU_ALLOWED_ORIGINS": "", "TSUKURU_PUBLIC_URL": "", "TSUKURU_WEB_DIR": "",
	} {
		t.Setenv(k, v)
	}
	dir := filepath.Join(t.TempDir(), "Tsukuru", "logs")
	s := New()
	s.Probe = func(string) error { return nil }
	s.OpenLog = func() (io.WriteCloser, error) { return logfile.Open(dir) }
	// The real Run, on an ephemeral port: Start has just pinned 7878, which a
	// developer's own Tsukuru may hold.
	s.Run = func(ctx context.Context, o nodeapp.Options) int {
		os.Setenv(AddrEnv, "127.0.0.1:0")
		return nodeapp.Run(ctx, o)
	}
	w := &fakeWindow{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan int, 1)
	go func() { done <- s.Serve(ctx, w) }()

	var url string
	for deadline := time.Now().Add(15 * time.Second); url == "" && time.Now().Before(deadline); {
		for _, c := range w.log() {
			if strings.HasPrefix(c, "url:") {
				url = strings.TrimPrefix(c, "url:")
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	base, code, ok := strings.Cut(url, "/#code=")
	if !ok || len(code) != 8 {
		cancel()
		<-done
		t.Fatalf("no ready URL with a code: %q", url)
	}
	res, err := http.Post(base+"/api/v1/auth/exchange", "application/json",
		strings.NewReader(`{"code":"`+code+`","name":"t"}`))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusCreated {
		t.Errorf("exchange = %d, want 201", res.StatusCode)
	}
	cancel()
	select {
	case exit := <-done:
		if exit != 0 {
			t.Errorf("Serve = %d, want 0", exit)
		}
	case <-time.After(40 * time.Second):
		t.Fatal("Serve did not return")
	}

	b, err := os.ReadFile(filepath.Join(dir, logfile.Name))
	if err != nil {
		t.Fatal(err)
	}
	log := string(b)
	if !strings.Contains(log, "tsukuru: open "+base+"/") {
		t.Errorf("the log lacks the startup line:\n%s", log)
	}
	for _, secret := range []string{code, tokenSentinel, "#code=", "tsukuru: pair"} {
		if strings.Contains(log, secret) {
			t.Errorf("the log file carries a secret (%d bytes of log, not echoed)", len(log))
		}
	}
}
