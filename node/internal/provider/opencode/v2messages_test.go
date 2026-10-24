package opencode

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"tsukuru/node/internal/provider"
	"tsukuru/node/internal/provider/opencode/ocstub"
)

// historyServer serves msgs (oldest first) like the real list: order=desc reverses them and
// limit keeps the first n of that order. It records every request URI.
func historyServer(t *testing.T, msgs []string) (v2, *[]string) {
	t.Helper()
	var uris []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		uris = append(uris, r.URL.RequestURI())
		out := append([]string(nil), msgs...)
		if r.URL.Query().Get("order") == "desc" {
			for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
				out[i], out[j] = out[j], out[i]
			}
		}
		if n, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && n < len(out) {
			out = out[:n]
		}
		fmt.Fprintf(w, `{"data":[%s],"cursor":{}}`, strings.Join(out, ","))
	}))
	t.Cleanup(srv.Close)
	return v2{newClient(srv.URL, "")}, &uris
}

func userMsg(n int) string {
	return fmt.Sprintf(`{"id":"msg_%d","type":"user","text":"t%d","time":{"created":%d}}`, n, n, n*1000)
}

func TestV2MessagesOrderingLimit(t *testing.T) {
	b, uris := historyServer(t, []string{userMsg(1), userMsg(2), userMsg(3), userMsg(4), userMsg(5)})
	got, err := b.messages(bg, "ses_1", 3)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, m := range got {
		ids = append(ids, m.ID)
	}
	if want := []string{"msg_3", "msg_4", "msg_5"}; !reflect.DeepEqual(ids, want) {
		t.Errorf("ids = %v, want the newest 3, oldest first %v", ids, want)
	}
	if want := []string{"/api/session/ses_1/message?limit=3&order=desc"}; !reflect.DeepEqual(*uris, want) {
		t.Errorf("requests = %v, want %v", *uris, want)
	}
	// Fewer messages than the limit: all of them, still oldest first.
	got, err = b.messages(bg, "ses_1", 50)
	if err != nil || len(got) != 5 || got[0].ID != "msg_1" || got[4].ID != "msg_5" {
		t.Errorf("limit 50 = %+v %v", got, err)
	}
}

func TestV2MessagesLimitZero(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer srv.Close()
	for _, limit := range []int{0, -1} {
		got, err := v2{newClient(srv.URL, "")}.messages(bg, "ses_1", limit)
		if err != nil || got == nil || len(got) != 0 {
			t.Errorf("limit %d = %#v %v, want an empty non-nil slice", limit, got, err)
		}
	}
	if calls.Load() != 0 {
		t.Errorf("%d requests, want none", calls.Load())
	}
}

func TestV2MessagesRoleMapping(t *testing.T) {
	text := provider.Part{Type: "text", Text: "hello"}
	cases := []struct {
		name, raw, role string
		parts           []provider.Part
	}{
		{"user", `{"id":"m","type":"user","text":"hello","time":{"created":7}}`, "user", []provider.Part{text}},
		{"system", `{"id":"m","type":"system","text":"hello","time":{"created":7}}`, "system", []provider.Part{text}},
		{"synthetic", `{"id":"m","type":"synthetic","text":"hello","time":{"created":7}}`, "system", []provider.Part{text}},
		{"assistant", `{"id":"m","type":"assistant","content":[
			{"type":"text","text":"hello"},{"type":"reasoning","text":"hmm"},{"type":"audio","text":"x"}],"time":{"created":7}}`,
			"assistant", []provider.Part{text, {Type: "reasoning", Text: "hmm"}, {Type: "other"}}},
		{"shell", `{"id":"m","type":"shell","command":"ls","output":{"output":"secret"},"time":{"created":7}}`, "other", []provider.Part{}},
		{"skill", `{"id":"m","type":"skill","time":{"created":7}}`, "other", []provider.Part{}},
		{"compaction", `{"id":"m","type":"compaction","time":{"created":7}}`, "other", []provider.Part{}},
		{"idle", `{"id":"m","type":"idle","outcome":"succeeded","time":{"created":7}}`, "other", []provider.Part{}},
		{"agent-switched", `{"id":"m","type":"agent-switched","time":{"created":7}}`, "other", []provider.Part{}},
		{"model-switched", `{"id":"m","type":"model-switched","time":{"created":7}}`, "other", []provider.Part{}},
		{"location-switched", `{"id":"m","type":"location-switched","time":{"created":7}}`, "other", []provider.Part{}},
		{"unknown", `{"id":"m","type":"brand-new","text":"leak","time":{"created":7}}`, "other", []provider.Part{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b, _ := historyServer(t, []string{c.raw})
			got, err := b.messages(bg, "ses_1", 10)
			if err != nil || len(got) != 1 {
				t.Fatalf("got %+v %v", got, err)
			}
			want := provider.Message{ID: "m", Role: c.role, Time: 7, Parts: c.parts}
			if !reflect.DeepEqual(got[0], want) {
				t.Errorf("got  %+v\nwant %+v", got[0], want)
			}
		})
	}
}

func TestV2MessagesToolPart(t *testing.T) {
	tool := func(state string) string {
		return `{"id":"m","type":"assistant","time":{"created":1},"content":[{"type":"tool","id":"c1","name":"bash","state":` + state + `,"time":{"created":1}}]}`
	}
	cases := []struct {
		name, state string
		want        provider.ToolCall
	}{
		{"completed joins text contents",
			`{"status":"completed","input":{"command":"ls"},"content":[{"type":"text","text":"a"},{"type":"file","uri":"file:///x","mime":"text/plain"},{"type":"text","text":"b"}]}`,
			provider.ToolCall{Name: "bash", Status: "completed", Input: `{"command":"ls"}`, Output: "a\nb"}},
		{"error reports the error message",
			`{"status":"error","input":{"command":"ls"},"error":{"type":"ToolError","message":"boom"},"content":[{"type":"text","text":"ignored"}]}`,
			provider.ToolCall{Name: "bash", Status: "error", Input: `{"command":"ls"}`, Output: "boom"}},
		{"running has no output",
			`{"status":"running","input":{"command":"ls"},"metadata":{}}`,
			provider.ToolCall{Name: "bash", Status: "running", Input: `{"command":"ls"}`}},
		{"streaming input is partial text",
			`{"status":"streaming","input":"{\"comm"}`,
			provider.ToolCall{Name: "bash", Status: "streaming", Input: `"{\"comm"`}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b, _ := historyServer(t, []string{tool(c.state)})
			got, err := b.messages(bg, "ses_1", 10)
			if err != nil || len(got) != 1 || len(got[0].Parts) != 1 {
				t.Fatalf("got %+v %v", got, err)
			}
			want := provider.Part{Type: "tool", Tool: &c.want}
			if !reflect.DeepEqual(got[0].Parts[0], want) {
				t.Errorf("got  %+v %+v\nwant %+v %+v", got[0].Parts[0], got[0].Parts[0].Tool, want, c.want)
			}
		})
	}
}

// File attachments and file contents never reach a Message: no URI, base64 or metadata.
func TestV2MessagesNeverCarryFiles(t *testing.T) {
	b, _ := historyServer(t, []string{
		`{"id":"u","type":"user","text":"see","time":{"created":1},
		  "files":[{"data":"UExBTlRFRC1CQVNFNjQ=","mime":"text/plain","name":"PLANTED-NAME"}],
		  "agents":[{"name":"PLANTED-AGENT"}],"skills":[{"id":"PLANTED-SKILL"}],"metadata":{"k":"PLANTED-META"}}`,
		`{"id":"a","type":"assistant","time":{"created":2},"content":[{"type":"tool","id":"c","name":"read",
		  "state":{"status":"completed","input":{},"content":[{"type":"file","uri":"file:///PLANTED-URI","mime":"x","name":"PLANTED-NAME"}],
		  "metadata":{"k":"PLANTED-META"}},"time":{"created":2}}],"providerState":{"k":"PLANTED-STATE"}}`,
	})
	got, err := b.messages(bg, "ses_1", 10)
	if err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(got)
	if s := string(out); strings.Contains(s, "PLANTED") || strings.Contains(s, "file:") || strings.Contains(s, "UExBTlRFR") {
		t.Fatalf("a file detail leaked: %s", s)
	}
	if len(got) != 2 || got[1].Parts[0].Tool == nil || got[1].Parts[0].Tool.Output != "" {
		t.Errorf("tool with only a file content = %+v", got)
	}
}

func TestV2MessagesSessionNotFound(t *testing.T) {
	stub := ocstub.NewV2("")
	defer stub.Close()
	_, err := v2{newClient(stub.URL(), "")}.messages(bg, "ses_unknown", 10)
	if !errors.Is(err, provider.ErrSessionNotFound) {
		t.Fatalf("err = %v, want ErrSessionNotFound", err)
	}
	if !strings.Contains(err.Error(), "404") || !strings.Contains(err.Error(), "SessionNotFoundError") {
		t.Errorf("err text %q lost the status and tag", err)
	}
	if !sessionGone(err) {
		t.Errorf("sessionGone(%v) = false: the typed error must stay in the chain", err)
	}

	loc, _ := v2Canned(t, 404, `{"_tag":"LocationNotFoundError","message":"no such directory"}`)
	_, err = loc.messages(bg, "ses_1", 10)
	if err == nil || errors.Is(err, provider.ErrSessionNotFound) {
		t.Errorf("LocationNotFoundError = %v, want a plain error", err)
	}
	srv, _ := v2Canned(t, 500, `{"message":"PLANTED"}`)
	if _, err = srv.messages(bg, "ses_1", 10); err == nil || errors.Is(err, provider.ErrSessionNotFound) || strings.Contains(err.Error(), "PLANTED") {
		t.Errorf("500 = %v, want a plain error without the body", err)
	}
}

// pagedServer answers each message request with page(n) (n counts from 0): the data items
// and the cursor.next to send ("" = none). It records every request URI.
func pagedServer(t *testing.T, page func(n int) (items []string, next string)) (v2, *[]string) {
	t.Helper()
	var mu sync.Mutex
	var uris []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		n := len(uris)
		uris = append(uris, r.URL.RequestURI())
		mu.Unlock()
		items, next := page(n)
		cur := `{}`
		if next != "" {
			cur = fmt.Sprintf(`{"next":%q}`, next)
		}
		fmt.Fprintf(w, `{"data":[%s],"cursor":%s}`, strings.Join(items, ","), cur)
	}))
	t.Cleanup(srv.Close)
	return v2{newClient(srv.URL, "")}, &uris
}

// fullPage is count user messages numbered downward from top (newest first, as the server sends them).
func fullPage(top, count int) []string {
	out := make([]string, 0, count)
	for i := 0; i < count; i++ {
		out = append(out, userMsg(top-i))
	}
	return out
}

func msgIDs(ms []provider.Message) []string {
	ids := make([]string, len(ms))
	for i, m := range ms {
		ids[i] = m.ID
	}
	return ids
}

// Past the 200-message cap the newest limit messages come from cursor pages, joined oldest first.
func TestV2MessagesPagingLimit201(t *testing.T) {
	stub := ocstub.NewV2("")
	t.Cleanup(stub.Close)
	stub.SeedMessages("ses_1", 450)
	target, _ := url.Parse(stub.URL())
	proxy := httputil.NewSingleHostReverseProxy(target)
	var mu sync.Mutex
	var uris []string
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		uris = append(uris, r.URL.RequestURI())
		mu.Unlock()
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(front.Close)
	got, err := v2{newClient(front.URL, "")}.messages(bg, "ses_1", 201)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 201 || got[0].ID != "msg_250" || got[200].ID != "msg_450" || got[1].ID != "msg_251" {
		t.Fatalf("got %d messages %v..%v, want msg_250..msg_450 oldest first", len(got), got[0].ID, got[len(got)-1].ID)
	}
	want := []string{"/api/session/ses_1/message?limit=200&order=desc", "/api/session/ses_1/message?limit=1&cursor=cur_200"}
	if !reflect.DeepEqual(uris, want) {
		t.Errorf("requests = %v, want %v (second: cursor, no order)", uris, want)
	}
}

func TestV2MessagesPagingNoCursorOneRequest(t *testing.T) {
	b, uris := pagedServer(t, func(int) ([]string, string) { return fullPage(3, 3), "" })
	got, err := b.messages(bg, "ses_1", 450)
	if err != nil || len(got) != 3 || len(*uris) != 1 {
		t.Errorf("got %d messages, %d requests, err %v; want 3 messages from one request", len(got), len(*uris), err)
	}
}

func TestV2MessagesPagingEmptyPageWithCursorStops(t *testing.T) {
	b, uris := pagedServer(t, func(n int) ([]string, string) {
		if n == 0 {
			return fullPage(300, 200), "c1"
		}
		return []string{}, fmt.Sprintf("c%d", n+1) // an empty page that still hands out a fresh cursor
	})
	got, err := b.messages(bg, "ses_1", 450)
	if err != nil || len(got) != 200 || len(*uris) != 2 {
		t.Errorf("got %d messages, %d requests, err %v; want 200 messages and a stop on the empty page", len(got), len(*uris), err)
	}
}

func TestV2MessagesPagingRepeatedCursorStops(t *testing.T) {
	b, uris := pagedServer(t, func(n int) ([]string, string) { return fullPage(1000-n*200, 200), "same" })
	got, err := b.messages(bg, "ses_1", 600)
	if err != nil || len(*uris) != 2 || len(got) != 400 {
		t.Errorf("got %d messages, %d requests, err %v; want a stop when the cursor repeats (2 requests, 400 messages)", len(got), len(*uris), err)
	}
}

func TestV2MessagesPagingEmptyCursorStops(t *testing.T) {
	b, uris := pagedServer(t, func(int) ([]string, string) { return fullPage(200, 200), "" })
	got, err := b.messages(bg, "ses_1", 450)
	if err != nil || len(*uris) != 1 || len(got) != 200 {
		t.Errorf("got %d messages, %d requests, err %v; want a stop without cursor.next", len(got), len(*uris), err)
	}
}

// A server that always hands out a fresh cursor and full pages is bounded by ceil(limit/200).
func TestV2MessagesPagingHardCapCeilLimit200(t *testing.T) {
	for _, c := range []struct{ limit, requests int }{{201, 2}, {200, 1}, {450, 3}, {1000, 5}} {
		b, uris := pagedServer(t, func(n int) ([]string, string) {
			return fullPage(100000-n*200, 200), fmt.Sprintf("fresh%d", n)
		})
		if _, err := b.messages(bg, "ses_1", c.limit); err != nil {
			t.Fatal(err)
		}
		if len(*uris) != c.requests {
			t.Errorf("limit %d: %d requests, want %d", c.limit, len(*uris), c.requests)
		}
	}
}

func TestV2MessagesPagingNoRequestOver200(t *testing.T) {
	b, uris := pagedServer(t, func(n int) ([]string, string) { return fullPage(100000-n*200, 200), fmt.Sprintf("fresh%d", n) })
	got, err := b.messages(bg, "ses_1", 450)
	if err != nil || len(got) != 450 {
		t.Fatalf("got %d messages, err %v", len(got), err)
	}
	var limits []string
	for _, u := range *uris {
		parsed, _ := url.Parse(u)
		limits = append(limits, parsed.Query().Get("limit"))
	}
	if want := []string{"200", "200", "50"}; !reflect.DeepEqual(limits, want) {
		t.Errorf("limits = %v, want %v: none above the 200 cap, the last asks only the remainder", limits, want)
	}
}

// A session that disappears between pages is still ErrSessionNotFound.
func TestV2MessagesPagingSecondPageNotFound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("cursor") != "" {
			w.WriteHeader(404)
			fmt.Fprint(w, `{"_tag":"SessionNotFoundError","message":"gone"}`)
			return
		}
		fmt.Fprintf(w, `{"data":[%s],"cursor":{"next":"c1"}}`, strings.Join(fullPage(300, 200), ","))
	}))
	t.Cleanup(srv.Close)
	if _, err := (v2{newClient(srv.URL, "")}).messages(bg, "ses_1", 300); !errors.Is(err, provider.ErrSessionNotFound) {
		t.Errorf("err = %v, want ErrSessionNotFound", err)
	}
}

// Short pages with fresh cursors cannot stretch the loop beyond ceil(limit/200) requests.
func TestV2MessagesPagingHardCapShortPages(t *testing.T) {
	b, uris := pagedServer(t, func(n int) ([]string, string) { return fullPage(1000-n, 1), fmt.Sprintf("fresh%d", n) })
	got, err := b.messages(bg, "ses_1", 450)
	if err != nil || len(*uris) != 3 || len(got) != 3 {
		t.Errorf("got %d messages, %d requests, err %v; want 3 requests of 1 message", len(got), len(*uris), err)
	}
}

// At an exact multiple of 200 the bound is limit/200 requests, not one more.
func TestV2MessagesPagingHardCapExactMultiple(t *testing.T) {
	b, uris := pagedServer(t, func(n int) ([]string, string) { return fullPage(1000-n, 1), fmt.Sprintf("fresh%d", n) })
	got, err := b.messages(bg, "ses_1", 400)
	if err != nil || len(*uris) != 2 || len(got) != 2 {
		t.Errorf("got %d messages, %d requests, err %v; want 2 requests of 1 message", len(got), len(*uris), err)
	}
}

// Enough messages end the loop even when the server still offers a cursor.
func TestV2MessagesPagingEnoughStops(t *testing.T) {
	b, uris := pagedServer(t, func(n int) ([]string, string) { return fullPage(1000, 450), fmt.Sprintf("fresh%d", n) })
	got, err := b.messages(bg, "ses_1", 450)
	if err != nil || len(*uris) != 1 || len(got) != 450 {
		t.Errorf("got %d messages, %d requests, err %v; want 450 messages from one request", len(got), len(*uris), err)
	}
}
