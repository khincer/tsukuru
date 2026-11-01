package events

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func hashOf(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func TestCredentialRoundtrip(t *testing.T) {
	s := open(t, ":memory:")
	now := fakeClock(s)
	c, err := s.CreateCredential(ctx, "Laptop", hashOf("secret-a"))
	if err != nil {
		t.Fatal(err)
	}
	if c.ID == "" || c.Name != "Laptop" || c.Hash != hashOf("secret-a") || !c.CreatedAt.Equal(*now) || c.LastUsedAt != nil || c.RevokedAt != nil {
		t.Fatalf("created %+v", c)
	}
	got, err := s.ActiveCredentials(ctx)
	if err != nil || len(got) != 1 || got[0].ID != c.ID || got[0].Name != "Laptop" || got[0].Hash != c.Hash || !got[0].CreatedAt.Equal(*now) {
		t.Fatalf("active %+v %v", got, err)
	}
	if _, err := s.CreateCredential(ctx, "Dup", hashOf("secret-a")); err == nil {
		t.Fatal("duplicate hash accepted")
	}
}

func TestActiveCredentialsSkipsRevoked(t *testing.T) {
	s := open(t, ":memory:")
	a, _ := s.CreateCredential(ctx, "A", hashOf("a"))
	b, _ := s.CreateCredential(ctx, "B", hashOf("b"))
	if _, err := s.db.Exec(`UPDATE credential SET revoked_at=5 WHERE id=?`, b.ID); err != nil {
		t.Fatal(err)
	}
	got, err := s.ActiveCredentials(ctx)
	if err != nil || len(got) != 1 || got[0].ID != a.ID {
		t.Fatalf("active %+v %v", got, err)
	}
	if empty, err := open(t, ":memory:").ActiveCredentials(ctx); err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("empty: %v %v", empty, err)
	}
}

func TestTouchCredential(t *testing.T) {
	s := open(t, ":memory:")
	c, _ := s.CreateCredential(ctx, "A", hashOf("a"))
	at := time.UnixMilli(1_800_000_000_123)
	if err := s.TouchCredential(ctx, c.ID, at); err != nil {
		t.Fatal(err)
	}
	got, _ := s.ActiveCredentials(ctx)
	if len(got) != 1 || got[0].LastUsedAt == nil || !got[0].LastUsedAt.Equal(at) {
		t.Fatalf("after touch %+v", got)
	}
}

// No Begin, no Changed, no events row: the credential store is plain SQL beside the log.
func TestCredentialStoreStaysOutOfTheLog(t *testing.T) {
	s := open(t, ":memory:")
	add(t, s, 2)
	ch := s.Changed()
	head, _ := s.Head(ctx)
	c, err := s.CreateCredential(ctx, "A", hashOf("a"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ActiveCredentials(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.TouchCredential(ctx, c.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	if fired(ch) {
		t.Fatal("credential store fired Changed")
	}
	if h, _ := s.Head(ctx); h != head {
		t.Fatalf("head %d -> %d", head, h)
	}
	var n int
	s.db.QueryRow(`SELECT count(*) FROM events`).Scan(&n)
	if n != 2 {
		t.Fatalf("events rows %d, want 2", n)
	}
}

// Only the hash reaches the file; the plaintext credential never does.
func TestCredentialPlaintextNeverStored(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.db")
	s := open(t, path)
	const secret = "PLAINTEXT-CREDENTIAL-0123456789abcdefghijklmnopq"
	if _, err := s.CreateCredential(ctx, "A", hashOf(secret)); err != nil {
		t.Fatal(err)
	}
	s.Close()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(secret)) {
		t.Fatal("plaintext credential found in the database file")
	}
	if !bytes.Contains(raw, []byte(hashOf(secret))) {
		t.Fatal("hash missing from the database file")
	}
}

func TestListCredentialsIncludesRevokedInOrder(t *testing.T) {
	s := open(t, ":memory:")
	now := fakeClock(s)
	if empty, err := s.ListCredentials(ctx); err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("empty: %v %v", empty, err)
	}
	a, _ := s.CreateCredential(ctx, "A", hashOf("a"))
	*now = now.Add(time.Second)
	b, _ := s.CreateCredential(ctx, "B", hashOf("b"))
	at := time.UnixMilli(1_800_000_000_000)
	if err := s.TouchCredential(ctx, a.ID, at); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RevokeCredential(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListCredentials(ctx)
	if err != nil || len(got) != 2 || got[0].ID != a.ID || got[1].ID != b.ID {
		t.Fatalf("list %+v %v", got, err)
	}
	if got[0].LastUsedAt == nil || !got[0].LastUsedAt.Equal(at) || got[0].RevokedAt != nil {
		t.Fatalf("A %+v", got[0])
	}
	if got[1].LastUsedAt != nil || got[1].RevokedAt == nil || !got[1].RevokedAt.Equal(*now) || got[1].Hash != hashOf("b") {
		t.Fatalf("B %+v", got[1])
	}
}

func TestRevokeCredential(t *testing.T) {
	s := open(t, ":memory:")
	now := fakeClock(s)
	c, _ := s.CreateCredential(ctx, "A", hashOf("a"))
	first := *now
	if found, err := s.RevokeCredential(ctx, c.ID); err != nil || !found {
		t.Fatalf("revoke: %v %v", found, err)
	}
	*now = now.Add(time.Hour)
	if found, err := s.RevokeCredential(ctx, c.ID); err != nil || !found {
		t.Fatalf("repeat: %v %v", found, err)
	}
	got, _ := s.ListCredentials(ctx)
	if len(got) != 1 || got[0].RevokedAt == nil || !got[0].RevokedAt.Equal(first) {
		t.Fatalf("revoked_at must stay the first one: %+v", got)
	}
	if act, _ := s.ActiveCredentials(ctx); len(act) != 0 {
		t.Fatalf("revoked still active: %+v", act)
	}
	if found, err := s.RevokeCredential(ctx, "nope"); err != nil || found {
		t.Fatalf("unknown: %v %v", found, err)
	}
	s.Close()
	if _, err := s.RevokeCredential(ctx, c.ID); err == nil {
		t.Fatal("closed store: want error")
	}
}

func TestListAndRevokeStayOutOfTheLog(t *testing.T) {
	s := open(t, ":memory:")
	add(t, s, 2)
	c, _ := s.CreateCredential(ctx, "A", hashOf("a"))
	ch := s.Changed()
	head, _ := s.Head(ctx)
	s.ListCredentials(ctx)
	s.RevokeCredential(ctx, c.ID)
	s.RevokeCredential(ctx, "nope")
	if fired(ch) {
		t.Fatal("list/revoke fired Changed")
	}
	if h, _ := s.Head(ctx); h != head {
		t.Fatalf("head %d -> %d", head, h)
	}
	var n int
	s.db.QueryRow(`SELECT count(*) FROM events`).Scan(&n)
	if n != 2 {
		t.Fatalf("events rows %d, want 2", n)
	}
}

// A transaction cannot be told from a plain statement on the single connection, so pin the
// source: credentials.go never uses the event-log transaction (Store.Begin / Store.Commit) and
// never wakes Changed waiters. RevokeCredential's own db.BeginTx, which also drops the push
// token atomically, is not the event-log one.
func TestCredentialsSourceHasNoTxNorFire(t *testing.T) {
	src, err := os.ReadFile("credentials.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"s.Begin(", ".fire(", "s.Commit("} {
		if bytes.Contains(src, []byte(bad)) {
			t.Errorf("credentials.go contains %q", bad)
		}
	}
}
