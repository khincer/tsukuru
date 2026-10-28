package claude

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strconv"
)

// DefaultMaxLine is the longest stdout line the decoder keeps (16 MiB).
// A longer line is discarded up to its newline.
const DefaultMaxLine = 16 << 20

// errRead is the only non-EOF error Next returns. It is fixed text: the
// underlying error is dropped so nothing from the child can leak.
var errRead = errors.New("the Claude output stream could not be read")

// Decoder reads newline-delimited JSON from a child's stdout, tolerantly.
//
// An unknown type, an unknown field, a blank line and a CRLF ending are
// all fine. A malformed line or a line over the cap is skipped and
// counted; its content is never kept, returned or logged. The decoder
// has no logger and returns no error for a bad line, so there is nothing
// to leak through.
type Decoder struct {
	r         *bufio.Reader
	max       int
	buf       []byte
	skipped   int
	oversized int
	unknown   int
	peak      int
}

// NewDecoder returns a Decoder with the default 16 MiB line cap.
func NewDecoder(r io.Reader) *Decoder { return newDecoder(r, DefaultMaxLine) }

func newDecoder(r io.Reader, max int) *Decoder {
	return &Decoder{r: bufio.NewReaderSize(r, 64<<10), max: max}
}

// Skipped counts lines dropped as malformed or oversized.
func (d *Decoder) Skipped() int { return d.skipped }

// Oversized counts the lines dropped for exceeding the cap (also in Skipped).
func (d *Decoder) Oversized() int { return d.oversized }

// Unknown counts well-formed lines whose type is not one the decoder knows.
func (d *Decoder) Unknown() int { return d.unknown }

// peakBuffer is the largest line buffer capacity held, for the memory bound test.
func (d *Decoder) peakBuffer() int { return d.peak }

// Next returns the next known message. It returns io.EOF when the stream
// ends (also on every later call). A read failure returns a fixed-text
// error; a bad line never does.
func (d *Decoder) Next() (Message, error) {
	for {
		line, over, err := d.readLine()
		if err != nil {
			return Message{}, err
		}
		if over {
			d.oversized++
			d.skipped++
			continue
		}
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		m, ok := decodeLine(line)
		if !ok {
			d.skipped++
			continue
		}
		if m.Kind == KindUnknown {
			d.unknown++
			continue
		}
		return m, nil
	}
}

// readLine returns the next line without its terminator. When the line
// exceeds the cap it returns over=true and holds nothing: the rest is
// read and thrown away, so memory stays bounded by the cap.
func (d *Decoder) readLine() (line []byte, over bool, err error) {
	d.buf = d.buf[:0]
	got := false
	for {
		chunk, rerr := d.r.ReadSlice('\n')
		if len(chunk) > 0 {
			got = true
			content := chunk
			if content[len(content)-1] == '\n' {
				content = content[:len(content)-1]
				if n := len(content); n > 0 && content[n-1] == '\r' {
					content = content[:n-1]
				}
			}
			if !over {
				if len(d.buf)+len(content) > d.max {
					over = true
					d.buf = d.buf[:0]
				} else {
					d.buf = append(d.buf, content...)
					if c := cap(d.buf); c > d.peak {
						d.peak = c
					}
				}
			}
		}
		switch {
		case rerr == nil:
			return d.buf, over, nil
		case errors.Is(rerr, bufio.ErrBufferFull):
			continue
		case errors.Is(rerr, io.EOF):
			if got {
				return d.buf, over, nil
			}
			return nil, false, io.EOF
		default:
			return nil, false, errRead
		}
	}
}

// decodeLine parses one non-blank line. ok is false for malformed input
// (not a JSON object). A well-formed object of an unknown type returns
// Kind == KindUnknown.
func decodeLine(line []byte) (Message, bool) {
	var e envelope
	if err := json.Unmarshal(line, &e); err != nil {
		return Message{}, false
	}
	m := Message{
		Type:              asString(e.Type),
		Subtype:           asString(e.Subtype),
		SessionID:         asString(e.SessionID),
		RequestID:         asID(e.RequestID),
		Request:           e.Request,
		Response:          e.Response,
		IsError:           asBool(e.IsError),
		Result:            asString(e.Result),
		StopReason:        asString(e.StopReason),
		TerminalReason:    asString(e.TerminalReason),
		NumTurns:          asInt(e.NumTurns),
		ErrorCount:        arrayLen(e.Errors),
		Capabilities:      asStrings(e.Capabilities),
		ClaudeCodeVersion: asString(e.ClaudeCodeVersion),
	}
	switch m.Type {
	case "system":
		if m.Subtype == "init" {
			m.Kind = KindSystemInit
		} else {
			m.Kind = KindSystem
		}
	case "assistant":
		m.Kind = KindAssistant
	case "user":
		m.Kind = KindUser
	case "stream_event":
		m.Kind = KindStreamEvent
	case "result":
		m.Kind = KindResult
	case "control_request":
		m.Kind = KindControlRequest
	case "control_response":
		m.Kind = KindControlResponse
		if m.RequestID == "" && len(m.Response) > 0 {
			var r struct {
				RequestID json.RawMessage `json:"request_id"`
			}
			if json.Unmarshal(m.Response, &r) == nil {
				m.RequestID = asID(r.RequestID)
			}
		}
	case "control_cancel_request":
		m.Kind = KindControlCancel
	case "rate_limit_event":
		m.Kind = KindRateLimit
	}
	return m, true
}

// The helpers below read one field leniently: the wrong type is the zero value.

func asString(raw json.RawMessage) string {
	var s string
	_ = json.Unmarshal(raw, &s)
	return s
}

// asID reads a request id: a string on the wire, a number tolerated.
func asID(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var n json.Number
	if json.Unmarshal(raw, &n) == nil && n != "" {
		return n.String()
	}
	return ""
}

func asBool(raw json.RawMessage) bool {
	var b bool
	_ = json.Unmarshal(raw, &b)
	return b
}

func asInt(raw json.RawMessage) int {
	var n json.Number
	if json.Unmarshal(raw, &n) != nil {
		return 0
	}
	i, err := strconv.Atoi(n.String())
	if err != nil {
		return 0
	}
	return i
}

func asStrings(raw json.RawMessage) []string {
	var s []string
	if json.Unmarshal(raw, &s) != nil {
		return nil
	}
	return s
}

func arrayLen(raw json.RawMessage) int {
	var a []json.RawMessage
	if json.Unmarshal(raw, &a) != nil {
		return 0
	}
	return len(a)
}
