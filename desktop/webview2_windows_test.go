package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"

	"golang.org/x/sys/windows/registry"

	"tsukuru/desktop/internal/shell"
)

const runtimeGUID = "{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}"

// A-WV2: the runtime is present when any of the three EdgeUpdate client keys
// that Microsoft documents holds a real version in "pv".
func TestRuntimeInstalledReadsTheDocumentedKeys(t *testing.T) {
	if len(webview2Keys) != 3 {
		t.Fatalf("keys = %d, want machine 64-bit view, machine 32-bit view and current user", len(webview2Keys))
	}
	for _, k := range webview2Keys {
		if !strings.HasSuffix(k.path, runtimeGUID) || !strings.Contains(k.path, `EdgeUpdate\Clients`) {
			t.Errorf("key %q is not the WebView2 runtime client key", k.path)
		}
		only := func(root registry.Key, path string) string {
			if root == k.root && path == k.path {
				return "156.0.4314.50"
			}
			return ""
		}
		if !runtimeInstalled(only) {
			t.Errorf("a version under %q must count as installed", k.path)
		}
	}
}

func TestRuntimeInstalledRejectsMissingAndZeroVersions(t *testing.T) {
	for _, pv := range []string{"", "0.0.0.0", "  "} {
		read := func(registry.Key, string) string { return pv }
		if runtimeInstalled(read) {
			t.Errorf("pv %q must count as missing", pv)
		}
	}
}

// The shell core never shows a real dialog on its own, and main wires the real
// Alert and detector into it.
func TestWireConnectsTheRealAlertAndDetector(t *testing.T) {
	sh := shell.New()
	if sh.Alert != nil || sh.WebView2 != nil {
		t.Fatal("shell.New must not carry a real dialog or detector (tests would pop a MessageBox)")
	}
	wire(sh)
	if sh.Alert == nil || sh.WebView2 == nil {
		t.Errorf("wire left Alert=%v WebView2=%v", sh.Alert != nil, sh.WebView2 != nil)
	}
}

// D10: wire, then the WebView2 check, then Wails. A missing runtime must exit
// before application.New, so source order in main is the contract.
func TestMainChecksWebView2BeforeStartingWails(t *testing.T) {
	af, err := parser.ParseFile(token.NewFileSet(), "main.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	pos := map[string]token.Pos{}
	for _, d := range af.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Name.Name == "main" {
			ast.Inspect(fn, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				switch f := call.Fun.(type) {
				case *ast.Ident:
					if f.Name == "wire" {
						pos["wire"] = call.Pos()
					}
				case *ast.SelectorExpr:
					if f.Sel.Name == "Preflight" {
						pos["preflight"] = call.Pos()
					}
					if x, ok := f.X.(*ast.Ident); ok && x.Name == "application" && f.Sel.Name == "New" {
						pos["wails"] = call.Pos()
					}
				}
				return true
			})
		}
	}
	for _, k := range []string{"wire", "preflight", "wails"} {
		if !pos[k].IsValid() {
			t.Fatalf("main does not call %s", k)
		}
	}
	if !(pos["wire"] < pos["preflight"] && pos["preflight"] < pos["wails"]) {
		t.Error("main must wire, then Preflight, then application.New")
	}
}
