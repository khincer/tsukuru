package opencode

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"tsukuru/node/internal/provider/opencode/ocstub"
)

// probeSrv is a scripted OpenCode: health and info answer as given and count their hits.
type probeSrv struct {
	*httptest.Server
	healthHits, infoHits atomic.Int32
}

func newProbeSrv(t *testing.T, health, info http.HandlerFunc) *probeSrv {
	t.Helper()
	p := &probeSrv{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /global/health", func(w http.ResponseWriter, r *http.Request) { p.healthHits.Add(1); health(w, r) })
	mux.HandleFunc("GET /api/info", func(w http.ResponseWriter, r *http.Request) { p.infoHits.Add(1); info(w, r) })
	p.Server = httptest.NewServer(mux)
	t.Cleanup(p.Close)
	return p
}

func status(code int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(code); fmt.Fprint(w, body) }
}

func jsonBody(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, body)
	}
}

func htmlBody(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html")
	fmt.Fprint(w, "<html>OpenCode secret-html</html>")
}

func infoVersion(v string) http.HandlerFunc {
	return jsonBody(`{"version":"` + v + `","pid":1,"urls":[],"paths":{"tmp":"/tmp"}}`)
}

func probeAdapter(t *testing.T, url, pw string, allowV2 bool) *Adapter {
	t.Helper()
	a, err := New(NewConfig(url, pw))
	if err != nil {
		t.Fatal(err)
	}
	a.allowV2 = allowV2
	return a
}

const bothRanges = ">= 1.18.33, < 2.0.0"

func wantBothRanges(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("want a refusal, got nil")
	}
	for _, w := range []string{bothRanges, ">= 2.0.29, < 3.0.0"} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("error %q lacks %q", err, w)
		}
	}
}

func wantCredential(t *testing.T, err error, pw string) {
	t.Helper()
	if err == nil {
		t.Fatal("want a credential error, got nil")
	}
	for _, w := range []string{"401", "TSUKURU_OPENCODE_PASSWORD", "OPENCODE_SERVER_PASSWORD", "same value"} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("error %q lacks %q", err, w)
		}
	}
	if pw != "" && strings.Contains(err.Error(), pw) {
		t.Errorf("error leaks the password: %v", err)
	}
	if !errors.Is(err, errUnauthorized) {
		t.Errorf("error does not match errUnauthorized: %v", err)
	}
}

func TestProbeHealth401CredentialNoInfoCall(t *testing.T) {
	p := newProbeSrv(t, status(401, "secret-body"), infoVersion("2.0.29"))
	_, err := probeAdapter(t, p.URL, "s3cret-pw", true).probe(bg)
	wantCredential(t, err, "s3cret-pw")
	if strings.Contains(err.Error(), "secret-body") {
		t.Errorf("error echoes the response body: %v", err)
	}
	if n := p.infoHits.Load(); n != 0 {
		t.Errorf("/api/info called %d times after a health 401", n)
	}
}

func TestProbeInfo401SameCredHint(t *testing.T) {
	p := newProbeSrv(t, htmlBody, status(401, "secret-body"))
	_, err := probeAdapter(t, p.URL, "s3cret-pw", true).probe(bg)
	wantCredential(t, err, "s3cret-pw")
}

func TestProbeV1Unchanged(t *testing.T) {
	p := newProbeSrv(t, jsonBody(`{"healthy":true,"version":"1.18.33"}`), infoVersion("2.0.29"))
	be, err := probeAdapter(t, p.URL, "", true).probe(bg)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := be.(v1); !ok {
		t.Fatalf("backend = %T, want v1", be)
	}
	if n := p.infoHits.Load(); n != 0 {
		t.Errorf("/api/info called %d times for a 1.x server", n)
	}
}

func TestProbeUnhealthyRefused(t *testing.T) {
	p := newProbeSrv(t, jsonBody(`{"healthy":false,"version":"1.18.33"}`), infoVersion("2.0.29"))
	_, err := probeAdapter(t, p.URL, "", true).probe(bg)
	if err == nil || !strings.Contains(err.Error(), "unhealthy") {
		t.Fatalf("err = %v, want unhealthy", err)
	}
}

func TestProbeV2Accepted(t *testing.T) {
	for _, v := range []string{"2.0.29", "2.9.0", "2.99.99"} {
		t.Run(v, func(t *testing.T) {
			p := newProbeSrv(t, htmlBody, infoVersion(v))
			be, err := probeAdapter(t, p.URL, "", true).probe(bg)
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := be.(v2); !ok {
				t.Fatalf("backend = %T, want v2", be)
			}
		})
	}
}

// A 1.x-shaped health reply with a 2.x version is not a known 2.x reply (real 2.x serves its
// web UI there), so only /api/info can confirm 2.x: without it the server is refused.
func TestProbeHealthJSONWithV2VersionNeedsInfo(t *testing.T) {
	t.Run("info confirms", func(t *testing.T) {
		p := newProbeSrv(t, jsonBody(`{"healthy":true,"version":"2.1.0"}`), infoVersion("2.0.29"))
		be, err := probeAdapter(t, p.URL, "", true).probe(bg)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := be.(v2); !ok {
			t.Fatalf("backend = %T, want v2", be)
		}
		if n := p.infoHits.Load(); n != 1 {
			t.Errorf("/api/info called %d times, want 1", n)
		}
	})
	t.Run("no info", func(t *testing.T) {
		p := newProbeSrv(t, jsonBody(`{"healthy":true,"version":"2.1.0"}`), status(500, ""))
		_, err := probeAdapter(t, p.URL, "", true).probe(bg)
		wantBothRanges(t, err)
	})
}

func TestProbeOutOfRangeRefused(t *testing.T) {
	for _, v := range []string{"2.0.28", "3.0.0", "1.99.0", "dev", "", "2.0.29-beta"} {
		t.Run(v, func(t *testing.T) {
			p := newProbeSrv(t, htmlBody, infoVersion(v))
			_, err := probeAdapter(t, p.URL, "", true).probe(bg)
			wantBothRanges(t, err)
		})
	}
	t.Run("health json", func(t *testing.T) {
		p := newProbeSrv(t, jsonBody(`{"healthy":true,"version":"1.18.32"}`), status(500, ""))
		_, err := probeAdapter(t, p.URL, "", true).probe(bg)
		wantBothRanges(t, err)
		if !strings.Contains(err.Error(), "1.18.32") {
			t.Errorf("error %q lacks the version", err)
		}
	})
}

func TestProbeNotOpenCode(t *testing.T) {
	for name, info := range map[string]http.HandlerFunc{
		"info 404":      status(404, "secret-body"),
		"info html":     htmlBody,
		"info 500":      status(500, "secret-body"),
		"info no field": jsonBody(`{"pid":1}`),
	} {
		t.Run(name, func(t *testing.T) {
			p := newProbeSrv(t, htmlBody, info)
			_, err := probeAdapter(t, p.URL, "", true).probe(bg)
			wantBothRanges(t, err)
			for _, leak := range []string{"secret-body", "secret-html"} {
				if strings.Contains(err.Error(), leak) {
					t.Errorf("error echoes a response body: %v", err)
				}
			}
		})
	}
}

func TestProbeHealth500FallsToInfo(t *testing.T) {
	p := newProbeSrv(t, status(500, "x"), infoVersion("2.0.29"))
	be, err := probeAdapter(t, p.URL, "", true).probe(bg)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := be.(v2); !ok {
		t.Fatalf("backend = %T, want v2", be)
	}
	if n := p.infoHits.Load(); n != 1 {
		t.Errorf("/api/info called %d times, want 1", n)
	}
}

func TestProbeTransportErrorPassthrough(t *testing.T) {
	p := newProbeSrv(t, htmlBody, infoVersion("2.0.29"))
	addr := p.URL
	p.Close()
	_, err := probeAdapter(t, addr, "", true).probe(bg)
	var ue *url.Error
	if !errors.As(err, &ue) {
		t.Fatalf("err = %v, want a *url.Error passed through", err)
	}
	if strings.Contains(err.Error(), "supported versions") {
		t.Errorf("transport error was turned into a refusal: %v", err)
	}
}

func TestProbeHealthTransportErrorNeverTriesInfo(t *testing.T) {
	var srv *probeSrv
	srv = newProbeSrv(t, func(w http.ResponseWriter, r *http.Request) {
		srv.CloseClientConnections()
	}, infoVersion("2.0.29"))
	be, err := probeAdapter(t, srv.URL, "", true).probe(bg)
	if err == nil || be != nil || strings.Contains(err.Error(), "supported versions") {
		t.Fatalf("be=%v err=%v, want the health transport error unchanged", be, err)
	}
	if n := srv.infoHits.Load(); n != 0 {
		t.Errorf("/api/info called %d times after a transport failure", n)
	}
}

func TestProbeInfoTransportErrorPassthrough(t *testing.T) {
	var srv *probeSrv
	srv = newProbeSrv(t, htmlBody, func(w http.ResponseWriter, r *http.Request) {
		srv.CloseClientConnections() // the connection dies mid-probe
	})
	_, err := probeAdapter(t, srv.URL, "", true).probe(bg)
	if err == nil || strings.Contains(err.Error(), "supported versions") {
		t.Fatalf("err = %v, want the transport error unchanged", err)
	}
}

func TestProbeAllowV2OffUnchanged(t *testing.T) {
	t.Run("2.x info server", func(t *testing.T) {
		p := newProbeSrv(t, htmlBody, infoVersion("2.0.29"))
		_, err := probeAdapter(t, p.URL, "", false).probe(bg)
		want := "opencode: GET /global/health did not return OpenCode 1.x health JSON (got text/html), so the server is OpenCode 2.x or not OpenCode; " + unsupported
		if err == nil || err.Error() != want {
			t.Fatalf("err = %v\nwant %s", err, want)
		}
		if n := p.infoHits.Load(); n != 0 {
			t.Errorf("/api/info called %d times with v2 off", n)
		}
	})
	t.Run("2.x health json", func(t *testing.T) {
		p := newProbeSrv(t, jsonBody(`{"healthy":true,"version":"2.0.29"}`), infoVersion("2.0.29"))
		_, err := probeAdapter(t, p.URL, "", false).probe(bg)
		want := `opencode: server version "2.0.29" is not supported; ` + unsupported
		if err == nil || err.Error() != want {
			t.Fatalf("err = %v\nwant %s", err, want)
		}
	})
	t.Run("401 is the plain status error", func(t *testing.T) {
		p := newProbeSrv(t, status(401, ""), infoVersion("2.0.29"))
		_, err := probeAdapter(t, p.URL, "", false).probe(bg)
		if err == nil || err.Error() != "opencode: GET /global/health: status 401" {
			t.Fatalf("err = %v", err)
		}
		if p.infoHits.Load() != 0 {
			t.Error("/api/info called with v2 off")
		}
	})
	t.Run("1.x accepted", func(t *testing.T) {
		p := newProbeSrv(t, jsonBody(`{"healthy":true,"version":"1.18.33"}`), status(500, ""))
		be, err := probeAdapter(t, p.URL, "", false).probe(bg)
		if _, ok := be.(v1); err != nil || !ok {
			t.Fatalf("be=%T err=%v, want v1", be, err)
		}
	})
}

// v2Front serves the given /api/info version and forwards everything else to a v2 stub.
func v2Front(t *testing.T, stub *ocstub.V2, version string) string {
	t.Helper()
	target, _ := url.Parse(stub.URL())
	rp := httputil.NewSingleHostReverseProxy(target)
	rp.FlushInterval = -1
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/info", infoVersion(version))
	mux.Handle("/", rp)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestConnectDispatchesV2WhenAllowed(t *testing.T) {
	for _, v := range []string{"2.0.29", "2.9.0"} {
		t.Run(v, func(t *testing.T) {
			stub := ocstub.NewV2("")
			t.Cleanup(stub.Close)
			a := probeAdapter(t, v2Front(t, stub, v), "", true)
			ctx, cancel := context.WithCancel(bg)
			defer cancel()
			ch, err := a.Connect(ctx)
			if err != nil || ch == nil {
				t.Fatalf("Connect = %v, %v", ch, err)
			}
			if _, ok := a.backend().(v2); !ok {
				t.Errorf("backend = %T, want v2", a.backend())
			}
			if !a.runs {
				t.Error("runs not set for a v2 server")
			}
			if a.idle != idleV2 {
				t.Errorf("idle = %v, want %v", a.idle, idleV2)
			}
		})
	}
}

func TestConnectV1KeepsRunsOff(t *testing.T) {
	stub := ocstub.New("")
	defer stub.Close()
	a := probeAdapter(t, stub.URL(), "", true)
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	if _, err := a.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := a.backend().(v1); !ok || a.runs {
		t.Errorf("backend = %T runs = %v, want v1 and runs off", a.backend(), a.runs)
	}
}

func TestConnectV2RefusedWhenOff(t *testing.T) {
	stub := ocstub.NewV2("")
	defer stub.Close()
	a := probeAdapter(t, stub.URL(), "", false)
	ch, err := a.Connect(bg)
	if err == nil || ch != nil || !strings.Contains(err.Error(), "2.x is not supported") {
		t.Fatalf("Connect = %v, %v", ch, err)
	}
	if _, ok := a.backend().(v1); !ok || a.runs {
		t.Errorf("a refused Connect changed the backend: %T runs=%v", a.backend(), a.runs)
	}
}
