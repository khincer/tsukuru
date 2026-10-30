package claude

import (
	"runtime"
	"testing"
)

// requireTreeOwnership skips a test that starts a real child: the Claude
// provider owns the child's process tree with a Job Object, so it runs only on
// Windows and refuses to start the child anywhere else.
func requireTreeOwnership(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "windows" {
		t.Skip("the Claude provider runs only on Windows")
	}
}

// The gate skips exactly off Windows: a gate that also skipped on Windows
// would silently disable every real-child test.
func TestRequireTreeOwnershipSkipsOnlyOffWindows(t *testing.T) {
	ran := false
	t.Run("gated", func(t *testing.T) {
		requireTreeOwnership(t)
		ran = true
	})
	if want := runtime.GOOS == "windows"; ran != want {
		t.Fatalf("a gated test ran = %v on %s, want %v", ran, runtime.GOOS, want)
	}
}
