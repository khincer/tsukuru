package nodeapp

import (
	"os"
	"strings"
	"testing"
)

// The README is the only place a user learns what the Claude provider drives, which versions it
// accepts, what it reads and what it cannot promise. Each phrase below is a claim of the spec
// (D11 auth note, LC13 caveats) or a setting a user must be able to find.
func TestReadmeDocumentsClaudeRangesAndAuthNote(t *testing.T) {
	raw, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	readme := strings.Join(strings.Fields(string(raw)), " ") // the README wraps its lines
	for name, want := range map[string]string{
		"claude range":     ">= 2.1.310, < 3.0.0",
		"verified on":      "2.1.312",
		"select":           "TSUKURU_PROVIDER=claude",
		"binary variable":  "TSUKURU_CLAUDE_BIN",
		"mode variable":    "TSUKURU_CLAUDE_PERMISSION_MODE",
		"mode values":      "`default` or `acceptEdits`",
		"config dir":       "CLAUDE_CONFIG_DIR",
		"shim":             "claude.cmd",
		"label":            `"Claude"`,
		"auth: own cli":    "locally installed, logged-in Claude Code CLI",
		"auth: own use":    "on your own machine, for your own use",
		"auth: third part": "Anthropic does not allow third-party products to offer claude.ai login",
		"auth: no login":   "never asks for, passes or stores a login",
		"auth: terms":      "check Anthropic's current terms",
		"auth: no bare":    "never passes `--bare`",
		"auth: no creds":   "never reads or stores Claude credential files",
		"allow rules": "allow rules were not observed to auto-approve under the stdio permission prompt; " +
			"every tool call that needs a decision appears as an approval",
		"unanswered ask":  "waits until you answer it",
		"terminal resume": "writes into the same transcript",
		"windows only":    "Windows-only",
	} {
		if !strings.Contains(readme, want) {
			t.Errorf("README.md lacks the %s: %q", name, want)
		}
	}
	// The rule is stated plainly, not softened.
	if strings.Contains(readme, "may not offer claude.ai login") {
		t.Errorf("README.md still softens the claude.ai login rule to \"may not\"")
	}
}
