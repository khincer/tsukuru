package push

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultBaseURL is the Expo Push service. It is overridden only by code
	// (a Client field), never by an environment variable.
	DefaultBaseURL = "https://exp.host"

	sendPath = "/--/api/v2/push/send"

	maxSendBatch = 100
	maxBody      = 1 << 20
	maxAttempts  = 3
	firstBackoff = time.Second
)

// Fixed errors: none carries text taken from an Expo response, because Expo
// error bodies echo push tokens.
var (
	// ErrTransport is a network failure reaching the Expo service.
	ErrTransport = errors.New("push: expo request failed")
	// ErrBadResponse is a response that is oversized, malformed or misaligned.
	ErrBadResponse = errors.New("push: unusable expo response")
)

// StatusError is a non-success HTTP status from the Expo service.
type StatusError struct{ Status int }

func (e *StatusError) Error() string { return "push: expo http status " + strconv.Itoa(e.Status) }

// Message is one push notification addressed to one device.
type Message struct {
	To        Token             `json:"to"`
	Title     string            `json:"title,omitempty"`
	Body      string            `json:"body,omitempty"`
	Data      map[string]string `json:"data,omitempty"`
	ChannelID string            `json:"channelId,omitempty"`
	Priority  string            `json:"priority,omitempty"`
}

// Ticket is Expo's answer for one message of a send request.
type Ticket struct {
	Status string // "ok" or "error"
	ID     string // receipt id, set when Status is "ok"
	Error  string // fixed error code, set when Status is "error"
}

// DeviceNotRegistered reports that Expo no longer knows the device.
func (t Ticket) DeviceNotRegistered() bool { return t.Error == errDeviceNotRegistered }

const (
	errDeviceNotRegistered = "DeviceNotRegistered"
	errUnknown             = "Unknown"
)

// knownErrors is the closed set of Expo error codes kept. Anything else is
// folded to errUnknown so no response text is retained.
var knownErrors = map[string]bool{
	errDeviceNotRegistered: true,
	"MessageTooBig":        true,
	"MessageRateExceeded":  true,
	"InvalidCredentials":   true,
}

// Client talks to the Expo Push API. The zero value is usable: it targets
// DefaultBaseURL with a bounded http.Client.
type Client struct {
	BaseURL     string
	HTTP        *http.Client
	AccessToken string // optional; sent as a Bearer header only when set
	Logger      *slog.Logger
	// Sleep waits between retries; injectable so tests need no real time.
	Sleep func(context.Context, time.Duration) error
}

func (c *Client) logger() *slog.Logger {
	if c.Logger != nil {
		return c.Logger
	}
	return slog.New(slog.DiscardHandler)
}

func (c *Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return defaultHTTP
}

var defaultHTTP = &http.Client{
	Timeout: 30 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

func (c *Client) sleep(ctx context.Context, d time.Duration) error {
	if c.Sleep != nil {
		return c.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (c *Client) url(path string) string {
	base := c.BaseURL
	if base == "" {
		base = DefaultBaseURL
	}
	return strings.TrimRight(base, "/") + path
}

// Send posts msgs in batches of at most 100 and returns one ticket per
// message, in order. A batch that fails yields error tickets for its slots and
// the first failure is returned after every batch was attempted; a cancelled
// context stops early.
func (c *Client) Send(ctx context.Context, msgs []Message) ([]Ticket, error) {
	tickets := make([]Ticket, len(msgs))
	for i := range tickets {
		tickets[i] = Ticket{Status: "error", Error: errUnknown}
	}
	var first error
	for start := 0; start < len(msgs); start += maxSendBatch {
		end := min(start+maxSendBatch, len(msgs))
		body, err := json.Marshal(msgs[start:end])
		if err == nil {
			var data []byte
			data, err = c.post(ctx, sendPath, body)
			if err == nil {
				err = decodeTickets(data, tickets[start:end])
			}
		}
		if err != nil {
			if ctx.Err() != nil {
				return tickets, ctx.Err()
			}
			if first == nil {
				first = err
			}
		}
	}
	return tickets, first
}

type wireTicket struct {
	Status  string `json:"status"`
	ID      string `json:"id"`
	Details struct {
		Error string `json:"error"`
	} `json:"details"`
}

func decodeTickets(data []byte, out []Ticket) error {
	var resp struct {
		Data []wireTicket `json:"data"`
	}
	if err := json.Unmarshal(data, &resp); err != nil || len(resp.Data) != len(out) {
		return ErrBadResponse
	}
	for i, w := range resp.Data {
		out[i] = foldTicket(w)
	}
	return nil
}

func foldTicket(w wireTicket) Ticket {
	if w.Status == "ok" {
		return Ticket{Status: "ok", ID: w.ID}
	}
	code := w.Details.Error
	if !knownErrors[code] {
		code = errUnknown
	}
	return Ticket{Status: "error", Error: code}
}

// post sends body with up to three attempts, backing off 1 s then 2 s on a
// 429 or 5xx. It returns the raw response body of the first 2xx answer.
func (c *Client) post(ctx context.Context, path string, body []byte) ([]byte, error) {
	lg := c.logger()
	backoff := firstBackoff
	var last error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		data, status, err := c.once(ctx, path, body)
		switch {
		case err == nil && status/100 == 2:
			return data, nil
		case err != nil:
			last = err
			lg.Warn("expo request failed", "attempt", attempt)
		default:
			last = &StatusError{Status: status}
			lg.Warn("expo request failed", "status", status, "attempt", attempt)
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		retryable := errors.Is(err, ErrTransport) || status == http.StatusTooManyRequests || status >= 500
		if !retryable || attempt == maxAttempts {
			break
		}
		if serr := c.sleep(ctx, backoff); serr != nil {
			return nil, serr
		}
		backoff *= 2
	}
	return nil, last
}

// once performs one request. Its error is always a fixed value.
func (c *Client) once(ctx context.Context, path string, body []byte) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url(path), bytes.NewReader(body))
	if err != nil {
		return nil, 0, ErrTransport
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if c.AccessToken != "" {
		req.Header.Set("Authorization", "Bearer "+c.AccessToken)
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return nil, 0, ErrTransport
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, resp.StatusCode, ErrTransport
	}
	if len(data) > maxBody {
		return nil, resp.StatusCode, ErrBadResponse
	}
	return data, resp.StatusCode, nil
}
