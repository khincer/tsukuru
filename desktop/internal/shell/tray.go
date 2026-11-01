package shell

import (
	"tsukuru/desktop/internal/brand"
)

// The fixed texts of the tray and its notice. Nothing dynamic is ever added to
// them: no count, title, path or code.
const (
	TrayTooltip   = "Tsukuru"
	ToastTitle    = "Tsukuru"
	FirstHideText = "Tsukuru is still running in the tray. Quit it from the tray menu."
	// NoticeToastID names the first-hide notice; the notifier gets no other data.
	NoticeToastID = "tsukuru-notice"
)

// Toast is one notification: closed text only.
type Toast struct {
	ID, Title, Body string
}

// Notifier shows a Toast. Send may block on the OS, so the shell never calls it
// while holding a lock.
type Notifier interface {
	Send(Toast) error
}

// Marker remembers, across runs, that the first-hide notice was shown.
type Marker interface {
	Seen() bool
	Mark() error
}

// TrayMenu is everything the adapter needs to build the tray: fixed tooltip,
// both icons, and a menu of exactly Items, whose handlers are OnOpen and OnQuit.
type TrayMenu struct {
	Tooltip     string
	Light, Dark []byte
	Items       []string
	OnClick     func()
	OnOpen      func()
	OnQuit      func()
}

// InstallTray builds the menu and hands it to create. Only when both icons are
// present and create succeeds does the shell enter tray mode, where closing the
// window hides it. Otherwise it stays in fallback mode: closing stops the Node,
// as before. Call it before Serve.
func (s *Shell) InstallTray(create func(TrayMenu) error) {
	icons := s.icons
	if icons == nil {
		icons = func() ([]byte, []byte) { return brand.TrayLight(), brand.TrayDark() }
	}
	light, dark := icons()
	if len(light) == 0 || len(dark) == 0 {
		return
	}
	m := TrayMenu{
		Tooltip: TrayTooltip,
		Light:   light,
		Dark:    dark,
		Items:   []string{"Open", "Quit"},
		OnClick: s.ShowWindow,
		OnOpen:  s.ShowWindow,
		OnQuit:  s.OnTrayQuit,
	}
	if create(m) != nil {
		return
	}
	s.mu.Lock()
	s.tray = true
	s.mu.Unlock()
}

// SetNotifier installs the notifier the first-hide notice uses. Nil sends nothing.
func (s *Shell) SetNotifier(n Notifier) {
	s.mu.Lock()
	s.notifier = n
	s.mu.Unlock()
}

// ShowWindow brings the window back: Show when it was hidden to the tray, then
// Restore and Focus. It runs on tray click, the Open item and a relaunch.
func (s *Shell) ShowWindow() {
	s.mu.Lock()
	win, wasHidden := s.win, s.hidden
	s.hidden = false
	s.mu.Unlock()
	if win == nil {
		return
	}
	if wasHidden {
		win.Show()
	}
	win.Restore()
	win.Focus()
}

// OnTrayQuit is the tray's Quit item. It starts the drain, or leaves at once
// when no Node was ever started. A second Quit, or one during or after the
// drain, is ignored.
func (s *Shell) OnTrayQuit() {
	s.mu.Lock()
	if s.closing || s.done {
		s.mu.Unlock()
		return
	}
	if s.cancel == nil {
		s.closing = true
		s.mu.Unlock()
		if s.Quit != nil {
			s.Quit(0)
		}
		return
	}
	s.mu.Unlock()
	s.beginDrain()
}

// hideToTray hides the window and, the first time ever, tells the user where
// the app went. It is the tray-mode half of OnClose.
func (s *Shell) hideToTray() {
	s.mu.Lock()
	win := s.win
	s.hidden = true
	notice := !s.noticed && s.notifier != nil
	if notice {
		s.noticed = true // before the send: never a second notice in this run
	}
	n := s.notifier
	s.mu.Unlock()
	win.Hide()
	if notice {
		go s.firstHide(n)
	}
}

// firstHide sends the notice unless an earlier run already did. A failed send
// still counts (A5) and is logged with a fixed message, never the payload.
func (s *Shell) firstHide(n Notifier) {
	m := s.Marker
	if m != nil && m.Seen() {
		return
	}
	if n.Send(Toast{ID: NoticeToastID, Title: ToastTitle, Body: FirstHideText}) != nil {
		s.logf("first-hide notice failed")
	}
	if m != nil && m.Mark() != nil {
		s.logf("first-hide marker not written")
	}
}

func (s *Shell) logf(msg string) {
	if s.Log != nil {
		s.Log(msg)
	}
}
