package push

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func ids(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("id-%d", i)
	}
	return out
}

// okReceipts answers every requested id with an ok receipt.
func okReceipts(_ int, body []byte, w http.ResponseWriter) {
	var req struct {
		IDs []string `json:"ids"`
	}
	_ = json.Unmarshal(body, &req)
	data := map[string]any{}
	for _, id := range req.IDs {
		data[id] = map[string]any{"status": "ok"}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
}

func TestReceiptsChunksAtMost1000(t *testing.T) {
	f := newFakeExpo(t, okReceipts)
	got, err := newClient(f, &sleeper{}, nil).Receipts(context.Background(), ids(2500))
	if err != nil {
		t.Fatal(err)
	}
	if f.calls() != 3 || len(got) != 2500 {
		t.Fatalf("calls=%d receipts=%d", f.calls(), len(got))
	}
	for i, b := range f.bodies {
		var req struct {
			IDs []string `json:"ids"`
		}
		_ = json.Unmarshal(b, &req)
		if len(req.IDs) > 1000 {
			t.Fatalf("request %d carries %d ids", i, len(req.IDs))
		}
	}
	if f.paths[0] != "/--/api/v2/push/getReceipts" {
		t.Fatalf("path = %q", f.paths[0])
	}
}

func TestReceiptsEmptyMakesNoRequest(t *testing.T) {
	f := newFakeExpo(t, okReceipts)
	got, err := newClient(f, &sleeper{}, nil).Receipts(context.Background(), nil)
	if err != nil || len(got) != 0 || f.calls() != 0 {
		t.Fatalf("got=%v err=%v calls=%d", got, err, f.calls())
	}
}

func TestReceiptsReportsDeviceNotRegistered(t *testing.T) {
	f := newFakeExpo(t, func(_ int, _ []byte, w http.ResponseWriter) {
		_, _ = io.WriteString(w, `{"data":{"a":{"status":"ok"},"b":{"status":"error","message":"echo `+sentinel+`","details":{"error":"DeviceNotRegistered"}},"c":{"status":"error","details":{"error":"Weird `+sentinel+`"}}}}`)
	})
	got, err := newClient(f, &sleeper{}, nil).Receipts(context.Background(), []string{"a", "b", "c", "missing"})
	if err != nil {
		t.Fatal(err)
	}
	if got["a"].DeviceNotRegistered() || !got["b"].DeviceNotRegistered() {
		t.Fatalf("receipts = %+v", got)
	}
	if got["c"].Status != "error" || got["c"].Error != errUnknown {
		t.Fatalf("unknown error must fold, got %+v", got["c"])
	}
	if _, ok := got["missing"]; ok {
		t.Fatal("ids Expo did not answer must be absent")
	}
	if strings.Contains(fmt.Sprintf("%+v", got), "SENTINEL") {
		t.Fatal("receipt kept Expo text")
	}
}

func TestReceiptsNeverLeakBodyInLogsOrErrors(t *testing.T) {
	for name, code := range map[string]int{"500": 500, "400": 400, "200 garbage": 200} {
		t.Run(name, func(t *testing.T) {
			f := newFakeExpo(t, func(_ int, _ []byte, w http.ResponseWriter) {
				w.WriteHeader(code)
				_, _ = io.WriteString(w, "garbage "+sentinel)
			})
			lg, buf := logCapture()
			c := newClient(f, &sleeper{}, lg)
			c.AccessToken = "ACCESS-SENTINEL"
			_, err := c.Receipts(context.Background(), []string{"a"})
			if err == nil {
				t.Fatal("want error")
			}
			all := buf.String() + err.Error()
			for _, secret := range []string{"SENTINEL", "ExponentPushToken", "garbage"} {
				if strings.Contains(all, secret) {
					t.Fatalf("%q leaked in %q", secret, all)
				}
			}
		})
	}
}

func TestReceiptsRetriesAndKeepsEarlierChunks(t *testing.T) {
	f := newFakeExpo(t, func(call int, body []byte, w http.ResponseWriter) {
		if call == 1 {
			w.WriteHeader(429)
			return
		}
		okReceipts(call, body, w)
	})
	s := &sleeper{}
	got, err := newClient(f, s, nil).Receipts(context.Background(), ids(1500))
	if err != nil || len(got) != 1500 || len(s.got) != 1 {
		t.Fatalf("err=%v got=%d sleeps=%v", err, len(got), s.got)
	}
}

func TestReceiptsFailedChunkKeepsOthers(t *testing.T) {
	f := newFakeExpo(t, func(call int, body []byte, w http.ResponseWriter) {
		if call == 1 {
			w.WriteHeader(400)
			return
		}
		okReceipts(call, body, w)
	})
	got, err := newClient(f, &sleeper{}, nil).Receipts(context.Background(), ids(1500))
	if err == nil || len(got) != 500 {
		t.Fatalf("err=%v got=%d, want the 500 ids of the good chunk", err, len(got))
	}
}
