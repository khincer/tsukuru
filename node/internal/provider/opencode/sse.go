package opencode

import (
	"bufio"
	"bytes"
)

// maxFrame bounds one SSE frame; a larger one is skipped, not fatal.
const maxFrame = 4 << 20

// readLine returns the next line including its terminator. Lines longer than
// limit are consumed but reported as over, so memory stays bounded.
func readLine(br *bufio.Reader, limit int) (line []byte, over bool, err error) {
	for {
		chunk, e := br.ReadSlice('\n')
		if !over {
			if len(line)+len(chunk) > limit {
				over, line = true, nil
			} else {
				line = append(line, chunk...)
			}
		}
		if e != bufio.ErrBufferFull {
			return line, over, e
		}
	}
}

// readFrame returns the data of the next SSE frame: CRLF or LF, multiple data
// lines joined with "\n", one leading space stripped, other fields ignored.
// Frames over maxFrame are skipped. It returns the read error (io.EOF at the end).
func readFrame(br *bufio.Reader) (string, error) {
	var data []byte
	var has, skip bool
	for {
		line, over, err := readLine(br, maxFrame)
		if err != nil {
			return "", err
		}
		skip = skip || over
		line = bytes.TrimRight(line, "\r\n")
		switch {
		case len(line) == 0 && !over:
			if has && !skip {
				return string(data), nil
			}
			data, has, skip = nil, false, false
		case skip:
		case bytes.HasPrefix(line, []byte("data:")):
			v := bytes.TrimPrefix(line[5:], []byte(" "))
			if len(data)+len(v)+1 > maxFrame {
				data, skip = nil, true
				continue
			}
			if has {
				data = append(data, '\n')
			}
			data, has = append(data, v...), true
		}
	}
}
