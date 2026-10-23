package opencode

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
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
