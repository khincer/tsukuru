package claude

import (
	"context"
	"errors"
	"io"
	"sync"
)

var (
	// errWriteTimeout: a frame was not accepted by the pipe in time. The
	// child has been retired, so the frame can never be delivered later.
	errWriteTimeout = errors.New("the Claude process did not accept input")
	// errPipeClosed: the pipe is closed, the child already ended, or the
	// writer was retired before the frame was written. Nothing was
	// delivered, so the caller may respawn once and retry.
	errPipeClosed = errors.New("the Claude process input is closed")
)

const writerQueue = 64

// writer is the single owner of a child's stdin. Callers hand it whole
// frames; one goroutine writes them one at a time, so frames never
// interleave. A frame that is not accepted before its context ends retires
// the child (retire is called) instead of staying queued, which is what
// guarantees a timed-out prompt is never delivered afterwards.
type writer struct {
	w      io.Writer
	q      chan *frame
	stop   chan struct{}
	done   chan struct{} // closed when the loop has returned
	once   sync.Once
	retire func()
}

type frame struct {
	b   []byte
	res chan error // buffered: the loop never blocks on a caller that left
}

// newWriter starts the writer goroutine over w. retire is called at most
// once, when a send times out.
func newWriter(w io.Writer, retire func()) *writer {
	wr := &writer{w: w, q: make(chan *frame, writerQueue), stop: make(chan struct{}),
		done: make(chan struct{}), retire: retire}
	go wr.loop()
	return wr
}

func (w *writer) loop() {
	defer close(w.done)
	for {
		select {
		case f := <-w.q:
			f.res <- w.write(f.b)
		case <-w.stop:
			for { // nothing queued is written any more
				select {
				case f := <-w.q:
					f.res <- errPipeClosed
				default:
					return
				}
			}
		}
	}
}

func (w *writer) write(b []byte) error {
	select {
	case <-w.stop:
		return errPipeClosed
	default:
	}
	if _, err := w.w.Write(b); err != nil {
		return errPipeClosed // the pipe error can carry paths: drop it
	}
	return nil
}

// close stops the writer without retiring the child (it ended or its input
// was closed on purpose). Queued frames fail with errPipeClosed.
func (w *writer) close() { w.once.Do(func() { close(w.stop) }) }

// timedOut closes the writer and retires the child, exactly once.
func (w *writer) timedOut() {
	w.once.Do(func() {
		close(w.stop)
		w.retire()
	})
}

// send queues one complete frame and waits until it is written. ctx bounds
// the whole wait; when it ends first the child is retired and
// errWriteTimeout is returned.
func (w *writer) send(ctx context.Context, b []byte) error {
	select {
	case <-w.stop: // a stopped writer takes nothing, whatever the queue has room for
		return errPipeClosed
	default:
	}
	f := &frame{b: b, res: make(chan error, 1)}
	select {
	case w.q <- f:
	case <-w.stop:
		return errPipeClosed
	case <-ctx.Done():
		w.timedOut()
		return errWriteTimeout
	}
	select {
	case err := <-f.res:
		return err
	case <-w.done: // the loop is gone; an answer may still have been left behind
		select {
		case err := <-f.res:
			return err
		default:
			return errPipeClosed
		}
	case <-ctx.Done():
		w.timedOut()
		return errWriteTimeout
	}
}
