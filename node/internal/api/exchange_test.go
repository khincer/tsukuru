package api

import (
	"encoding/json"
	"io"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"tsukuru/node/internal/events"
)

const exchangePath = prefix + "/auth/exchange"

// exRig is the real server (handlers + chain) with a Creds over a real file store.
type exRig struct {
	*credRig
	srv *Server
}

func newExRig(t *testing.T) *exRig {
	t.Helper()
	g := newRig(t)
	cr := newCredRig(t)
	c := cfg()
	c.Creds = cr.c
	return &exRig{cr, New(c, g.svc, g.st, g.p)}
}

// do sends a request with no credential unless kv adds one.
func (e *exRig) do(method, path, body string, kv ...string) *httptest.ResponseRecorder {
	r := newReq(method, base+path, kv...)
	r.Body = io.NopCloser(strings.NewReader(body))
	rec := httptest.NewRecorder()
	e.srv.ServeHTTP(rec, r)
	return rec
}

func (e *exRig) post(body string, kv ...string) *httptest.ResponseRecorder {
	return e.do("POST", exchangePath, body, kv...)
}

// valid exchanges the real code and returns the recorder.
func (e *exRig) valid(name string) *httptest.ResponseRecorder {
	b, _ := json.Marshal(map[string]string{"code": e.c.Code(), "name": name})
	return e.post(string(b))
}

func TestRouteSweepOnlyExchangeIsPublic(t *testing.T) {
	e := newExRig(t)
	src, err := os.ReadFile("handlers.go")
	if err != nil {
		t.Fatal(err)
	}
	param := regexp.MustCompile(`\{[^}]*\}`)
	routes := regexp.MustCompile(`route\(m, "([A-Z]+)", prefix\+"([^"]+)"`).FindAllStringSubmatch(string(src), -1)
	public := 0
	for _, m := range routes {
		method, path := m[1], prefix+param.ReplaceAllString(m[2], "x")
		rec := e.do(method, path, "")
		if method == "POST" && path == exchangePath {
			public++
			if rec.Code == 401 {
				t.Fatalf("%s %s must be reachable without a credential", method, path)
			}
			continue
		}
		if rec.Code != 401 || envelope(t, rec) != "unauthorized" {
			t.Errorf("%s %s without a credential: %d, want 401 unauthorized", method, path, rec.Code)
		}
	}
	if public != 1 || len(routes) < 10 {
		t.Fatalf("sweep saw %d routes, %d public; the scan proves nothing", len(routes), public)
	}
	for _, c := range [][2]string{{"GET", exchangePath}, {"PUT", exchangePath}, {"DELETE", exchangePath}, {"POST", exchangePath + "/"},
		{"POST", exchangePath + "X"}, {"POST", exchangePath + "/x"}, {"POST", prefix + "/auth"}, {"POST", prefix + "/nope"}} {
		if rec := e.do(c[0], c[1], `{}`); rec.Code != 401 || envelope(t, rec) != "unauthorized" {
			t.Errorf("%s %s: %d, want 401 unauthorized", c[0], c[1], rec.Code)
		}
	}
	// with no Creds the exchange route does not exist and stays closed
	g := newRig(t)
	rec := httptest.NewRecorder()
	r := newReq("POST", base+exchangePath)
	r.Body = io.NopCloser(strings.NewReader(`{}`))
	g.srv.ServeHTTP(rec, r)
	if rec.Code != 401 {
		t.Fatalf("exchange without Creds: %d, want 401", rec.Code)
	}
}

func TestExchangeSucceeds(t *testing.T) {
	e := newExRig(t)
	rec := e.valid("  Laptop  ")
	if rec.Code != 201 || rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("%d %v %q", rec.Code, rec.Header(), rec.Body)
	}
	var m map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil || len(m) != 3 || m["name"] != "Laptop" || m["id"] == "" || len(m["credential"]) != 43 {
		t.Fatalf("body %q: %v", rec.Body, err)
	}
	if n := e.do("GET", prefix+"/node", "", "Authorization", "Bearer "+m["credential"]); n.Code != 200 {
		t.Fatalf("credential on GET /node: %d", n.Code)
	}
	if a := e.active(); len(a) != 1 || a[0].ID != m["id"] || a[0].Name != "Laptop" {
		t.Fatalf("rows %+v", a)
	}
}

func TestExchangeNames(t *testing.T) {
	name := func(n string, want int) {
		t.Helper()
		e := newExRig(t)
		if rec := e.valid(n); rec.Code != want {
			t.Fatalf("name %q: %d, want %d", n, rec.Code, want)
		} else if want == 400 && (envelope(t, rec) != "bad_request" || e.valid("ok").Code != 201) {
			t.Fatalf("name %q: bad name must be bad_request and keep the code", n)
		}
	}
	name("   ", 400)
	name("", 400)
	name(strings.Repeat("é", 65), 400)
	name(strings.Repeat("é", 64), 201)
	e := newExRig(t) // no name at all defaults to Browser
	rec := e.post(`{"code":"` + e.c.Code() + `"}`)
	var m map[string]string
	json.Unmarshal(rec.Body.Bytes(), &m)
	if rec.Code != 201 || m["name"] != "Browser" {
		t.Fatalf("default name: %d %q", rec.Code, rec.Body)
	}
}

func TestExchangeBadBodiesKeepTheCode(t *testing.T) {
	e := newExRig(t)
	code := e.c.Code()
	for name, body := range map[string]string{
		"2 KiB":       `{"code":"` + code + `"` + strings.Repeat(" ", 2048) + `}`, // valid JSON, only too big
		"invalid":     `{"code":`,
		"empty":       ``,
		"unknown":     `{"code":"` + code + `","extra":1}`,
		"trailing":    `{"code":"` + code + `"}{}`,
		"wrong types": `{"code":"` + code + `","name":5}`,
	} {
		rec := e.post(body)
		raw := rec.Body.String() // before envelope drains the body
		if rec.Code != 400 || envelope(t, rec) != "bad_request" || strings.Contains(raw, code) {
			t.Fatalf("%s: %d %q, want 400 bad_request without the code", name, rec.Code, rec.Body)
		}
	}
	if rec := e.valid("x"); rec.Code != 201 {
		t.Fatalf("code burned by a bad body: %d", rec.Code)
	}
}

func TestExchangeWrongAndUsedCodeAreIdentical(t *testing.T) {
	e := newExRig(t)
	var wrong string
	for range 3 {
		rec := e.post(`{"code":"nope"}`)
		wrong = rec.Body.String() // before envelope drains the body
		if rec.Code != 401 || envelope(t, rec) != "invalid_code" {
			t.Fatalf("wrong code: %d %q", rec.Code, rec.Body)
		}
	}
	if rec := e.valid("a"); rec.Code != 201 {
		t.Fatalf("valid after wrong ones: %d", rec.Code)
	}
	used := e.valid("b")
	if used.Code != 401 || used.Body.String() != wrong || strings.Contains(wrong, e.c.Code()) {
		t.Fatalf("used code: %d %q, want the wrong-code response %q", used.Code, used.Body, wrong)
	}
	if len(e.active()) != 1 {
		t.Fatalf("rows %d, want 1", len(e.active()))
	}

	x := newExRig(t)
	x.advance(15 * time.Minute)
	expired := x.valid("x")
	if expired.Code != 401 || expired.Body.String() != wrong {
		t.Fatalf("expired code: %d %q, want the wrong-code response %q", expired.Code, expired.Body, wrong)
	}

	c := newExRig(t)
	for range 10 {
		if rec := c.post(`{"code":"nope"}`); rec.Code != 401 {
			t.Fatalf("wrong code: %d %q", rec.Code, rec.Body)
		}
	}
	capped := c.valid("x") // the correct code, but the cap already killed it
	if capped.Code != 401 || capped.Body.String() != wrong {
		t.Fatalf("capped code: %d %q, want the wrong-code response %q", capped.Code, capped.Body, wrong)
	}
}

func TestExchangeObeysHostAndOrigin(t *testing.T) {
	e := newExRig(t)
	body := `{"code":"` + e.c.Code() + `"}`
	if rec := e.post(body, "Host", "evil.example"); rec.Code != 403 || envelope(t, rec) != "host_forbidden" {
		t.Fatalf("host: %d %q", rec.Code, rec.Body)
	}
	if rec := e.post(body, "Origin", "http://evil.example"); rec.Code != 403 || envelope(t, rec) != "origin_forbidden" {
		t.Fatalf("origin: %d %q", rec.Code, rec.Body)
	}
	if rec := e.post(body); rec.Code != 201 {
		t.Fatalf("code consumed by a refused request: %d", rec.Code)
	}
}

func TestExchangeStoreErrorIs500AndKeepsTheCode(t *testing.T) {
	e := newExRig(t)
	e.st.Close()
	rec := e.valid("x")
	raw := rec.Body.String() // before envelope drains the body
	if rec.Code != 500 || envelope(t, rec) != "internal" || strings.Contains(raw, e.c.Code()) || e.c.used || e.c.attempts != 0 {
		t.Fatalf("%d %q used=%v attempts=%d, want 500 internal and an unburned code", rec.Code, raw, e.c.used, e.c.attempts)
	}
	st, err := events.Open(e.path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	e.c.st = st // the store comes back; the code must still pair
	if rec := e.valid("x"); rec.Code != 201 {
		t.Fatalf("code after a store error: %d, want 201", rec.Code)
	}
}

func TestExchangeOneWinnerOverHTTP(t *testing.T) {
	e := newExRig(t)
	var wg sync.WaitGroup
	var mu sync.Mutex
	codes := map[int]int{}
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := e.valid("x")
			mu.Lock()
			codes[rec.Code]++
			mu.Unlock()
		}()
	}
	wg.Wait()
	if codes[201] != 1 || codes[401] != 31 || len(e.active()) != 1 {
		t.Fatalf("codes %v rows %d, want one 201, 31 x 401, one row", codes, len(e.active()))
	}
}
