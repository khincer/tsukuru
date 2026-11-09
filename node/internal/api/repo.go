package api

import (
	"net/url"
	"strings"
	"unicode"
)

// cleanOrigin reduces a remote URL to what is safe to show: scheme, host, port and path. A
// userinfo (user, password, token), a query and a fragment can all carry a credential, so they are
// dropped; scp-style `[user@]host:path` becomes `host/path`. A local path cannot carry one and is
// kept. Anything that does not parse is refused rather than passed through raw.
func cleanOrigin(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.IndexFunc(s, unicode.IsControl) >= 0 {
		return "", false
	}
	if strings.Contains(s, "://") {
		u, err := url.Parse(s)
		if err != nil {
			return "", false
		}
		if u.Scheme == "file" && u.Host == "" && u.User == nil {
			return "file://" + u.EscapedPath(), true
		}
		if u.Hostname() == "" {
			return "", false
		}
		u.User, u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = nil, "", false, "", ""
		return u.String(), true
	}
	if isLocalPath(s) {
		return s, true
	}
	// scp-style: the user (and anything like a password) ends at the last '@' before the first '/'
	rest := s
	head, _, _ := strings.Cut(s, "/")
	if at := strings.LastIndexByte(head, '@'); at >= 0 {
		rest = s[at+1:]
	}
	host, path, found := strings.Cut(rest, ":")
	if !found {
		if strings.Contains(s, "@") { // a user with no host:path is not a remote git understands
			return "", false
		}
		return s, true // a bare relative path
	}
	if host == "" || path == "" || strings.ContainsAny(host, "/@") {
		return "", false
	}
	return host + "/" + strings.TrimPrefix(path, "/"), true
}

// isLocalPath says whether a remote without "://" is a path on disk rather than scp-style: git
// reads a colon as host:path only when no slash comes before it, and a drive letter is a path.
func isLocalPath(s string) bool {
	if strings.HasPrefix(s, "/") || strings.HasPrefix(s, ".") || strings.Contains(s, `\`) {
		return true
	}
	if len(s) >= 2 && s[1] == ':' && ('a' <= s[0]|0x20 && s[0]|0x20 <= 'z') && (len(s) == 2 || s[2] == '/') {
		return true
	}
	colon := strings.IndexByte(s, ':')
	slash := strings.IndexByte(s, '/')
	return colon >= 0 && slash >= 0 && slash < colon
}
