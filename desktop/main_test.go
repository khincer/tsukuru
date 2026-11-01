//go:build windows

package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/services/notifications"

	"tsukuru/desktop/internal/shell"
	"tsukuru/node/nodeapp"
)

type recWindow struct {
	mu    sync.Mutex
	calls []string
}

func (w *recWindow) rec(s string)      { w.mu.Lock(); w.calls = append(w.calls, s); w.mu.Unlock() }
func (w *recWindow) SetURL(u string)   { w.rec("url") }
func (w *recWindow) Show()             { w.rec("show") }
func (w *recWindow) Focus()            { w.rec("focus") }
func (w *recWindow) Restore()          { w.rec("restore") }
func (w *recWindow) SetTitle(t string) { w.rec("title") }
func (w *recWindow) Hide()             { w.rec("hide") }
func (w *recWindow) Visible() bool     { return true }
func (w *recWindow) Focused() bool     { return true }
func (w *recWindow) Minimised() bool   { return false }
func (w *recWindow) log() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return strings.Join(w.calls, "|")
}

// NC-1.S4 / A5 / A-S2: Wails is only a window host. The app options carry no
// services (no JS binding), no asset handler, and a middleware that refuses
// every request the asset server could otherwise answer.
func TestWailsAppOptionsExposeNoServicesNoAssetsNoBinding(t *testing.T) {
	o := appOptions(shell.New())
	if len(o.Services) != 0 {
		t.Errorf("Services = %d, want none", len(o.Services))
	}
	if o.Assets.Handler != nil {
		t.Error("Assets.Handler must be nil: Wails serves no content")
	}
	if o.Assets.Middleware == nil {
		t.Fatal("Assets.Middleware must be the deny-all layer")
	}
	next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("next reached") })
	for _, target := range []string{"/", "/wails/runtime?object=2&method=2"} {
		rec := httptest.NewRecorder()
		o.Assets.Middleware(next).ServeHTTP(rec, httptest.NewRequest("POST", "http://wails.localhost"+target, nil))
		if rec.Code != http.StatusForbidden {
			t.Errorf("middleware %s = %d, want 403", target, rec.Code)
		}
	}
	if o.Logger == nil {
		t.Error("Logger must be set so Wails never falls back to a stderr logger")
	}
}

// DS-3: the options name the single-instance lock, a second launch exits
// quietly, and the callback brings the first window back.
func TestAppOptionsSingleInstanceFocusesTheFirstWindow(t *testing.T) {
	sh := shell.New()
	o := appOptions(sh)
	si := o.SingleInstance
	if si == nil || si.UniqueID != shell.SingleInstanceID || si.ExitCode != 0 {
		t.Fatalf("SingleInstance = %+v, want UniqueID %q and exit 0", si, shell.SingleInstanceID)
	}
	if si.OnSecondInstanceLaunch == nil {
		t.Fatal("OnSecondInstanceLaunch must be set")
	}

	w := &recWindow{}
	started := make(chan struct{})
	release := make(chan struct{})
	sh.Probe = func(string) error { return nil }
	sh.Run = func(ctx context.Context, _ nodeapp.Options) int {
		close(started)
		<-release
		return 0
	}
	done := make(chan int, 1)
	go func() { done <- sh.Serve(context.Background(), w) }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("Run never started")
	}
	// The arguments of the second launch may carry anything: they are ignored.
	si.OnSecondInstanceLaunch(application.SecondInstanceData{Args: []string{"--secret=ZXCV5678"}})
	if got := w.log(); got != "restore|focus" {
		t.Errorf("window calls = %q, want restore|focus", got)
	}
	close(release)
	<-done
}

// wire gives the shell the real log file: %LocalAppData%\Tsukuru\logs\tsukuru.log.
func TestWireOpensTheLogUnderLocalAppData(t *testing.T) {
	base := t.TempDir()
	t.Setenv("LocalAppData", base)
	sh := shell.New()
	wire(sh)
	if sh.OpenLog == nil {
		t.Fatal("wire leaves OpenLog nil: the Node's log is discarded")
	}
	f, err := sh.OpenLog()
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if _, err := os.Stat(filepath.Join(base, "Tsukuru", "logs", "tsukuru.log")); err != nil {
		t.Errorf("no log file under local app data: %v", err)
	}
}

// The window starts hidden with no URL and a neutral title: the one
// navigation (with the pairing fragment) happens from OnReady only.
func TestWindowOptionsStartHiddenWithoutURL(t *testing.T) {
	o := windowOptions()
	if !o.Hidden {
		t.Error("the window must start hidden until the Node is ready")
	}
	if o.URL != "" {
		t.Errorf("URL = %q, want empty (OnReady navigates once)", o.URL)
	}
	if o.Title == "" || strings.Contains(o.Title, "://") {
		t.Errorf("Title = %q, want a plain product title", o.Title)
	}
}

type clickRec struct{ calls []string }

func (c *clickRec) OnToastClick() { c.calls = append(c.calls, "approvals") }
func (c *clickRec) ShowWindow()   { c.calls = append(c.calls, "show") }

// AN-5.S3: only a click on one of our own toasts acts; errors and foreign or
// empty payloads are ignored without a panic.
func TestToastClickIgnoresErrorsAndForeignPayloads(t *testing.T) {
	tests := []struct {
		name   string
		result notifications.NotificationResult
		want   string
	}{
		{"approvals toast", notifications.NotificationResult{Response: notifications.NotificationResponse{ID: shell.ApprovalsToastID}}, "approvals"},
		{"first-hide notice", notifications.NotificationResult{Response: notifications.NotificationResponse{ID: shell.NoticeToastID}}, "show"},
		{"error", notifications.NotificationResult{Error: errors.New("boom"), Response: notifications.NotificationResponse{ID: shell.ApprovalsToastID}}, ""},
		{"empty payload", notifications.NotificationResult{}, ""},
		{"foreign id", notifications.NotificationResult{Response: notifications.NotificationResponse{ID: "someone-else"}}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := &clickRec{}
			toastClickHandler(rec)(tc.result)
			if got := strings.Join(rec.calls, "|"); got != tc.want {
				t.Errorf("calls = %q, want %q", got, tc.want)
			}
		})
	}
}

// AN-6.S4: the notifier adapter sends the closed toast with no activation data.
func TestToastOptionsCarryTheClosedTextAndNoData(t *testing.T) {
	o := toastOptions(shell.Toast{ID: shell.ApprovalsToastID, Title: "Tsukuru", Body: "An agent is waiting for your approval"})
	if o.ID != shell.ApprovalsToastID || o.Title != "Tsukuru" || o.Body == "" {
		t.Errorf("options = %+v", o)
	}
	if o.Data != nil || o.Subtitle != "" || o.CategoryID != "" {
		t.Errorf("a toast must carry no data, subtitle or actions: %+v", o)
	}
}

// fakeToasts stands in for the Wails notification service.
type fakeToasts struct {
	startErr error
	mu       sync.Mutex
	handler  func(notifications.NotificationResult)
	sent     []notifications.NotificationOptions
}

func (f *fakeToasts) ServiceStartup(context.Context, application.ServiceOptions) error {
	return f.startErr
}

func (f *fakeToasts) OnNotificationResponse(cb func(notifications.NotificationResult)) {
	f.mu.Lock()
	f.handler = cb
	f.mu.Unlock()
}

func (f *fakeToasts) SendNotification(o notifications.NotificationOptions) error {
	f.mu.Lock()
	f.sent = append(f.sent, o)
	f.mu.Unlock()
	return nil
}

func (f *fakeToasts) count() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.sent) }

// A notification service that cannot start leaves the shell without toasts: one
// fixed log line, no click handler and nothing sent, and the app keeps going.
func TestToastStartupFailureLeavesTheShellWithoutToasts(t *testing.T) {
	f := &fakeToasts{startErr: errors.New(`COM refused C:\Users\secret`)}
	sh := shell.New()
	var logged []string
	startToasts(f, sh, func(msg string) { logged = append(logged, msg) })

	if got := strings.Join(logged, "|"); got != "notifications unavailable" {
		t.Errorf("logged %q, want only the fixed line", got)
	}
	if f.handler != nil {
		t.Error("a click handler was registered on a service that never started")
	}
	sh.OnApprovalAsked("s1", "p1")
	time.Sleep(80 * time.Millisecond)
	if n := f.count(); n != 0 {
		t.Errorf("%d toasts sent through a service that never started", n)
	}
}

// A started service gets the click handler and becomes the shell's notifier.
func TestToastStartupWiresTheClickHandlerAndTheNotifier(t *testing.T) {
	f := &fakeToasts{}
	sh := shell.New()
	var logged []string
	startToasts(f, sh, func(msg string) { logged = append(logged, msg) })

	if len(logged) != 0 {
		t.Errorf("logged %q on a good start", logged)
	}
	if f.handler == nil {
		t.Fatal("no click handler registered")
	}
	sh.OnApprovalAsked("s1", "p1")
	deadline := time.Now().Add(2 * time.Second)
	for f.count() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if f.count() != 1 {
		t.Fatalf("sent %d toasts, want 1", f.count())
	}
}
