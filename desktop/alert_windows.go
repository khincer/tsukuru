package main

import "golang.org/x/sys/windows"

// alert shows one modal error box. It is the only code that touches the
// Win32 dialog; title and text come from the shell's closed set. MessageBox
// works without WebView2 and outside the Wails event loop.
func alert(title, text string) {
	t, err := windows.UTF16PtrFromString(title)
	if err != nil {
		return
	}
	m, err := windows.UTF16PtrFromString(text)
	if err != nil {
		return
	}
	_, _ = windows.MessageBox(0, m, t, windows.MB_OK|windows.MB_ICONERROR|windows.MB_SETFOREGROUND)
}
