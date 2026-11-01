//go:build windows

// Command tsukuru-desktop is the Tsukuru desktop app: a Wails window around the
// embedded Node. Every decision lives in internal/shell, which tests drive with
// fakes; this file only wires the shell to Wails.
//
// Wails is a window host here and nothing more: no services, no asset handler
// (the deny-all middleware refuses what Wails' own asset server would answer),
// no JavaScript bindings. Build it with -tags production so Wails logs nothing.
package main

import (
	"context"
	"io"
	"log/slog"
	"os"
	"sync/atomic"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"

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

	if err := app.Run(); err != nil {
		os.Exit(1)
	}
	os.Exit(int(exit.Load()))
}
