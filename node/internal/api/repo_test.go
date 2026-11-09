package api

import (
	"strings"
	"testing"
)

func TestCleanOrigin(t *testing.T) {
	for _, c := range []struct {
		in, want string
		ok       bool
	}{
		{"https://github.com/owner/repo.git", "https://github.com/owner/repo.git", true},
		{"https://user:pass@github.com/owner/repo.git", "https://github.com/owner/repo.git", true},
		{"https://user@github.com/owner/repo", "https://github.com/owner/repo", true},
		{"https://host:8443/owner/repo?token=x#frag", "https://host:8443/owner/repo", true},
		{"ssh://git@github.com:22/owner/repo.git", "ssh://github.com:22/owner/repo.git", true},
		{"git@github.com:owner/repo.git", "github.com/owner/repo.git", true},
		{"github.com:owner/repo", "github.com/owner/repo", true},
		{"user:pw@host.example:owner/repo", "host.example/owner/repo", true},
		{"  git@github.com:owner/repo\n", "github.com/owner/repo", true},
		{"/srv/git/repo.git", "/srv/git/repo.git", true},
		{`C:\repos\x`, `C:\repos\x`, true},
		{"C:/repos/x", "C:/repos/x", true},
		{"../x", "../x", true},
		{"", "", false},
		{"https:///nohost", "", false},
		{"git@:path", "", false},
		{"host:", "", false},
		{"https://h/a\x01b", "", false},
		{"https://us er@host/x", "", false},
	} {
		got, ok := cleanOrigin(c.in)
		if got != c.want || ok != c.ok {
			t.Errorf("cleanOrigin(%q) = %q, %v; want %q, %v", c.in, got, ok, c.want, c.ok)
		}
	}
}

// Every shape a credential can take in a remote URL: none of them may survive.
func TestCleanOriginSentinel(t *testing.T) {
	const s = "s3cr3tSENTINEL"
	for _, in := range []string{
		"https://" + s + "@github.com/o/r.git",
		"https://x-access-token:" + s + "@github.com/o/r.git",
		"https://u:" + s + "@github.com/o/r.git",
		"http://u:" + s + "@host:8080/o/r",
		"ssh://" + s + "@host/o/r",
		"ssh://u:" + s + "@host:22/o/r",
		s + "@github.com:o/r.git",
		"u:" + s + "@github.com:o/r.git",
		"https://github.com/o/r.git?access_token=" + s,
		"https://github.com/o/r.git#" + s,
		"https://u:" + s + "%40x@github.com/o/r",
		"https://u:p@" + s + "@github.com/o/r",
	} {
		if got, _ := cleanOrigin(in); strings.Contains(got, s) {
			t.Errorf("cleanOrigin(%q) = %q keeps the credential", in, got)
		}
	}
}
