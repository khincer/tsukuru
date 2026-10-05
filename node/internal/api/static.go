package api

import (
	"io"
	"io/fs"
	"net/http"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// webTypes is the Content-Type per extension a built client uses. An extension outside
// the map is not served at all: mime.TypeByExtension on Windows can map .js to
// text/plain out of the registry, which breaks a module script under nosniff.
var webTypes = map[string]string{
	".html":  "text/html; charset=utf-8",
	".js":    "text/javascript; charset=utf-8",
	".mjs":   "text/javascript; charset=utf-8",
	".css":   "text/css; charset=utf-8",
	".svg":   "image/svg+xml",
	".ico":   "image/x-icon",
	".png":   "image/png",
	".jpg":   "image/jpeg",
	".jpeg":  "image/jpeg",
	".webp":  "image/webp",
	".woff":  "font/woff",
	".woff2": "font/woff2",
	".json":  "application/json",
	".map":   "application/json",
}

// webName is a slash-separated chain of segments, each starting with a letter, digit,
// underscore or dash and continuing with only letters, digits, dot, dash or underscore.
// Before any syscall it rejects a backslash (raw or %5C), a colon, a NUL, a space, a
// tilde (the Windows 8.3 short-name trick) and a dotfile.
var webName = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_.-]*(/[A-Za-z0-9_-][A-Za-z0-9_.-]*)*$`)

// csp is the policy for every served file, built from the port the listener actually
// bound, so the websocket sources are exactly this node's own origins and nothing else.
// There is no unsafe-inline, no unsafe-eval and no http(s) host source: the app is
// same-origin and the API needs nothing but 'self'. A public origin adds its one wss
// source, after the loopback ones.
func csp(c Config) string {
	p := strconv.Itoa(c.Port)
	wss := ""
	if h, ok := strings.CutPrefix(c.PublicOrigin, "https://"); ok {
		wss = " wss://" + h
	}
	return "default-src 'self'; connect-src 'self' ws://127.0.0.1:" + p + " ws://localhost:" + p + " ws://[::1]:" + p + wss +
		"; object-src 'none'; base-uri 'none'; frame-ancestors 'none'"
}

// web serves the static client. It sits after hostOK and originOK, so a rebinding Host
// or a foreign Origin is refused before anything is read, and before auth, because a
// browser navigation carries no Authorization header while the API must keep needing it.
// A nil Web (TSUKURU_WEB_DIR unset) leaves the chain byte for byte as it was.
func web(c Config, next http.Handler) http.Handler {
	if c.Web == nil {
		return next
	}
	policy := csp(c) // built once, from the bound port and the public origin
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p := r.URL.Path; p == "/api" || strings.HasPrefix(p, "/api/") {
			next.ServeHTTP(w, r)
			return
		}
		serveStatic(c.Web, policy, w, r)
	})
}

// serveStatic answers one file. The security headers go on FIRST, before every early
// return, so a 404 and a 405 carry them exactly like a 200 does.
func serveStatic(fsys fs.FS, policy string, w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Security-Policy", policy)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-cache")

	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.Set("Allow", "GET, HEAD")
		writeErr(w, 405, "method_not_allowed", "method not allowed")
		return
	}
	name, ct, ok := staticName(r.URL.Path)
	if !ok {
		writeErr(w, 404, "not_found", "not found")
		return
	}
	f, err := fsys.Open(name)
	if err != nil {
		writeErr(w, 404, "not_found", "not found")
		return
	}
	defer f.Close() // ServeContent does not close the handle it is given
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		writeErr(w, 404, "not_found", "not found") // a directory named like a file is not an empty 200
		return
	}
	body, ok := f.(io.ReadSeeker) // ServeContent seeks to the end to size the body
	if !ok {
		writeErr(w, 404, "not_found", "not found")
		return
	}
	h.Set("Content-Type", ct)
	http.ServeContent(w, r, name, st.ModTime(), body) // writes no body on HEAD
}

// staticName resolves a request path to a name inside the FS and its Content-Type, or
// ok=false when no name in this FS could answer it. Each layer is load-bearing on its
// own: dropping any one of them widens what the handler is willing to read.
func staticName(urlPath string) (name, ct string, ok bool) {
	if urlPath != path.Clean(urlPath) {
		return "", "", false // encoded or raw dot segments; ServeMux would 307 them as text/html
	}
	name = strings.TrimPrefix(urlPath, "/")
	if name == "" {
		return "index.html", webTypes[".html"], true // the root serves the index
	}
	if !webName.MatchString(name) {
		return "", "", false // backslash, colon, NUL, space, tilde, dotfile
	}
	if !filepath.IsLocal(name) {
		return "", "", false // a drive letter or a volume name
	}
	ct, ok = webTypes[path.Ext(name)]
	return name, ct, ok // an extension outside the map is not served at all
}
