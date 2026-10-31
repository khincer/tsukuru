package main

import (
	"strings"

	"golang.org/x/sys/windows/registry"
)

// The WebView2 runtime registers its version as the "pv" value under its
// EdgeUpdate client key, per machine (64-bit and 32-bit view) or per user.
// This is the detection Microsoft documents. Wails' own loader is internal and
// exports no presence check (A-WV2), and reading three keys needs no new module.
const runtimeClientKey = `Microsoft\EdgeUpdate\Clients\{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}`

var webview2Keys = []struct {
	root registry.Key
	path string
}{
	{registry.LOCAL_MACHINE, `SOFTWARE\WOW6432Node\` + runtimeClientKey},
	{registry.LOCAL_MACHINE, `SOFTWARE\` + runtimeClientKey},
	{registry.CURRENT_USER, `Software\` + runtimeClientKey},
}

// pvReader returns the "pv" value at root\path, or "" when it cannot be read.
type pvReader func(root registry.Key, path string) string

// runtimeInstalled reports whether any client key holds a real version.
func runtimeInstalled(read pvReader) bool {
	for _, k := range webview2Keys {
		if pv := strings.TrimSpace(read(k.root, k.path)); pv != "" && pv != "0.0.0.0" {
			return true
		}
	}
	return false
}

// readPV is the real registry reader: read-only, and any failure is "".
func readPV(root registry.Key, path string) string {
	key, err := registry.OpenKey(root, path, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer key.Close()
	pv, _, err := key.GetStringValue("pv")
	if err != nil {
		return ""
	}
	return pv
}

func webview2Installed() bool { return runtimeInstalled(readPV) }
