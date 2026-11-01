package shell

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	"tsukuru/node/nodeapp"
)

type nopCloser struct{ io.Writer }

func (nopCloser) Close() error { return nil }

// DS-2 with the tray and toasts running: the pairing code, and approval ids built
// from it, cross a whole run — ready, an approvals toast, hide to the tray with
// its notice, a toast click, a relaunch, Open and Quit — and the code reaches
// exactly one place: the first navigation's fragment.
func TestTrayAndToastsRunLeaksNoCode(t *testing.T) {
	r := newTrayRig(t, 0)
	var file bytes.Buffer
	r.s.OpenLog = func() (io.WriteCloser, error) { return nopCloser{&file}, nil }
	r.s.Run = func(ctx context.Context, o nodeapp.Options) int {
		o.OnReady("http://127.0.0.1:7878", secretCode)
		_, _ = io.WriteString(o.Stderr, "tsukuru: listening\n")
		o.OnApprovalAsked("session-"+secretCode, "perm-"+secretCode)
		r.runCtx <- ctx
		<-ctx.Done()
		<-r.release
		return 0
	}

	r.start(t)
	approvals := r.waitToast(t)
	if !r.s.OnClose() {
		t.Fatal("close in tray mode must be vetoed and hide the window")
	}
	notice := r.waitToast(t)
	r.waitMark(t)
	r.s.OnToastClick()
	r.s.OnSecondInstance()
	r.menu.OnOpen()
	r.finish(t)
	r.noLockViolation(t)

	if approvals.ID != ApprovalsToastID || notice.ID != NoticeToastID {
		t.Fatalf("toasts = %+v then %+v", approvals, notice)
	}
	quiet := map[string]string{
		"approvals toast":  approvals.ID + approvals.Title + approvals.Body,
		"first-hide toast": notice.ID + notice.Title + notice.Body,
		"shell log":        r.logText(),
		"log file":         file.String(),
		"tray menu":        r.menu.Tooltip + strings.Join(r.menu.Items, "|"),
	}
	for where, text := range quiet {
		if strings.Contains(text, secretCode) {
			t.Errorf("the %s carries the code: %q", where, text)
		}
	}
	var withCode []string
	for _, c := range r.w.log() {
		if strings.Contains(c, secretCode) {
			withCode = append(withCode, c)
		}
	}
	want := "url:http://127.0.0.1:7878/#code=" + secretCode
	if len(withCode) != 1 || withCode[0] != want {
		t.Errorf("window calls with the code = %q, want only %q", withCode, want)
	}
	if !strings.Contains(calls(r.w), "url:http://127.0.0.1:7878/#/approvals") {
		t.Errorf("the toast click never reached the approvals route: %s", calls(r.w))
	}
}
