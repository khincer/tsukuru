//go:build windows

// Command tsukuru-desktop is the Tsukuru desktop app: a Wails window around the
// embedded Node. Every decision lives in internal/shell, which tests drive with
// fakes; this file only wires the shell to Wails.
//
// Wails is a window host here and nothing more: no registered services (the
// notification service is started by hand, never bound), no asset handler (the
// deny-all middleware refuses what Wails' own asset server would answer), no
// JavaScript bindings. Build it with -tags production so Wails logs nothing.
package main

import (
	"context"
	"io"
	"log/slog"
	"os"
	"sync/atomic"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
	"github.com/wailsapp/wails/v3/pkg/services/notifications"

	"tsukuru/desktop/internal/appdata"
	"tsukuru/desktop/internal/logfile"
	"tsukuru/desktop/internal/shell"
)

const (
	appName     = "Tsukuru"
	windowTitle = "Tsukuru"
	windowName  = "main"
)

// appOptions builds the Wails application options for sh. It is a pure
// function so a test can inspect what the app exposes.
func appOptions(sh *shell.Shell) application.Options {
	return application.Options{
		Name:   appName,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Assets: application.AssetOptions{Middleware: shell.DenyAll},
		SingleInstance: &application.SingleInstanceOptions{
			UniqueID: shell.SingleInstanceID,
			ExitCode: 0,
			// The second launch's arguments are ignored: they may carry anything.
			OnSecondInstanceLaunch: func(application.SecondInstanceData) { sh.OnSecondInstance() },
		},
	}
}

// windowOptions describes the main window: hidden and empty until the Node is
// ready, then the shell navigates once and shows it.
func windowOptions() application.WebviewWindowOptions {
	return application.WebviewWindowOptions{
		Name:   windowName,
		Title:  windowTitle,
		Width:  1200,
		Height: 800,
		Hidden: true,
	}
}

// window adapts a Wails window to shell.Window.
type window struct{ w *application.WebviewWindow }

func (a window) SetURL(target string) { a.w.SetURL(target) }
func (a window) Show()                { a.w.Show() }
func (a window) Focus()               { a.w.Focus() }
func (a window) Restore()             { a.w.Restore() }
func (a window) SetTitle(t string)    { a.w.SetTitle(t) }
func (a window) Hide()                { a.w.Hide() }
func (a window) Visible() bool        { return a.w.IsVisible() }
func (a window) Focused() bool        { return a.w.IsFocused() }
func (a window) Minimised() bool      { return a.w.IsMinimised() }

// wire connects the real dialog, the real WebView2 detection and the real log
// file to the shell. The headless core never shows a dialog or writes a file on
// its own. The log opens in Serve, so a refused second launch never touches it.
func wire(sh *shell.Shell) {
	sh.Alert = alert
	sh.WebView2 = webview2Installed
	sh.OpenLog = logfile.OpenDefault
	sh.Log = logLine
	if m, err := appdata.NewMarker("first-hide"); err == nil {
		sh.Marker = m
	}
}

// toastTarget is what a toast click can reach: the shell.
type toastTarget interface {
	OnToastClick()
	ShowWindow()
}

// toastClickHandler turns a Windows toast activation into a shell call. Only a
// click on one of our own toasts acts: an error, an empty payload or a foreign
// id is ignored (AN-5.S3). The approvals toast opens the approvals route; the
// first-hide notice only brings the window back.
func toastClickHandler(t toastTarget) func(notifications.NotificationResult) {
	return func(r notifications.NotificationResult) {
		if r.Error != nil {
			return
		}
		switch r.Response.ID {
		case shell.ApprovalsToastID:
			t.OnToastClick()
		case shell.NoticeToastID:
			t.ShowWindow()
		}
	}
}

// toastOptions maps a shell toast to Wails options: closed text, no data, no
// subtitle and no actions.
func toastOptions(t shell.Toast) notifications.NotificationOptions {
	return notifications.NotificationOptions{ID: t.ID, Title: t.Title, Body: t.Body}
}

// toastService is the part of the Wails notification service the app uses.
type toastService interface {
	ServiceStartup(ctx context.Context, options application.ServiceOptions) error
	OnNotificationResponse(callback func(notifications.NotificationResult))
	SendNotification(options notifications.NotificationOptions) error
}

// notifier adapts the Wails notification service to shell.Notifier.
type notifier struct {
	svc toastService
}

func (n notifier) Send(t shell.Toast) error { return n.svc.SendNotification(toastOptions(t)) }

// startToasts starts svc by hand (never registered in Options.Services: nothing
// is bound). A failed start logs one fixed line and leaves the shell without a
// notifier and without toasts; the app runs on.
func startToasts(svc toastService, sh *shell.Shell, log func(string)) {
	if err := svc.ServiceStartup(context.Background(), application.ServiceOptions{}); err != nil {
		log("notifications unavailable")
		return
	}
	svc.OnNotificationResponse(toastClickHandler(sh))
	sh.SetNotifier(notifier{svc})
}

// createTray builds the Windows tray from the shell's menu. It runs before
// app.Run, so Wails creates the tray on the first run and picks the icon for
// the current theme. Wails reports no failure here (see the design, DT-3).
func createTray(app *application.App, m shell.TrayMenu) error {
	menu := application.NewMenu()
	for _, label := range m.Items {
		switch label {
		case "Open":
			menu.Add(label).OnClick(func(*application.Context) { m.OnOpen() })
		case "Quit":
			menu.Add(label).OnClick(func(*application.Context) { m.OnQuit() })
		}
	}
	tray := app.SystemTray.New().SetIcon(m.Light).SetDarkModeIcon(m.Dark).SetMenu(menu).OnClick(m.OnClick)
	tray.SetTooltip(m.Tooltip)
	return nil
}

// logLine appends one fixed, payload-free line to the desktop log file.
func logLine(msg string) {
	f, err := logfile.OpenDefault()
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = io.WriteString(f, "desktop: "+msg+"\n")
}

func main() {
	sh := shell.New()
	wire(sh)
	// No WebView2 runtime: say so and leave before Wails or the Node start.
	if exit, ok := sh.Preflight(); !ok {
		os.Exit(exit)
	}
	// A second launch exits inside application.New, before the Node starts.
	app := application.New(appOptions(sh))
	win := app.Window.NewWithOptions(windowOptions())
	sh.InstallTray(func(m shell.TrayMenu) error { return createTray(app, m) })

	toasts := notifications.New()
	startToasts(toasts, sh, logLine)

	var exit atomic.Int32
	sh.Quit = func(code int) {
		exit.Store(int32(code))
		app.Quit()
	}
	win.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) {
		if sh.OnClose() {
			e.Cancel()
		}
	})
	app.Event.OnApplicationEvent(events.Common.ApplicationStarted, func(*application.ApplicationEvent) {
		go sh.Serve(context.Background(), window{win})
	})

	err := app.Run()
	_ = toasts.ServiceShutdown()
	if err != nil {
		os.Exit(1)
	}
	os.Exit(int(exit.Load()))
}
