package opencode

import (
	"bufio"
	"io"
	"strings"
	"sync/atomic"
	"testing"
)

// open reads server.connected before serve installs a hook: a nil hook must be tolerated.
func TestLiveReaderNilBeatDuringOpen(t *testing.T) {
	var beat atomic.Pointer[func()]
	lr := &liveReader{ReadCloser: io.NopCloser(strings.NewReader("data: x\n\n")), beat: &beat}
	br := bufio.NewReader(lr)
	if got, err := readFrame(br); err != nil || got != "x" {
		t.Fatalf("readFrame = %q, %v", got, err)
	}
}

func TestLiveReaderBeatResetsWatchdog(t *testing.T) {
	var beat atomic.Pointer[func()]
	n := 0
	hook := func() { n++ }
	beat.Store(&hook)
	lr := &liveReader{ReadCloser: io.NopCloser(strings.NewReader(":\n\n")), beat: &beat}
	buf := make([]byte, 16)
	if got, err := lr.Read(buf); got != 3 || err != nil || n != 1 {
		t.Fatalf("first read = %d, %v, beats %d; want 3, nil, 1", got, err, n)
	}
	if got, err := lr.Read(buf); got != 0 || err != io.EOF || n != 1 {
		t.Fatalf("second read = %d, %v, beats %d; want 0, EOF, still 1", got, err, n)
	}
	beat.Store(nil) // cleared while a resync runs
	lr = &liveReader{ReadCloser: io.NopCloser(strings.NewReader("x")), beat: &beat}
	if _, err := lr.Read(buf); err != nil || n != 1 {
		t.Fatalf("read with a cleared hook beat %d times, err %v", n, err)
	}
}

func TestDataFrameBuffered(t *testing.T) {
	for _, tc := range []struct {
		name, in string
		want     bool
	}{
		{"complete LF", "data: {}\n\n", true},
		{"complete CRLF", "data: {}\r\n\r\n", true},
		{"comment then frame", ":\n\ndata: x\n\n", true},
		{"comment only", ":\n\n", false},
		{"comment lines only", ": a\n: b\n\n", false},
		{"partial no blank line", "data: {}\n", false},
		{"partial no newline", "data: {}", false},
		{"frame then partial", "data: a\n\ndata: b", true},
		{"comment then partial", ":\n\ndata: x", false},
		{"empty", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			br := bufio.NewReader(strings.NewReader(tc.in))
			br.Peek(1) // fill the buffer
			before := br.Buffered()
			if got := dataFrameBuffered(br); got != tc.want {
				t.Fatalf("dataFrameBuffered(%q) = %v, want %v", tc.in, got, tc.want)
			}
			if br.Buffered() != before {
				t.Fatalf("consumed %d buffered bytes", before-br.Buffered())
			}
		})
	}
}
