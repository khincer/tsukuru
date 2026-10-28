package claude

import (
	"os"
	"testing"

	"tsukuru/node/internal/provider/claude/ccstub"
)

// TestMain lets the test binary re-exec itself as the Claude Code stub (CCSTUB_ACTIVE=1).
func TestMain(m *testing.M) {
	ccstub.RunIfHelper()
	os.Exit(m.Run())
}
