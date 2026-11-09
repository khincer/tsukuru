package events

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"

	"modernc.org/sqlite"
)

// Project is one registered folder. Key is the comparison form of Path (see package projects).
type Project struct {
	ID, Path, Key, Name string
	CreatedAt           time.Time
}

// ErrProjectExists is returned by CreateProject when another project has the same key.
var ErrProjectExists = errors.New("events: project already added")

// The project methods are plain SQL on s.db: no transaction and no Changed wake-up, because
// the table is not part of the event log.

const projectCols = `id, path, path_key, name, created_at`

// CreateProject registers a folder under a new "prj-" id.
func (s *Store) CreateProject(ctx context.Context, path, key, name string) (Project, error) {
	var b [8]byte
	rand.Read(b[:])
	at := s.now().UTC().Format(time.RFC3339)
	p := Project{ID: "prj-" + hex.EncodeToString(b[:]), Path: path, Key: key, Name: name}
	p.CreatedAt, _ = time.Parse(time.RFC3339, at)
	_, err := s.db.ExecContext(ctx, `INSERT INTO projects(`+projectCols+`) VALUES(?,?,?,?,?)`, p.ID, path, key, name, at)
	var se *sqlite.Error
	if errors.As(err, &se) && se.Code() == sqliteConstraintUnique {
		return Project{}, ErrProjectExists
	}
	if err != nil {
		return Project{}, err
	}
	return p, nil
}

// Projects lists every project, oldest first; never nil.
func (s *Store) Projects(ctx context.Context) ([]Project, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+projectCols+` FROM projects ORDER BY created_at, rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Project{}
	for rows.Next() {
		p, err := scanProject(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Project returns one project; false with a nil error when the id is unknown.
func (s *Store) Project(ctx context.Context, id string) (Project, bool, error) {
	p, err := scanProject(s.db.QueryRowContext(ctx, `SELECT `+projectCols+` FROM projects WHERE id=?`, id).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return Project{}, false, nil
	}
	return p, err == nil, err
}

// RenameProject changes a project's name only; false with a nil error when the id is unknown.
func (s *Store) RenameProject(ctx context.Context, id, name string) (Project, bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE projects SET name=? WHERE id=?`, name, id)
	if err != nil {
		return Project{}, false, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return Project{}, false, err
	}
	return s.Project(ctx, id)
}

// DeleteProject removes the registration only; false with a nil error when the id is unknown.
func (s *Store) DeleteProject(ctx context.Context, id string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM projects WHERE id=?`, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func scanProject(scan func(...any) error) (Project, error) {
	var p Project
	var at string
	if err := scan(&p.ID, &p.Path, &p.Key, &p.Name, &at); err != nil {
		return Project{}, err
	}
	t, err := time.Parse(time.RFC3339, at)
	p.CreatedAt = t
	return p, err
}
