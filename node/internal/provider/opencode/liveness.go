package opencode

import (
	"bufio"
	"bytes"
	"io"
	"sync/atomic"
)

// liveReader wraps a stream body and calls the beat hook whenever bytes arrive, so SSE
// comment heartbeats count as liveness although readFrame skips them. The hook is
// installed after open has read server.connected and may be absent: a nil hook is a no-op.
type liveReader struct {
	io.ReadCloser
	beat *atomic.Pointer[func()]
}

func (l *liveReader) Read(p []byte) (int, error) {
	n, err := l.ReadCloser.Read(p)
	if n > 0 {
		if f := l.beat.Load(); f != nil {
			(*f)()
		}
	}
	return n, err
}

// dataFrameBuffered reports whether the bytes already buffered hold a complete data
// frame (a data: line and its blank line; LF or CRLF), without consuming them. Comment-only
// and partial blocks do not count. When it is false the next readFrame may block, and when
// it is true it returns without blocking.
func dataFrameBuffered(br *bufio.Reader) bool {
	b, _ := br.Peek(br.Buffered())
	_, err := readFrame(bufio.NewReader(bytes.NewReader(b)))
	return err == nil
}
