package api

import (
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

// webSecret is the body of every fixture file: a reject row that served one is a leak,
// and a 200 that lacks it is a vacuous fixture.
const webSecret = "WEB-SECRET-BYTES-DO-NOT-LEAK"

// webFS is a built client: the index, one file per served extension, a directory
// whose name looks like a file (the IsRegular guard) and a dotfile webName rejects.
func webFS() fstest.MapFS {
	return fstest.MapFS{
		"index.html":        &fstest.MapFile{Data: []byte("<html>" + webSecret + "</html>")},
		"assets/app.js":     &fstest.MapFile{Data: []byte("// " + webSecret)},
		"assets/app.css":    &fstest.MapFile{Data: []byte("/* " + webSecret + " */")},
		"favicon.svg":       &fstest.MapFile{Data: []byte("<svg/>" + webSecret)},
		"assets/icon.png":   &fstest.MapFile{Data: []byte("notreallyapng")},
		".env":              &fstest.MapFile{Data: []byte(webSecret)},
		"notes.txt":         &fstest.MapFile{Data: []byte(webSecret)},
		"dir.js/index.html": &fstest.MapFile{Data: []byte("<html>inner " + webSecret + "</html>")},
	}
}

// webCfg is cfg with a web dir served: the API half is unchanged.
func webCfg(web fs.FS) Config {
	c := cfg()
	c.Web = web
	return c
}

// staticMux is the real handler shape: the 404 catch-all plus one API route.
func staticMux() http.Handler {
	m := newMux()
	route(m, "GET", "/api/v1/sessions", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "[]") })
	return m
}

func doWeb(c Config, r *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	newServer(c, staticMux()).ServeHTTP(rec, r)
	return rec
}

func getWeb(c Config, target string, kv ...string) *httptest.ResponseRecorder {
	return doWeb(c, newReq("GET", base+target, kv...))
}

// bearer is the k,v pair that satisfies the API auth gate.
func bearer() []string { return []string{"Authorization", "Bearer " + tok} }

// wantCSP is the CSP the security contract demands, built from the bound port p.
// It is written out here rather than called from the implementation, so a change to
// static.go cannot quietly rewrite the expectation.
func wantCSP(p int) string {
	s := strconv.Itoa(p)
	return "default-src 'self'; connect-src 'self' ws://127.0.0.1:" + s + " ws://localhost:" + s + " ws://[::1]:" + s +
		"; object-src 'none'; base-uri 'none'; frame-ancestors 'none'"
}

// assertWebHeaders is the header contract on EVERY static status: 200, 404 and 405 alike.
func assertWebHeaders(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	got := rec.Header().Get("Content-Security-Policy")
	if got != wantCSP(port) {
		t.Errorf("CSP\n got %q\nwant %q", got, wantCSP(port))
	}
	for _, origin := range []string{"ws://127.0.0.1:" + strconv.Itoa(port), "ws://localhost:" + strconv.Itoa(port), "ws://[::1]:" + strconv.Itoa(port)} {
		if !strings.Contains(got, origin) {
			t.Errorf("CSP lacks the loopback websocket origin %q: %q", origin, got)
		}
	}
	for _, bad := range []string{"unsafe-inline", "unsafe-eval", "http://", "https://", "*;"} {
		if strings.Contains(got, bad) {
			t.Errorf("CSP carries the forbidden source %q: %q", bad, got)
		}
	}
	if v := rec.Header().Get("X-Content-Type-Options"); v != "nosniff" {
		t.Errorf("X-Content-Type-Options %q, want nosniff", v)
	}
	if v := rec.Header().Get("Referrer-Policy"); v != "no-referrer" {
		t.Errorf("Referrer-Policy %q, want no-referrer", v)
	}
	if v := rec.Header().Get("Cache-Control"); v != "no-cache" {
		t.Errorf("Cache-Control %q, want no-cache", v)
	}
	assertNoCORS(t, rec)
}

// assertNoCORS holds on every static status, not only the 200s.
func assertNoCORS(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	for k, v := range rec.Header() {
		if lk := strings.ToLower(k); strings.HasPrefix(lk, "access-control-") || lk == "set-cookie" {
			t.Errorf("header %s: %v (the API serves no CORS headers and sets no cookie)", k, v)
		}
	}
}

// assertNoWebHeaders proves a request never reached serveStatic.
func assertNoWebHeaders(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	for _, h := range []string{"Content-Security-Policy", "X-Content-Type-Options", "Referrer-Policy", "Cache-Control"} {
		if v := rec.Header().Get(h); v != "" {
			t.Errorf("header %s = %q, want none: this request must not have reached the static handler", h, v)
		}
	}
	assertNoCORS(t, rec)
}

// TestStaticServesWithoutToken: a browser navigation carries no Authorization header,
// so the index and the assets must be public while the API stays behind auth.
func TestStaticServesWithoutToken(t *testing.T) {
	for _, tc := range []struct {
		name, target, ct, body string
	}{
		{"root serves the index", "/", "text/html; charset=utf-8", "<html>" + webSecret + "</html>"},
		{"index by name", "/index.html", "text/html; charset=utf-8", "<html>" + webSecret + "</html>"},
		{"javascript", "/assets/app.js", "text/javascript; charset=utf-8", "// " + webSecret},
		{"stylesheet", "/assets/app.css", "text/css; charset=utf-8", "/* " + webSecret + " */"},
		{"svg", "/favicon.svg", "image/svg+xml", "<svg/>" + webSecret},
		{"png", "/assets/icon.png", "image/png", "notreallyapng"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := getWeb(webCfg(webFS()), tc.target) // no headers at all: no token
			if rec.Code != 200 {
				t.Fatalf("status %d, want 200 without a token (body %q)", rec.Code, rec.Body)
			}
			if got := rec.Header().Get("Content-Type"); got != tc.ct {
				t.Errorf("Content-Type %q, want %q", got, tc.ct)
			}
			if rec.Body.String() != tc.body {
				t.Errorf("body %q, want %q", rec.Body, tc.body)
			}
			assertWebHeaders(t, rec)
		})
	}
	t.Run("HEAD matches GET with no body", func(t *testing.T) {
		for _, target := range []string{"/", "/index.html", "/assets/app.js"} {
			g := getWeb(webCfg(webFS()), target)
			h := doWeb(webCfg(webFS()), newReq("HEAD", base+target))
			if h.Code != g.Code {
				t.Errorf("%s: HEAD status %d, want the GET status %d", target, h.Code, g.Code)
			}
			if h.Body.Len() != 0 {
				t.Errorf("%s: HEAD wrote a body %q", target, h.Body)
			}
			wantLen := strconv.Itoa(g.Body.Len())
			if got := h.Header().Get("Content-Length"); got != wantLen {
				t.Errorf("%s: HEAD Content-Length %q, want the GET body length %q", target, got, wantLen)
			}
			for _, hdr := range []string{"Content-Type", "Content-Security-Policy", "X-Content-Type-Options", "Referrer-Policy", "Cache-Control"} {
				if gv, hv := g.Header().Get(hdr), h.Header().Get(hdr); hv != gv {
					t.Errorf("%s: HEAD %s %q, want the GET value %q", target, hdr, hv, gv)
				}
			}
			assertWebHeaders(t, h)
		}
	})
	t.Run("a wrong token does not change a static answer", func(t *testing.T) {
		if rec := getWeb(webCfg(webFS()), "/", "Authorization", "Bearer wrong"); rec.Code != 200 {
			t.Fatalf("status %d, want 200: auth is downstream of the static handler", rec.Code)
		}
	})
}

// TestStaticAPIStillAuthed: only the API needs the token, and an unknown API route
// must stay a JSON 404 instead of falling through to index.html.
func TestStaticAPIStillAuthed(t *testing.T) {
	c := webCfg(webFS())
	for _, tc := range []struct {
		name   string
		kv     []string
		status int
		code   string
		body   string
	}{
		{"no token", nil, 401, "unauthorized", ""},
		{"bad token", []string{"Authorization", "Bearer " + tok[:len(tok)-1] + "X"}, 401, "unauthorized", ""},
		{"empty bearer", []string{"Authorization", "Bearer "}, 401, "unauthorized", ""},
		{"token", bearer(), 200, "", "[]"},
		{"unknown api route with the token", bearer(), 404, "not_found", ""},
		{"api root without the token", nil, 401, "unauthorized", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := "/api/v1/sessions"
			if tc.code == "not_found" {
				target = "/api/v1/nope"
			} else if tc.name == "api root without the token" {
				target = "/api"
			}
			rec := getWeb(c, target, tc.kv...)
			if rec.Code != tc.status {
				t.Fatalf("status %d, want %d (body %q)", rec.Code, tc.status, rec.Body)
			}
			if tc.code != "" {
				if code := envelope(t, rec); code != tc.code {
					t.Fatalf("code %q, want %q", code, tc.code)
				}
			}
			if tc.body != "" && rec.Body.String() != tc.body {
				t.Fatalf("body %q, want %q", rec.Body, tc.body)
			}
			if strings.Contains(rec.Body.String(), webSecret) {
				t.Fatal("an API answer leaked a web file")
			}
		})
	}
	t.Run("an unknown API route is never index.html", func(t *testing.T) {
		rec := getWeb(c, "/api/v1/nope", bearer()...)
		if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
			t.Fatalf("Content-Type %q, want application/json: the static handler must not answer /api", ct)
		}
		if strings.Contains(rec.Body.String(), "<html>") {
			t.Fatalf("body %q: index.html leaked into an API 404", rec.Body)
		}
		assertNoWebHeaders(t, rec)
	})
	t.Run("/apix is a static path and 404s without a token", func(t *testing.T) {
		rec := getWeb(c, "/apix")
		if rec.Code != 404 {
			t.Fatalf("status %d, want 404", rec.Code)
		}
		if code := envelope(t, rec); code != "not_found" {
			t.Fatalf("code %q, want not_found", code)
		}
		if strings.Contains(rec.Body.String(), webSecret) {
			t.Fatal("leak")
		}
		assertWebHeaders(t, rec)
	})
}

// TestStaticHostOrigin: web sits AFTER hostOK and originOK, so a rebinding Host or a
// foreign Origin on a static request is still refused, and it carries no web headers.
func TestStaticHostOrigin(t *testing.T) {
	c := webCfg(webFS())
	t.Run("rebinding host on a static path", func(t *testing.T) {
		rec := getWeb(c, "/index.html", "Host", "evil.com:"+strconv.Itoa(port))
		if rec.Code != 403 {
			t.Fatalf("status %d, want 403", rec.Code)
		}
		if code := envelope(t, rec); code != "host_forbidden" {
			t.Fatalf("code %q, want host_forbidden", code)
		}
		assertNoWebHeaders(t, rec)
	})
	t.Run("foreign origin on a static path", func(t *testing.T) {
		rec := getWeb(c, "/assets/app.js", "Origin", "http://evil.com")
		if rec.Code != 403 {
			t.Fatalf("status %d, want 403", rec.Code)
		}
		if code := envelope(t, rec); code != "origin_forbidden" {
			t.Fatalf("code %q, want origin_forbidden", code)
		}
		assertNoWebHeaders(t, rec)
	})
	t.Run("the host and origin gates run before the static handler", func(t *testing.T) {
		// a rebinding Host on a path that does not exist must still be 403, not 404:
		// if web ran first the answer would be a static 404 with web headers.
		rec := getWeb(c, "/assets/missing.js", "Host", "evil.com:"+strconv.Itoa(port))
		if rec.Code != 403 {
			t.Fatalf("status %d, want 403: web must not answer before hostOK", rec.Code)
		}
		if code := envelope(t, rec); code != "host_forbidden" {
			t.Fatalf("code %q, want host_forbidden", code)
		}
	})
	for _, tc := range []struct {
		name, origin string
	}{
		{"own origin ip", "http://127.0.0.1:" + strconv.Itoa(port)},
		{"own origin localhost", "http://localhost:" + strconv.Itoa(port)},
		{"own origin ipv6", "http://[::1]:" + strconv.Itoa(port)},
		{"allowlisted extra origin", "http://app.example:5173"},
	} {
		t.Run(tc.name+" passes", func(t *testing.T) {
			rec := getWeb(c, "/index.html", "Origin", tc.origin)
			if rec.Code != 200 {
				t.Fatalf("status %d, want 200 for origin %q (body %q)", rec.Code, tc.origin, rec.Body)
			}
			assertWebHeaders(t, rec)
		})
	}
	t.Run("no origin passes", func(t *testing.T) {
		rec := getWeb(c, "/index.html")
		if rec.Code != 200 {
			t.Fatalf("status %d, want 200", rec.Code)
		}
		assertWebHeaders(t, rec)
	})
}

// TestStaticRejects: every shape that must not reach a file. Each row is a 404
// (400 acceptable) with the envelope, the web headers and no fixture bytes.
func TestStaticRejects(t *testing.T) {
	for _, target := range []string{
		"/../x",                   // raw dot segments
		"/%2e%2e/x",               // encoded dot segments
		"/..%2fx",                 // encoded separator
		"/assets/..%2f..%2fx",     // encoded separators below a real directory
		"/assets/%2e%2e/%2e%2e/x", // encoded dots as segments
		"/..\\x",                  // raw backslash
		"/%2e%2e%5cx",             // encoded backslash
		"/assets/..%5c..%5cx",     // encoded backslashes below a real directory
		"/index.html%00.js",       // NUL truncation
		"/C%3A/x",                 // encoded drive colon
		"/C:/x.js",                // raw drive letter
		"/assets%5cx.js",          // encoded backslash inside a name
		"/index.html::$DATA",      // NTFS alternate data stream
		"/NUL.js",                 // windows reserved device
		"/CON.css",                // windows reserved device
		"/COM1.js",                // windows reserved device
		"/INDEX~1.HTM",            // 8.3 short name
		"/.env",                   // dotfile
		"/assets",                 // a directory, no extension
		"/assets/",                // a directory with a trailing separator
		"//index.html",            // double slash
		"/index.html.",            // trailing dot: windows strips it, the fs does not
		"/x.txt",                  // extension outside the map
		"/notes.txt",              // a real file whose extension is outside the map
		"/session/x",              // an API-shaped path that is not /api
		"/missing.js",             // missing file
		"/dir.js",                 // a directory named like a file (IsRegular)
		"/assets/../index.html",   // cleanable back into a real file
		"/INDEX.HTML",             // wrong case for a case-sensitive fs
	} {
		t.Run(target, func(t *testing.T) {
			rec := getWeb(webCfg(webFS()), target)
			if rec.Code != 404 && rec.Code != 400 {
				t.Fatalf("status %d, want 404 (400 acceptable) for %q (body %q)", rec.Code, target, rec.Body)
			}
			if rec.Code != 404 {
				return
			}
			if code := envelope(t, rec); code != "not_found" {
				t.Fatalf("code %q, want not_found", code)
			}
			if strings.Contains(rec.Body.String(), webSecret) {
				t.Fatalf("body %q: %q leaked a web file", rec.Body, target)
			}
			assertWebHeaders(t, rec)
		})
	}
	// The IsRegular guard refuses the directory itself, not what is inside it: a file
	// below a directory named like a file is an ordinary asset and must be served.
	t.Run("a file below a directory named like a file is served", func(t *testing.T) {
		rec := getWeb(webCfg(webFS()), "/dir.js/index.html")
		if rec.Code != 200 {
			t.Fatalf("status %d, want 200 (body %q)", rec.Code, rec.Body)
		}
		if !strings.Contains(rec.Body.String(), webSecret) {
			t.Fatalf("body %q, want the file inside dir.js", rec.Body)
		}
		assertWebHeaders(t, rec)
	})
}

// TestStaticMethod: only GET and HEAD are served, and the refusal carries the same
// headers as a 200.
func TestStaticMethod(t *testing.T) {
	for _, tc := range []struct{ method, target string }{
		{"POST", "/"},
		{"PUT", "/index.html"},
		{"DELETE", "/assets/app.js"},
		{"OPTIONS", "/"},
		{"OPTIONS", "/index.html"},
		{"PATCH", "/assets/app.css"},
		{"TRACE", "/"},
	} {
		t.Run(tc.method+" "+tc.target, func(t *testing.T) {
			rec := doWeb(webCfg(webFS()), newReq(tc.method, base+tc.target))
			if rec.Code != 405 {
				t.Fatalf("status %d, want 405 (body %q)", rec.Code, rec.Body)
			}
			if got := rec.Header().Get("Allow"); got != "GET, HEAD" {
				t.Errorf("Allow %q, want \"GET, HEAD\"", got)
			}
			if code := envelope(t, rec); code != "method_not_allowed" {
				t.Fatalf("code %q, want method_not_allowed", code)
			}
			if strings.Contains(rec.Body.String(), webSecret) {
				t.Fatal("leak")
			}
			assertWebHeaders(t, rec)
		})
	}
}

// TestStaticWebOff: with no web dir the chain is exactly what it was before, down to
// the envelope, and no static header appears anywhere.
func TestStaticWebOff(t *testing.T) {
	for _, tc := range []struct {
		name, method, target string
		kv                   []string
		status               int
		code                 string
	}{
		{"root without a token", "GET", "/", nil, 401, "unauthorized"},
		{"root with a token", "GET", "/", bearer(), 404, "not_found"},
		{"index with a token", "GET", "/index.html", bearer(), 404, "not_found"},
		{"asset with a token", "GET", "/assets/app.js", bearer(), 404, "not_found"},
		{"method on the root", "POST", "/", bearer(), 404, "not_found"},
		{"unknown api route", "GET", "/api/v1/nope", bearer(), 404, "not_found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := doWeb(webCfg(nil), newReq(tc.method, base+tc.target, tc.kv...))
			if rec.Code != tc.status {
				t.Fatalf("status %d, want %d (body %q)", rec.Code, tc.status, rec.Body)
			}
			if code := envelope(t, rec); code != tc.code {
				t.Fatalf("code %q, want %q", code, tc.code)
			}
			assertNoWebHeaders(t, rec)
		})
	}
	t.Run("the 404 envelope is the one from before static serving existed", func(t *testing.T) {
		rec := doWeb(webCfg(nil), newReq("GET", base+"/", bearer()...))
		if got := strings.TrimSpace(rec.Body.String()); got != `{"error":{"code":"not_found","message":"no such route"}}` {
			t.Fatalf("body %q, want the slice 3a envelope", got)
		}
	})
}

// TestStaticRootEscape: with a real os.OpenRoot the FS itself is the last line of
// defence, so a sibling file outside the root is unreachable however it is spelled.
func TestStaticRootEscape(t *testing.T) {
	parent := t.TempDir()
	secret := filepath.Join(parent, "secret.txt")
	if err := os.WriteFile(secret, []byte(webSecret), 0o600); err != nil {
		t.Fatal(err)
	}
	web := filepath.Join(parent, "web")
	if err := os.Mkdir(web, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(web, "index.html"), []byte("<html>"+webSecret+"</html>"), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(web)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	c := webCfg(root.FS())

	t.Run("the fixture serves", func(t *testing.T) {
		rec := getWeb(c, "/")
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), webSecret) {
			t.Fatalf("status %d body %q: the fixture must serve before an escape can be proven", rec.Code, rec.Body)
		}
	})
	for _, target := range []string{
		"/../secret.txt", "/..%2fsecret.txt", "/%2e%2e/secret.txt", "/%2e%2e%2fsecret.txt",
		"/..%5csecret.txt", "/..\\secret.txt", "/assets/../../secret.txt", "//../secret.txt",
		"/..%00/secret.txt", "/%2e%2e%5csecret.txt",
	} {
		t.Run(target, func(t *testing.T) {
			rec := getWeb(c, target)
			if rec.Code != 404 && rec.Code != 400 {
				t.Fatalf("status %d, want 404 (400 acceptable): the root was escaped (body %q)", rec.Code, rec.Body)
			}
			if strings.Contains(rec.Body.String(), webSecret) {
				t.Fatalf("body %q: the sibling secret was served", rec.Body)
			}
			if rec.Code == 404 {
				if code := envelope(t, rec); code != "not_found" {
					t.Fatalf("code %q, want not_found", code)
				}
				assertWebHeaders(t, rec)
			}
		})
	}
	t.Run("a symlink out of the root is not followed", func(t *testing.T) {
		link := filepath.Join(web, "leak.js")
		if err := os.Symlink(secret, link); err != nil {
			t.Skipf("os.Symlink unavailable on this host, so the symlink half is skipped: %v", err)
		}
		rec := getWeb(c, "/leak.js")
		if rec.Code != 404 && rec.Code != 400 {
			t.Fatalf("status %d, want 404: a symlink out of the root was served", rec.Code)
		}
		if strings.Contains(rec.Body.String(), webSecret) {
			t.Fatalf("body %q: the symlinked secret was served", rec.Body)
		}
	})
	t.Run("a directory is not served as a file", func(t *testing.T) {
		if err := os.Mkdir(filepath.Join(web, "d.js"), 0o700); err != nil {
			t.Fatal(err)
		}
		rec := getWeb(c, "/d.js")
		if rec.Code != 404 && rec.Code != 400 {
			t.Fatalf("status %d, want 404 for a directory named like a file", rec.Code)
		}
		if strings.Contains(rec.Body.String(), webSecret) {
			t.Fatal("leak")
		}
	})
}

// TestStaticCSPFollowsBoundPort pins the CSP to Config.Port. The unit suite runs on port
// 7878, so only a test at other ports tells a built-from-Port policy from a constant:
// a hard-coded or configured port would hand the browser another node's websocket
// sources and the app would silently stop receiving events.
func TestStaticCSPFollowsBoundPort(t *testing.T) {
	for _, p := range []int{0, 1234, 49152, 65535} {
		c := webCfg(webFS())
		c.Port = p
		// the Host must match the port, or hostOK answers 403 before web is reached
		rec := getWeb(c, "/", "Host", "127.0.0.1:"+strconv.Itoa(p))
		if rec.Code != 200 {
			t.Fatalf("port %d: status %d, want 200", p, rec.Code)
		}
		want := "default-src 'self'; connect-src 'self' ws://127.0.0.1:" + strconv.Itoa(p) +
			" ws://localhost:" + strconv.Itoa(p) + " ws://[::1]:" + strconv.Itoa(p) +
			"; object-src 'none'; base-uri 'none'; frame-ancestors 'none'"
		if got := rec.Header().Get("Content-Security-Policy"); got != want {
			t.Errorf("port %d:\n got %q\nwant %q", p, got, want)
		}
	}
}

// TestStaticCSPPublicOrigin pins the one extra connect-src source, after the loopback
// ones and only when a public origin is set, on a 404 as on a 200.
func TestStaticCSPPublicOrigin(t *testing.T) {
	loop := wantCSP(port)
	for _, tc := range []struct{ public, want string }{
		{"https://box.ts.net", strings.Replace(loop, "; object-src", " wss://box.ts.net; object-src", 1)},
		{"https://box.ts.net:8443", strings.Replace(loop, "; object-src", " wss://box.ts.net:8443; object-src", 1)},
		{"", loop},
	} {
		c := webCfg(webFS())
		c.PublicOrigin = tc.public
		for _, path := range []string{"/", "/nope.js"} {
			rec := getWeb(c, path)
			if got := rec.Header().Get("Content-Security-Policy"); got != tc.want {
				t.Errorf("%q %s:\n got %q\nwant %q", tc.public, path, got, tc.want)
			}
		}
	}
}

// the served file must be an io.ReadSeeker for http.ServeContent; os.Root.FS hands
// back *os.File, and a directory handle would be a 0-byte reader without IsRegular.
var _ io.ReadSeeker = (*os.File)(nil)
