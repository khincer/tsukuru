// Package brand holds the Tsukuru icons the desktop app embeds: a light and a
// dark tray icon (PNG) and the exe icon (ICO). gen.go draws them from the
// design.md palette and the design.md 25 mark: a node, a thread, a cursor.
package brand

import _ "embed"

//go:generate go run gen.go

var (
	//go:embed assets/tray-light.png
	trayLight []byte
	//go:embed assets/tray-dark.png
	trayDark []byte
	//go:embed assets/tsukuru.ico
	exeIcon []byte
)

// TrayLight is the tray icon for the light Windows theme.
func TrayLight() []byte { return trayLight }

// TrayDark is the tray icon for the dark Windows theme.
func TrayDark() []byte { return trayDark }

// ExeIcon is the multi-size ICO that go-winres embeds as the exe icon.
func ExeIcon() []byte { return exeIcon }
