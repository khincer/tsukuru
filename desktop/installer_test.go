package main

import (
	"regexp"
	"strings"
	"testing"

	"tsukuru/desktop/internal/shell"
)

const issPath = "installer/tsukuru.iss"

// directive returns the value of one [Setup] directive, or "" when it is absent.
func directive(iss, name string) string {
	m := regexp.MustCompile(`(?mi)^\s*` + regexp.QuoteMeta(name) + `\s*=\s*(.*?)\s*$`).FindStringSubmatch(iss)
	if m == nil {
		return ""
	}
	return m[1]
}

// The installer is per-user: no UAC prompt, nothing written for all users, no
// machine-wide registry key. A user who cannot elevate can still install.
func TestInstallerIsPerUserAndNeverElevates(t *testing.T) {
	iss := readFile(t, issPath)
	if got := directive(iss, "PrivilegesRequired"); got != "lowest" {
		t.Errorf("PrivilegesRequired = %q, want lowest", got)
	}
	if directive(iss, "PrivilegesRequiredOverridesAllowed") != "" {
		t.Error("the per-user install must not offer an elevated mode")
	}
	for _, machineWide := range []string{"{commonpf}", "{commondesktop}", "{commonprograms}", "{commonappdata}", "HKLM", "HKEY_LOCAL_MACHINE"} {
		if strings.Contains(iss, machineWide) {
			t.Errorf("the script names %s, a machine-wide location", machineWide)
		}
	}
}

// A running app holds the Wails single-instance mutex. Setup and uninstall wait
// on it and ask the user to quit from the tray; they never kill the process,
// which would cut the Node's drain short.
func TestInstallerWaitsForTheRunningAppInsteadOfKillingIt(t *testing.T) {
	iss := readFile(t, issPath)
	want := "wails-app-" + shell.SingleInstanceID + "-sim"
	if got := directive(iss, "AppMutex"); got != want {
		t.Errorf("AppMutex = %q, want %q (the mutex Wails' single-instance lock creates)", got, want)
	}
	if got := directive(iss, "CloseApplications"); got != "no" {
		t.Errorf("CloseApplications = %q, want no", got)
	}
}

// Uninstall removes the program, not the user's log, marker or event log.
func TestInstallerKeepsUserDataOnUninstall(t *testing.T) {
	if iss := readFile(t, issPath); regexp.MustCompile(`(?mi)^\s*\[UninstallDelete\]`).MatchString(iss) {
		t.Error("the script deletes files on uninstall beyond what it installed")
	}
}

// The app registers its toast activator per user at run time; uninstall removes
// that registration (the AppUserModelId key and the CLSID it names), so no
// LocalServer32 is left pointing at a deleted exe.
func TestUninstallRemovesTheToastRegistration(t *testing.T) {
	iss := readFile(t, issPath)
	for _, want := range []string{
		`Software\Classes\AppUserModelId\Tsukuru`,
		`'CustomActivator'`,
		`Software\Classes\CLSID\`,
		"usPostUninstall",
		"RegDeleteKeyIncludingSubkeys(HKCU",
	} {
		if !strings.Contains(iss, want) {
			t.Errorf("the uninstall code must mention %q", want)
		}
	}
	if strings.Contains(iss, "RegDeleteKeyIncludingSubkeys(HKLM") {
		t.Error("uninstall must only touch the user's own keys")
	}
}

// The installer ships the built exe under a stable AppId with the brand icon,
// and build.ps1 can produce it.
func TestInstallerShipsTheExeUnderAStableIdentity(t *testing.T) {
	iss := readFile(t, issPath)
	if !regexp.MustCompile(`^\{\{[0-9A-F]{8}-[0-9A-F]{4}-[0-9A-F]{4}-[0-9A-F]{4}-[0-9A-F]{12}\}$`).MatchString(directive(iss, "AppId")) {
		t.Errorf("AppId = %q, want a fixed {{GUID}", directive(iss, "AppId"))
	}
	if !strings.Contains(iss, `..\tsukuru-desktop.exe`) {
		t.Error("the script must ship the exe build.ps1 builds")
	}
	if got := directive(iss, "SetupIconFile"); got != `..\internal\brand\assets\tsukuru.ico` {
		t.Errorf("SetupIconFile = %q", got)
	}
	ps := readFile(t, "build.ps1")
	if !strings.Contains(ps, "[switch]$Installer") || !strings.Contains(ps, "ISCC.exe") {
		t.Error("build.ps1 needs an -Installer switch that runs ISCC")
	}
}
