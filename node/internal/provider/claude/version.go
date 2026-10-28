package claude

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// errVersion is the one refusal for every probe failure: below or above the
// range, unparsable output, a missing or non-executable binary, a non-zero
// exit, a timeout. It never echoes the version, stdout, stderr, path or env.
var errVersion = errors.New("Claude Code version not supported; Tsukuru needs >= 2.1.310, < 3.0.0 (check TSUKURU_CLAUDE_BIN)")

const versionOutputCap = 4 << 10 // bytes of stdout the probe looks at

// versionTimeout bounds `<bin> --version`; a variable so tests can shorten it.
var versionTimeout = 10 * time.Second

var versionRe = regexp.MustCompile(`\d+\.\d+\.\d+`)

// Supported range: >= 2.1.310, < 3.0.0.
var minVersion = [3]int{2, 1, 310}

const maxMajor = 3

// checkVersion runs `<bin> --version` once and accepts only a supported
// version. Any failure returns errVersion.
func checkVersion(ctx context.Context, bin string) error {
	ctx, cancel := context.WithTimeout(ctx, versionTimeout)
	defer cancel()

	out := &capWriter{}
	cmd := exec.CommandContext(ctx, bin, "--version")
	cmd.Env = probeEnv(os.Environ())
	cmd.Stdout = out // stdin and stderr stay on the null device: never read, never echoed
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		return errVersion
	}
	if !versionSupported(out.buf) {
		return errVersion
	}
	return nil
}

// versionSupported reads the first x.y.z in out and applies the range.
func versionSupported(out []byte) bool {
	m := versionRe.Find(out)
	if m == nil {
		return false
	}
	var v [3]int
	for i, p := range strings.Split(string(m), ".") {
		n, err := strconv.Atoi(p)
		if err != nil {
			return false // overflow
		}
		v[i] = n
	}
	if v[0] >= maxMajor {
		return false
	}
	for i := range v {
		if v[i] != minVersion[i] {
			return v[i] > minVersion[i]
		}
	}
	return true
}

// probeEnv drops every TSUKURU_* variable (the Node's token and passwords
// must not reach the agent binary); the match is case-insensitive because
// Windows names are.
func probeEnv(env []string) []string {
	kept := make([]string, 0, len(env))
	for _, kv := range env {
		if strings.HasPrefix(strings.ToUpper(kv), "TSUKURU_") {
			continue
		}
		kept = append(kept, kv)
	}
	return kept
}

// capWriter keeps the first versionOutputCap bytes and drops the rest, but
// always reports a full write so the child never blocks on a full pipe.
type capWriter struct{ buf []byte }

func (w *capWriter) Write(p []byte) (int, error) {
	if room := versionOutputCap - len(w.buf); room > 0 {
		if len(p) < room {
			room = len(p)
		}
		w.buf = append(w.buf, p[:room]...)
	}
	return len(p), nil
}
