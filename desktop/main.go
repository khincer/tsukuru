//go:build windows

// Command tsukuru-desktop is the Tsukuru desktop app. U2a ships only the
// module scaffold: the window adapter that drives internal/shell with Wails
// arrives in the next unit, and this blank import keeps the pinned Wails
// version in go.mod until then.
package main

import (
	_ "github.com/wailsapp/wails/v3/pkg/application"

	"tsukuru/desktop/internal/shell"
)

func main() { _ = shell.New() }
