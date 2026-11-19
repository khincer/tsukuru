package events

import (
	"errors"
	"path/filepath"
	"regexp"
	"testing"
	"time"
)

var projectID = regexp.MustCompile(`^prj-[0-9a-f]{16}$`)

func mkProject(t *testing.T, s *Store, path, key, name string) Project {
	t.Helper()
	p, err := s.CreateProject(ctx, path, key, name)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestCreateProjectRoundTrip(t *testing.T) {
	s := open(t, ":memory:")
	now := fakeClock(s)
	p := mkProject(t, s, `C:\Work\Tsukuru`, `c:\work\tsukuru`, "Tsukuru")
	if !projectID.MatchString(p.ID) || p.Path != `C:\Work\Tsukuru` || p.Key != `c:\work\tsukuru` || p.Name != "Tsukuru" || !p.CreatedAt.Equal(now.Truncate(time.Second)) {
		t.Fatalf("created %+v", p)
	}
	got, ok, err := s.Project(ctx, p.ID)
	if err != nil || !ok || got != p {
		t.Fatalf("Project(%s) = %+v, %v, %v, want %+v", p.ID, got, ok, err, p)
	}
	list, err := s.Projects(ctx)
	if err != nil || len(list) != 1 || list[0] != p {
		t.Fatalf("Projects = %+v, %v", list, err)
	}
	if _, ok, err := s.Project(ctx, "prj-0000000000000000"); ok || err != nil {
		t.Fatalf("unknown id: %v, %v", ok, err)
	}
}

func TestCreateProjectDuplicateKey(t *testing.T) {
	s := open(t, ":memory:")
	first := mkProject(t, s, `C:\Work\Tsukuru`, `c:\work\tsukuru`, "Tsukuru")
	if _, err := s.CreateProject(ctx, `c:\work\tsukuru`, `c:\work\tsukuru`, "Other"); !errors.Is(err, ErrProjectExists) {
		t.Fatalf("duplicate key: %v, want ErrProjectExists", err)
	}
	list, _ := s.Projects(ctx)
	if len(list) != 1 || list[0] != first {
		t.Fatalf("after the refused duplicate: %+v", list)
	}
}

func TestProjectsOldestFirst(t *testing.T) {
	s := open(t, ":memory:")
	now := fakeClock(s)
	if list, err := s.Projects(ctx); err != nil || list == nil || len(list) != 0 {
		t.Fatalf("empty: %v, %v (never nil)", list, err)
	}
	var want []string
	for i, k := range []string{"/b", "/a", "/c"} {
		*now = now.Add(time.Duration(i) * time.Second)
		want = append(want, mkProject(t, s, k, k, k).ID)
	}
	list, _ := s.Projects(ctx)
	for i, p := range list {
		if p.ID != want[i] {
			t.Fatalf("order %v, want creation order %v", list, want)
		}
	}
}

func TestRenameProject(t *testing.T) {
	s := open(t, ":memory:")
	p := mkProject(t, s, "/w/a", "/w/a", "A")
	got, ok, err := s.RenameProject(ctx, p.ID, "Renamed")
	if err != nil || !ok || got.Name != "Renamed" || got.Path != p.Path || got.Key != p.Key || got.ID != p.ID {
		t.Fatalf("rename: %+v, %v, %v", got, ok, err)
	}
	if back, _, _ := s.Project(ctx, p.ID); back.Name != "Renamed" {
		t.Fatalf("not stored: %+v", back)
	}
	if _, ok, err := s.RenameProject(ctx, "prj-0000000000000000", "x"); ok || err != nil {
		t.Fatalf("unknown id: %v, %v", ok, err)
	}
}

func TestDeleteProject(t *testing.T) {
	s := open(t, ":memory:")
	p := mkProject(t, s, "/w/a", "/w/a", "A")
	head, _ := s.Head(ctx)
	if ok, err := s.DeleteProject(ctx, p.ID); !ok || err != nil {
		t.Fatalf("delete: %v, %v", ok, err)
	}
	if _, ok, _ := s.Project(ctx, p.ID); ok {
		t.Fatal("still there")
	}
	if ok, err := s.DeleteProject(ctx, p.ID); ok || err != nil {
		t.Fatalf("second delete: %v, %v", ok, err)
	}
	if after, _ := s.Head(ctx); after != head {
		t.Fatalf("the log moved: %d to %d", head, after)
	}
	// the key is free again
	mkProject(t, s, "/w/a", "/w/a", "A")
}

func TestMigration009OnExistingLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v8.db")
	s := open(t, path)
	if _, err := s.Append(ctx, nil, Event{TS: "t", Type: "x", SessionID: "s1", Payload: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DROP TABLE projects; PRAGMA user_version = 8`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s = open(t, path)
	if v := userVersion(t, s); v != schemaVersion {
		t.Fatalf("user_version = %d, want %d", v, schemaVersion)
	}
	if !hasObject(t, s, "projects") {
		t.Fatal("009 did not create projects")
	}
	if got, err := s.Read(ctx, 0); err != nil || len(got) != 1 {
		t.Fatalf("old rows after 008 to 009: %v %v", got, err)
	}
}
