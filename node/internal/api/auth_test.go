package api

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tsukuru/node/internal/events"
)

// credRig is a Creds over a real file store, with captured logs and a settable clock.
type credRig struct {
	t    *testing.T
	st   *events.Store
	c    *Creds
	logs *bytes.Buffer
	path string
	clk  atomic.Int64 // unix ms
}

func newCredRig(t *testing.T) *credRig {
	t.Helper()
	g := &credRig{t: t, logs: &bytes.Buffer{}, path: filepath.Join(t.TempDir(), "n.db")}
	g.clk.Store(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli())
	g.open()
	return g
}

func (g *credRig) open() {
	st, err := events.Open(g.path)
	if err != nil {
		g.t.Fatal(err)
	}
	g.t.Cleanup(func() { st.Close() })
	g.st = st
	g.c, err = NewCreds(context.Background(), st, slog.New(slog.NewTextHandler(g.logs, nil)))
	if err != nil {
		g.t.Fatal(err)
	}
	g.c.now = func() time.Time { return time.UnixMilli(g.clk.Load()) }
	g.c.Mint() // the rig owns the mint instant
}

func (g *credRig) exchange(code string) (id, cred string, ok bool) {
	g.t.Helper()
	id, cred, ok, err := g.c.exchange(context.Background(), code, "Laptop")
	if err != nil {
		g.t.Fatal(err)
	}
	return
}

// advance moves the rig clock by d, which the mint and TTL tests measure against.
func (g *credRig) advance(d time.Duration) { g.clk.Add(d.Milliseconds()) }

func (g *credRig) active() []events.Credential {
	g.t.Helper()
	a, err := g.st.ActiveCredentials(context.Background())
	if err != nil {
		g.t.Fatal(err)
	}
	return a
}

var codeRe = regexp.MustCompile(`^[A-HJKMNP-TV-Z2-9]{8}$`)

func TestCodeShapeAndRendering(t *testing.T) {
	a, b := newCredRig(t), newCredRig(t)
	if !codeRe.MatchString(a.c.Code()) {
		t.Fatalf("code %q is not 8 chars of the pairing alphabet", a.c.Code())
	}
	if a.c.Code() != a.c.Code() || a.c.Code() == b.c.Code() {
		t.Fatal("Code() must be stable and differ between Creds")
	}
	for _, f := range []string{"%v", "%+v", "%#v", "%s"} {
		if s := fmt.Sprintf(f, a.c); strings.Contains(s, a.c.Code()) || !strings.Contains(s, "***") {
			t.Fatalf("%s renders %q", f, s)
		}
	}
	if s := fmt.Sprint(a.c.LogValue()); strings.Contains(s, a.c.Code()) {
		t.Fatalf("LogValue leaks: %q", s)
	}
}

func TestExchangeNormalizes(t *testing.T) {
	for _, tt := range []struct {
		name string
		form func(string) string
	}{
		{"lowercase", strings.ToLower},
		{"padded", func(c string) string { return " " + c[:4] + "-" + c[4:] + " " }},
		{"interior space", func(c string) string { return c[:4] + " " + c[4:] }},
		{"hyphen", func(c string) string { return c[:4] + "-" + c[4:] }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			g := newCredRig(t)
			if _, _, ok := g.exchange(tt.form(g.c.Code())); !ok {
				t.Fatalf("%q rejected", tt.form(g.c.Code()))
			}
		})
	}
	t.Run("normalized mismatch burns one", func(t *testing.T) {
		g := newCredRig(t)
		if _, _, ok := g.exchange("aaaaaaaa"); ok {
			t.Fatal("AAAAAAAA accepted")
		}
		if g.c.attempts != 1 {
			t.Fatalf("attempts %d, want 1", g.c.attempts)
		}
	})
}

func TestExchangeTTL(t *testing.T) {
	t.Run("just before expiry", func(t *testing.T) {
		g := newCredRig(t)
		g.advance(14*time.Minute + 59*time.Second + 999*time.Millisecond)
		if _, _, ok := g.exchange(g.c.Code()); !ok {
			t.Fatal("code rejected 1ms before its TTL")
		}
	})
	for _, name := range []string{"at expiry", "at expiry with zero attempts"} {
		t.Run(name, func(t *testing.T) {
			g := newCredRig(t)
			g.advance(15 * time.Minute)
			if _, _, ok := g.exchange(g.c.Code()); ok {
				t.Fatal("expired code accepted")
			}
			if rows := g.active(); len(rows) != 0 {
				t.Fatalf("%d rows, want 0", len(rows))
			}
		})
	}
	t.Run("re-mint resets the window", func(t *testing.T) {
		g := newCredRig(t)
		old := g.c.Code()
		g.advance(10 * time.Minute)
		fresh := g.c.Mint()
		if _, _, ok := g.exchange(old); ok {
			t.Fatal("replaced code accepted")
		}
		g.advance(14*time.Minute + 59*time.Second + 999*time.Millisecond)
		if _, _, ok := g.exchange(fresh); !ok {
			t.Fatal("re-minted code rejected 1ms before its TTL")
		}
	})
	t.Run("re-minted code dies at its own expiry", func(t *testing.T) {
		g := newCredRig(t)
		g.advance(10 * time.Minute)
		fresh := g.c.Mint()
		g.advance(15 * time.Minute)
		if _, _, ok := g.exchange(fresh); ok {
			t.Fatal("expired re-minted code accepted")
		}
	})
}

func TestExchangeAttemptCap(t *testing.T) {
	burn := func(g *credRig, n int) {
		for range n {
			if _, _, ok := g.exchange("nope"); ok {
				t.Fatal("wrong code accepted")
			}
		}
	}
	t.Run("correct code as the tenth attempt", func(t *testing.T) {
		g := newCredRig(t)
		burn(g, 9)
		if _, _, ok := g.exchange(g.c.Code()); !ok {
			t.Fatal("correct code rejected at the tenth attempt")
		}
	})
	t.Run("correct code as the eleventh attempt", func(t *testing.T) {
		g := newCredRig(t)
		burn(g, 10)
		if _, _, ok := g.exchange(g.c.Code()); ok {
			t.Fatal("capped code accepted")
		}
		if g.c.attempts != 10 {
			t.Fatalf("attempts %d, want 10", g.c.attempts)
		}
	})
	t.Run("stale guess burns the fresh budget", func(t *testing.T) {
		g := newCredRig(t)
		old := g.c.Code()
		fresh := g.c.Mint()
		if _, _, ok := g.exchange(old); ok {
			t.Fatal("replaced code accepted")
		}
		burn(g, 9)
		if _, _, ok := g.exchange(fresh); ok {
			t.Fatal("capped re-minted code accepted")
		}
	})
}

func TestMintReplaces(t *testing.T) {
	t.Run("old dies and new pairs", func(t *testing.T) {
		g := newCredRig(t)
		old := g.c.Code()
		fresh := g.c.Mint()
		if fresh == old || !codeRe.MatchString(fresh) {
			t.Fatalf("mint %q from %q", fresh, old)
		}
		if _, _, ok := g.exchange(old); ok {
			t.Fatal("replaced code accepted")
		}
		if _, _, ok := g.exchange(fresh); !ok {
			t.Fatal("fresh code rejected")
		}
	})
	t.Run("mint restores the attempt budget", func(t *testing.T) {
		g := newCredRig(t)
		for range 9 {
			g.exchange("nope")
		}
		fresh := g.c.Mint()
		if g.c.attempts != 0 {
			t.Fatalf("attempts %d after mint, want 0", g.c.attempts)
		}
		for range 9 {
			g.exchange("nope")
		}
		if _, _, ok := g.exchange(fresh); !ok {
			t.Fatal("correct code rejected after a mint reset the budget")
		}
	})
}

func TestExchange(t *testing.T) {
	g := newCredRig(t)
	for i := 0; i < 3; i++ {
		if _, _, ok := g.exchange("wrong-code"); ok {
			t.Fatal("wrong code accepted")
		}
	}
	id, cred, ok := g.exchange(g.c.Code())
	if !ok || len(cred) != 43 || id == "" {
		t.Fatalf("valid code after wrong ones: id %q cred %q ok %v", id, cred, ok)
	}
	rows := g.active()
	if len(rows) != 1 || rows[0].ID != id || rows[0].Name != "Laptop" || rows[0].Hash != hashOf(cred) || rows[0].LastUsedAt != nil {
		t.Fatalf("stored rows: %+v", rows)
	}
	if e, ok := g.c.lookup(cred); !ok || e.id != id {
		t.Fatal("returned credential must be found")
	}
	if _, ok := g.c.lookup("nope"); ok {
		t.Fatal("unknown credential found")
	}
	if _, _, ok := g.exchange(g.c.Code()); ok || len(g.active()) != 1 {
		t.Fatal("second use of the code must fail without a new row")
	}
	if b, _ := os.ReadFile(g.path); bytes.Contains(b, []byte(g.c.Code())) || bytes.Contains(b, []byte(cred)) {
		t.Fatal("code or credential found in the database file")
	}
}

func TestFailedInsertDoesNotBurnCode(t *testing.T) {
	g := newCredRig(t)
	g.st.Close()
	if _, _, ok, err := g.c.exchange(context.Background(), g.c.Code(), "x"); ok || err == nil {
		t.Fatalf("closed store: ok %v err %v, want an error", ok, err)
	}
	if g.c.used || len(g.c.byHash) != 0 {
		t.Fatal("a failed insert burned the code or cached a credential")
	}
}

func TestExchangeOneWinner(t *testing.T) {
	g := newCredRig(t)
	var wins atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, _, ok, err := g.c.exchange(context.Background(), g.c.Code(), "n"); err == nil && ok {
				wins.Add(1)
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 1 || len(g.active()) != 1 {
		t.Fatalf("%d winners, %d rows, want 1 and 1", wins.Load(), len(g.active()))
	}
}

func TestReloadAndNewCode(t *testing.T) {
	g := newCredRig(t)
	_, keep, _ := g.exchange(g.c.Code())
	old := g.c.Code()
	_, err := g.st.CreateCredential(context.Background(), "gone", hashOf("revoked-secret"))
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", g.path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE credential SET revoked_at=1 WHERE name='gone'`); err != nil {
		t.Fatal(err)
	}
	g.open() // a restart on the same database
	if _, ok := g.c.lookup(keep); !ok {
		t.Fatal("active credential lost on restart")
	}
	if _, ok := g.c.lookup("revoked-secret"); ok {
		t.Fatal("revoked credential loaded")
	}
	if g.c.Code() == old {
		t.Fatal("restart must issue a new code")
	}
	if _, _, ok := g.exchange(old); ok {
		t.Fatal("old code accepted after restart")
	}
}

func TestTouchThrottle(t *testing.T) {
	g := newCredRig(t)
	_, cred, _ := g.exchange(g.c.Code())
	e, _ := g.c.lookup(cred)
	t0 := g.clk.Load()
	ctx := context.Background()
	lastUsed := func() int64 { return g.active()[0].LastUsedAt.UnixMilli() }
	g.c.touch(ctx, e)
	g.clk.Add(30_000)
	g.c.touch(ctx, e)
	if lastUsed() != t0 {
		t.Fatalf("second touch within 60s wrote: %d, want %d", lastUsed(), t0)
	}
	g.clk.Add(31_000)
	g.c.touch(ctx, e)
	if lastUsed() != t0+61_000 {
		t.Fatalf("touch after 61s did not write: %d", lastUsed())
	}
}

func TestTouchFailureLoggedWithoutSecret(t *testing.T) {
	g := newCredRig(t)
	_, cred, _ := g.exchange(g.c.Code())
	e, _ := g.c.lookup(cred)
	g.st.Close()
	g.c.touch(context.Background(), e) // must neither panic nor fail
	if l := g.logs.String(); !strings.Contains(l, "credential touch failed") || strings.Contains(l, cred) || strings.Contains(l, g.c.Code()) {
		t.Fatalf("log %q", l)
	}
}

func TestCredIDDefaultsToStatic(t *testing.T) {
	if credID(context.Background()) != "" || credID(context.WithValue(context.Background(), credKey{}, "abc")) != "abc" {
		t.Fatal("credID")
	}
}
