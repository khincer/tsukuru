package claude

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
)

// spawnConfig describes one session child.
type spawnConfig struct {
	Bin            string   // resolved executable (see resolveBin)
	Dir            string   // the session's working directory
	SessionID      string   // must be a UUID, unless New
	New            bool     // start a new session (no --resume); SessionID is then empty
	PermissionMode string   // "", "default" or "acceptEdits"
	Env            []string // base environment; nil means os.Environ(). Filtered by childEnv.
}

// stdioSession is one `claude -p` child driven over stdin/stdout. Its
// stdin has a single writer goroutine; its stdout is decoded into recv.
// stderr goes to the null device: it is never read, stored or surfaced.
//
// The adapter sends nothing but user frames (no `initialize`, live check
// L2) plus, in later slices, control responses and interrupts.
type stdioSession struct {
	sid   string
	tree  procTree
	stdin *os.File
	w     *writer

	msgs chan Message
	dead chan struct{} // closed when the process has ended
	code int           // valid after dead is closed

	closeOnce  sync.Once
	interrupts atomic.Uint64 // numbers the interrupt requests: tsk_1, tsk_2, ...
}

// newStdioSession validates the session id and directory, then starts the
// child. Errors carry fixed text only: no path, argument or environment
// value is ever included.
func newStdioSession(cfg spawnConfig) (*stdioSession, error) {
	argv, err := buildArgv(cfg.SessionID, cfg.PermissionMode)
	if cfg.New {
		argv, err = buildNewArgv(cfg.PermissionMode)
	}
	if err != nil {
		return nil, err
	}
	if fi, err := os.Stat(cfg.Dir); err != nil || !fi.IsDir() {
		return nil, errDirGone
	}
	env := cfg.Env
	if env == nil {
		env = os.Environ()
	}

	inR, inW, err := os.Pipe()
	if err != nil {
		return nil, errStart
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		_ = inR.Close()
		_ = inW.Close()
		return nil, errStart
	}
	cmd := exec.Command(cfg.Bin, argv...) // not CommandContext: the tree owner kills
	cmd.Dir = cfg.Dir
	cmd.Env = childEnv(env)
	cmd.Stdin, cmd.Stdout = inR, outW // *os.File: no copying goroutines, stderr stays null
	tree, err := startProc(cmd)
	_ = inR.Close() // the child holds its own copies
	_ = outW.Close()
	if err != nil {
		_ = inW.Close()
		_ = outR.Close()
		return nil, errStart
	}

	s := &stdioSession{sid: cfg.SessionID, tree: tree, stdin: inW,
		msgs: make(chan Message, 64), dead: make(chan struct{})}
	s.w = newWriter(inW, s.kill)
	go s.readLoop(outR)
	go func() {
		s.code = tree.wait()
		s.w.close()
		close(s.dead)
	}()
	return s, nil
}

// readLoop decodes stdout until it ends, then closes msgs.
func (s *stdioSession) readLoop(r *os.File) {
	defer close(s.msgs)
	defer r.Close()
	dec := NewDecoder(r)
	for {
		m, err := dec.Next()
		if err != nil {
			return
		}
		select {
		case s.msgs <- m:
		case <-s.dead:
			return
		}
	}
}

// answer writes the control response to one permission request. Like a prompt, it
// is bounded by ctx: a write that does not finish retires the child.
func (s *stdioSession) answer(ctx context.Context, requestID string, d decision) error {
	b, err := answerFrame(requestID, d)
	if err != nil {
		return err
	}
	return s.w.send(ctx, append(b, '\n'))
}

// recv returns the decoded messages; it is closed when the child's stdout ends.
func (s *stdioSession) recv() <-chan Message { return s.msgs }

// wait blocks until the child has ended and returns its exit code.
func (s *stdioSession) wait() int {
	<-s.dead
	return s.code
}

// kill ends the child (and, with S1c2, its tree). It is idempotent.
func (s *stdioSession) kill() { s.tree.kill() }

// closeInput closes the child's stdin so that it ends by itself.
func (s *stdioSession) closeInput() {
	s.closeOnce.Do(func() {
		s.w.close()
		_ = s.stdin.Close()
	})
}

type userFrame struct {
	Type            string      `json:"type"`
	SessionID       string      `json:"session_id"`
	Message         userMessage `json:"message"`
	ParentToolUseID *string     `json:"parent_tool_use_id"`
}

type userMessage struct {
	Role    string     `json:"role"`
	Content []textPart `json:"content"`
}

type textPart struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// sendUser writes one stream-json user message and returns once the pipe
// accepted it (not when the run ends). ctx bounds the write: if it ends
// first the child is killed and errWriteTimeout is returned, so the prompt
// can never be delivered later. The text appears in no error.
func (s *stdioSession) sendUser(ctx context.Context, text string) error {
	b, err := json.Marshal(userFrame{
		Type:      "user",
		SessionID: s.sid,
		Message:   userMessage{Role: "user", Content: []textPart{{Type: "text", Text: text}}},
	})
	if err != nil {
		return errPipeClosed // unreachable for strings; keep the text fixed
	}
	return s.w.send(ctx, append(b, '\n'))
}
