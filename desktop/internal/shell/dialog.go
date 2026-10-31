package shell

// Process exit codes the shell adds to the Node's own 0..3.
const (
	ExitPortBusy   = 4
	ExitNoWebView2 = 5
)

// The closed set of dialog texts. A dialog never carries an error, a path, a
// URL, a code or any other runtime value: only one of these constants.
const (
	dialogTitle  = "Tsukuru"
	textPort     = "Port 7878 is in use. Another Tsukuru may be running; close it and start Tsukuru again."
	textLease    = "Another Tsukuru Node is using this database. Close it and start Tsukuru again."
	textWebView2 = "Tsukuru needs the Microsoft Edge WebView2 Runtime, which was not found. Install it and start Tsukuru again."
	textConfig   = "Tsukuru refused its configuration. Check the TSUKURU_ environment variables."
	textError    = "Tsukuru stopped because of an error."
)

// dialogFor maps an exit code to the one dialog it deserves. It takes no error
// and no string on purpose, so nothing can be interpolated. A user-initiated
// close (closing) and a clean exit show nothing; any unknown failure code gets
// the generic text.
func dialogFor(code int, closing bool) (title, text string, show bool) {
	if closing || code == 0 {
		return "", "", false
	}
	switch code {
	case ExitPortBusy:
		text = textPort
	case 3:
		text = textLease
	case ExitNoWebView2:
		text = textWebView2
	case 2:
		text = textConfig
	default:
		text = textError
	}
	return dialogTitle, text, true
}

// alertFor shows the dialog for an exit code, if it deserves one.
func (s *Shell) alertFor(code int, closing bool) {
	if title, text, show := dialogFor(code, closing); show && s.Alert != nil {
		s.Alert(title, text)
	}
}

// Preflight checks what the window needs before anything starts. A missing
// WebView2 runtime shows its dialog and reports the exit to use; the caller
// must then start neither Wails nor the Node. An unwired detector counts as missing.
func (s *Shell) Preflight() (exit int, ok bool) {
	if s.WebView2 != nil && s.WebView2() {
		return 0, true
	}
	s.alertFor(ExitNoWebView2, false)
	return ExitNoWebView2, false
}
