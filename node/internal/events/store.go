// Package events is the append-only SQLite event log (single source of truth).
package events

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"modernc.org/sqlite"
)

// ErrUnique is returned (wrapped, use errors.Is) when an append violates a UNIQUE index.
var ErrUnique = errors.New("events: unique constraint")

const sqliteConstraintUnique = 2067 // SQLITE_CONSTRAINT_UNIQUE extended result code

//go:embed migrations/*.sql
var migrations embed.FS

// Event is one log row. Empty string / zero fields are stored as NULL.
type Event struct {
	Seq           int64           `json:"seq"`
	TS            string          `json:"ts"`
	Type          string          `json:"type"`
	ProjectID     string          `json:"project_id,omitempty"`
	SessionID     string          `json:"session_id,omitempty"`
	CorrelationID string          `json:"correlation_id,omitempty"`
	CausationID   int64           `json:"causation_id,omitempty"`
	Payload       json.RawMessage `json:"payload"`
}

type Store struct{ db *sql.DB }

// Open opens (and migrates) the database at path.
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // serializes writers; the approval race relies on it
	s := &Store{db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

// Begin starts a transaction to pass to Append. With one connection, do not
// call other Store methods until it is committed or rolled back.
func (s *Store) Begin(ctx context.Context) (*sql.Tx, error) { return s.db.BeginTx(ctx, nil) }

// migrate applies each NNN_*.sql above PRAGMA user_version, one tx per file.
func (s *Store) migrate() error {
	files, err := migrations.ReadDir("migrations")
	if err != nil {
		return err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Name() < files[j].Name() })
	var cur int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&cur); err != nil {
		return err
	}
	for _, f := range files {
		n, err := strconv.Atoi(strings.SplitN(f.Name(), "_", 2)[0])
		if err != nil {
			return fmt.Errorf("bad migration name %s", f.Name())
		}
		if n <= cur {
			continue
		}
		body, _ := migrations.ReadFile("migrations/" + f.Name())
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(string(body)); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %s: %w", f.Name(), err)
		}
		if _, err := tx.Exec(`PRAGMA user_version = ` + strconv.Itoa(n)); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// Append inserts e and returns its seq. tx may be nil.
func (s *Store) Append(ctx context.Context, tx *sql.Tx, e Event) (int64, error) {
	const q = `INSERT INTO events(ts,type,project_id,session_id,correlation_id,causation_id,payload)
VALUES(?,?,NULLIF(?,''),NULLIF(?,''),NULLIF(?,''),NULLIF(?,0),?)`
	args := []any{e.TS, e.Type, e.ProjectID, e.SessionID, e.CorrelationID, e.CausationID, string(e.Payload)}
	var res sql.Result
	var err error
	if tx != nil {
		res, err = tx.ExecContext(ctx, q, args...)
	} else {
		res, err = s.db.ExecContext(ctx, q, args...)
	}
	var se *sqlite.Error
	if errors.As(err, &se) && se.Code() == sqliteConstraintUnique {
		return 0, fmt.Errorf("%w: %w", ErrUnique, err)
	}
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// Read returns events with seq > fromSeq, ascending; never a nil slice.
func (s *Store) Read(ctx context.Context, fromSeq int64) ([]Event, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT seq,ts,type,COALESCE(project_id,''),COALESCE(session_id,''),
COALESCE(correlation_id,''),COALESCE(causation_id,0),payload FROM events WHERE seq>? ORDER BY seq`, fromSeq)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var e Event
		var p string
		if err := rows.Scan(&e.Seq, &e.TS, &e.Type, &e.ProjectID, &e.SessionID, &e.CorrelationID, &e.CausationID, &p); err != nil {
			return nil, err
		}
		e.Payload = json.RawMessage(p)
		out = append(out, e)
	}
	return out, rows.Err()
}

const cols = `seq,ts,type,COALESCE(project_id,''),COALESCE(session_id,''),COALESCE(correlation_id,''),COALESCE(causation_id,0),payload`

func scan(r *sql.Row) (e Event, ok bool, err error) {
	var p string
	err = r.Scan(&e.Seq, &e.TS, &e.Type, &e.ProjectID, &e.SessionID, &e.CorrelationID, &e.CausationID, &p)
	if err == sql.ErrNoRows {
		return e, false, nil
	}
	e.Payload = json.RawMessage(p)
	return e, err == nil, err
}

// Latest returns the newest transition event of cmdID.
func (s *Store) Latest(ctx context.Context, cmdID string) (Event, bool, error) {
	return scan(s.db.QueryRowContext(ctx, `SELECT `+cols+` FROM events
WHERE type='command.transitioned' AND correlation_id=? ORDER BY seq DESC LIMIT 1`, cmdID))
}

// FindByPermission returns the newest event of a type that carries permissionID.
func (s *Store) FindByPermission(ctx context.Context, typ, permissionID string) (Event, bool, error) {
	return scan(s.db.QueryRowContext(ctx, `SELECT `+cols+` FROM events
WHERE type=? AND json_extract(payload,'$.permission_id')=? ORDER BY seq DESC LIMIT 1`, typ, permissionID))
}

// LatestState returns the state of the newest transition of cmdID ("" if none).
func (s *Store) LatestState(ctx context.Context, cmdID string) (string, error) {
	e, ok, err := s.Latest(ctx, cmdID)
	if !ok || err != nil {
		return "", err
	}
	var p struct{ State string }
	return p.State, json.Unmarshal(e.Payload, &p)
}

// OpenCommandForSession returns the newest non-terminal command of a session.
func (s *Store) OpenCommandForSession(ctx context.Context, sessionID string) (string, bool, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT correlation_id FROM events e
WHERE type='command.transitioned' AND session_id=?
AND seq=(SELECT max(seq) FROM events WHERE correlation_id=e.correlation_id)
AND json_extract(payload,'$.state') NOT IN ('SUCCEEDED','REJECTED','CANCELLED','FAILED')
ORDER BY seq DESC LIMIT 1`, sessionID).Scan(&id)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	return id, err == nil, err
}
