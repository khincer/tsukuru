package events

import (
	"path/filepath"
	"reflect"
	"testing"
)

const (
	tokA = "ExponentPushToken[aaaaaaaaaaaaaaaaaaaaaa]"
	tokB = "ExponentPushToken[bbbbbbbbbbbbbbbbbbbbbb]"
	tokC = "ExpoPushToken[cccccccccccccccccccccc]"
)

func pushRows(t *testing.T, s *Store) map[string]string {
	t.Helper()
	rows, err := s.db.Query(`SELECT credential_id, token FROM push_token`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, tok string
		if err := rows.Scan(&id, &tok); err != nil {
			t.Fatal(err)
		}
		out[id] = tok
	}
	return out
}

func mkCred(t *testing.T, s *Store, name string) string {
	t.Helper()
	c, err := s.CreateCredential(ctx, name, hashOf(name))
	if err != nil {
		t.Fatal(err)
	}
	return c.ID
}

func TestPutPushTokenReplacesPerCredential(t *testing.T) {
	s := open(t, ":memory:")
	a := mkCred(t, s, "A")
	if err := s.PutPushToken(ctx, a, tokA); err != nil {
		t.Fatal(err)
	}
	if err := s.PutPushToken(ctx, a, tokB); err != nil {
		t.Fatal(err)
	}
	if got, want := pushRows(t, s), map[string]string{a: tokB}; !reflect.DeepEqual(got, want) {
		t.Fatalf("rows %v, want %v", got, want)
	}
}

func TestPutPushTokenMovesAcrossCredentials(t *testing.T) {
	s := open(t, ":memory:")
	a, b := mkCred(t, s, "A"), mkCred(t, s, "B")
	if err := s.PutPushToken(ctx, a, tokA); err != nil {
		t.Fatal(err)
	}
	if err := s.PutPushToken(ctx, b, tokA); err != nil { // a re-paired phone
		t.Fatal(err)
	}
	if got, want := pushRows(t, s), map[string]string{b: tokA}; !reflect.DeepEqual(got, want) {
		t.Fatalf("rows %v, want the token moved to B: %v", got, want)
	}
}

func TestPutPushTokenIgnoresRevokedCredential(t *testing.T) {
	s := open(t, ":memory:")
	a := mkCred(t, s, "A")
	if _, err := s.RevokeCredential(ctx, a); err != nil {
		t.Fatal(err)
	}
	if err := s.PutPushToken(ctx, a, tokA); err != nil {
		t.Fatal(err)
	}
	if got := pushRows(t, s); len(got) != 0 {
		t.Fatalf("a revoked credential stored %v", got)
	}
}

func TestDeletePushTokenIdempotent(t *testing.T) {
	s := open(t, ":memory:")
	a := mkCred(t, s, "A")
	if err := s.PutPushToken(ctx, a, tokA); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := s.DeletePushToken(ctx, a); err != nil {
			t.Fatalf("delete #%d: %v", i, err)
		}
	}
	if got := pushRows(t, s); len(got) != 0 {
		t.Fatalf("rows %v", got)
	}
}

func TestDeletePushTokenByValue(t *testing.T) {
	s := open(t, ":memory:")
	a, b := mkCred(t, s, "A"), mkCred(t, s, "B")
	s.PutPushToken(ctx, a, tokA)
	s.PutPushToken(ctx, b, tokB)
	for i := 0; i < 2; i++ {
		if err := s.DeletePushTokenByValue(ctx, tokA); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := pushRows(t, s), map[string]string{b: tokB}; !reflect.DeepEqual(got, want) {
		t.Fatalf("rows %v, want %v", got, want)
	}
}

func TestActivePushTokensExcludesRevoked(t *testing.T) {
	s := open(t, ":memory:")
	a, b, c := mkCred(t, s, "A"), mkCred(t, s, "B"), mkCred(t, s, "C")
	s.PutPushToken(ctx, a, tokA)
	s.PutPushToken(ctx, b, tokB)
	_ = c // an active credential without a token
	// a stale row for a revoked credential (written behind the API) must not be addressed
	if _, err := s.db.Exec(`UPDATE credential SET revoked_at=5 WHERE id=?`, b); err != nil {
		t.Fatal(err)
	}
	got, err := s.ActivePushTokens(ctx)
	if err != nil || !reflect.DeepEqual(got, []string{tokA}) {
		t.Fatalf("active %v %v, want only %s", got, err, tokA)
	}
	if empty, err := open(t, ":memory:").ActivePushTokens(ctx); err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("empty: %v %v", empty, err)
	}
}

func TestRevokeDeletesPushToken(t *testing.T) {
	s := open(t, ":memory:")
	a, b := mkCred(t, s, "A"), mkCred(t, s, "B")
	s.PutPushToken(ctx, a, tokA)
	s.PutPushToken(ctx, b, tokB)
	if found, err := s.RevokeCredential(ctx, a); err != nil || !found {
		t.Fatalf("revoke: %v %v", found, err)
	}
	if got, want := pushRows(t, s), map[string]string{b: tokB}; !reflect.DeepEqual(got, want) {
		t.Fatalf("rows %v, want only B's", got)
	}
	// an already-revoked id still cleans a stale row (DC-4)
	if _, err := s.db.Exec(`INSERT INTO push_token(credential_id,token,ts) VALUES(?,?,1)`, a, tokC); err != nil {
		t.Fatal(err)
	}
	if found, err := s.RevokeCredential(ctx, a); err != nil || !found {
		t.Fatalf("second revoke: %v %v", found, err)
	}
	if got := pushRows(t, s); len(got) != 1 {
		t.Fatalf("stale row survived the repeat revoke: %v", got)
	}
	if found, err := s.RevokeCredential(ctx, "nope"); err != nil || found {
		t.Fatalf("unknown id: %v %v", found, err)
	}
}

func TestCredentialsReportPush(t *testing.T) {
	s := open(t, ":memory:")
	a, b := mkCred(t, s, "A"), mkCred(t, s, "B")
	s.PutPushToken(ctx, a, tokA)
	list, err := s.ListCredentials(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("%v %v", list, err)
	}
	for _, c := range list {
		if c.HasPush != (c.ID == a) {
			t.Errorf("HasPush on %s (a=%s, b=%s) = %v", c.ID, a, b, c.HasPush)
		}
	}
}

func TestMigration007KeepsData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v6.db")
	s := open(t, path)
	id := mkCred(t, s, "A")
	if _, err := s.db.Exec(`DROP TABLE projects; DROP TABLE push_token; ALTER TABLE events DROP COLUMN provider; PRAGMA user_version = 6`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s = open(t, path)
	if v := userVersion(t, s); v != schemaVersion {
		t.Fatalf("user_version = %d, want %d", v, schemaVersion)
	}
	if !hasObject(t, s, "push_token") {
		t.Fatal("007 did not create push_token")
	}
	if list, err := s.ListCredentials(ctx); err != nil || len(list) != 1 || list[0].ID != id {
		t.Fatalf("credentials after 006 to 007: %v %v", list, err)
	}
}
