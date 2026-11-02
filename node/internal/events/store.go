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
	"sync"
	"time"

	"modernc.org/sqlite"
)

// ErrUnique is returned (wrapped, use errors.Is) when an append violates a UNIQUE index.
// ux_idem_key (migration 003) is the only UNIQUE index that can raise it: two rows may not
// share an idempotency key. Service checks the key under its lock before writing, so under
// Service.mu this error signals a writer bug, never a client race.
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
	Provider      string          `json:"provider,omitempty"`
	Payload       json.RawMessage `json:"payload"`
}

type Store struct {
	db      *sql.DB
	mu      sync.Mutex       // guards changed
	changed chan struct{}    // closed and replaced after every commit
	now     func() time.Time // lease clock; tests replace it
}

// Open opens (and migrates) the database at path.
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // serializes writers; the approval race relies on it
	s := &Store{db: db, changed: make(chan struct{}), now: time.Now}
	// busy_timeout: two Nodes on one file wait for each other's write instead of failing at once.
	if _, err := db.Exec(`PRAGMA busy_timeout=5000`); err != nil {
		db.Close()
		return nil, err
	}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	if err := s.ensureNode(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

// Changed returns a channel closed after the next commit. Take it BEFORE reading
// the log so a commit in between cannot be missed. There is no unsubscribe: a
// waiter that leaves just drops the channel.
func (s *Store) Changed() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.changed
}

func (s *Store) fire() {
	s.mu.Lock()
	close(s.changed)
	s.changed = make(chan struct{})
	s.mu.Unlock()
}

// Commit commits tx and, only on success, wakes Changed waiters.
func (s *Store) Commit(tx *sql.Tx) error {
	if err := tx.Commit(); err != nil {
		return err
	}
	s.fire()
	return nil
}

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
	const q = `INSERT INTO events(ts,type,project_id,session_id,correlation_id,causation_id,provider,payload)
VALUES(?,?,NULLIF(?,''),NULLIF(?,''),NULLIF(?,''),NULLIF(?,0),NULLIF(?,''),?)`
	args := []any{e.TS, e.Type, e.ProjectID, e.SessionID, e.CorrelationID, e.CausationID, e.Provider, string(e.Payload)}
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
	if tx == nil {
		s.fire() // autocommitted; a tx waits for Commit
	}
	return res.LastInsertId()
}

// Read returns events with seq > fromSeq, ascending; never a nil slice.
func (s *Store) Read(ctx context.Context, fromSeq int64) ([]Event, error) {
	return s.ReadN(ctx, fromSeq, 0)
}

// ReadN is Read capped at limit rows; limit <= 0 is unbounded (SQLite LIMIT -1).
func (s *Store) ReadN(ctx context.Context, fromSeq int64, limit int) ([]Event, error) {
	if limit <= 0 {
		limit = -1
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+cols+` FROM events WHERE seq>? ORDER BY seq LIMIT ?`, fromSeq, limit)
	if err != nil {
		return nil, err
	}
	return scanRows(rows)
}

const qByCorr = `SELECT ` + cols + ` FROM events WHERE correlation_id=? AND seq>? ORDER BY seq LIMIT ?`

// ByCorrelation returns the rows of one correlation id (a command id or an op- id) with
// seq > afterSeq, ascending, whatever their type, via ix_corr. limit <= 0 is unbounded as
// in ReadN; never a nil slice.
func (s *Store) ByCorrelation(ctx context.Context, corr string, afterSeq int64, limit int) ([]Event, error) {
	if limit <= 0 {
		limit = -1
	}
	rows, err := s.db.QueryContext(ctx, qByCorr, corr, afterSeq, limit)
	if err != nil {
		return nil, err
	}
	return scanRows(rows)
}

// qTrace selects a command's transition rows and the rows they cite in one statement. A NULL
// causation_id inside the UNION matches no row.
const qTrace = `WITH c AS (SELECT seq, causation_id FROM events WHERE correlation_id=?1 AND type='command.transitioned')
SELECT ` + cols + ` FROM events WHERE seq IN (SELECT seq FROM c UNION SELECT causation_id FROM c) ORDER BY seq`

// CommandTrace returns the command.transitioned rows of cmdID (rows) and the other rows they
// cite as causation_id (causes), both ascending and never nil. It is a single statement, so
// both lists come from one snapshot, and it must be called outside a transaction. The result is
// split with the predicate of the CTE: a row of this command's chain is a row, whatever else
// (another command's transition, a provider or node event) is a cause. An op- id or an unknown id
// yields nothing.
func (s *Store) CommandTrace(ctx context.Context, cmdID string) (rows, causes []Event, err error) {
	r, err := s.db.QueryContext(ctx, qTrace, cmdID)
	if err != nil {
		return nil, nil, err
	}
	all, err := scanRows(r)
	if err != nil {
		return nil, nil, err
	}
	rows, causes = []Event{}, []Event{}
	for _, e := range all {
		if e.Type == "command.transitioned" && e.CorrelationID == cmdID {
			rows = append(rows, e)
		} else {
			causes = append(causes, e)
		}
	}
	return rows, causes, nil
}

// scanRows decodes the cols projection and closes rows; never a nil slice.
func scanRows(rows *sql.Rows) ([]Event, error) {
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var e Event
		var p string
		if err := rows.Scan(&e.Seq, &e.TS, &e.Type, &e.ProjectID, &e.SessionID, &e.CorrelationID, &e.CausationID, &e.Provider, &p); err != nil {
			return nil, err
		}
		e.Payload = json.RawMessage(p)
		out = append(out, e)
	}
	return out, rows.Err()
}

// Head returns the newest seq (0 for an empty log).
func (s *Store) Head(ctx context.Context) (int64, error) {
	var h int64
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(max(seq),0) FROM events`).Scan(&h)
	return h, err
}

const cols = `seq,ts,type,COALESCE(project_id,''),COALESCE(session_id,''),COALESCE(correlation_id,''),COALESCE(causation_id,0),COALESCE(provider,''),payload`

func scan(r *sql.Row) (e Event, ok bool, err error) {
	var p string
	err = r.Scan(&e.Seq, &e.TS, &e.Type, &e.ProjectID, &e.SessionID, &e.CorrelationID, &e.CausationID, &e.Provider, &p)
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

const qByKey = `SELECT ` + cols + ` FROM events WHERE json_extract(payload,'$.idempotency_key')=?`

// FindByIdempotencyKey returns the one row whose payload.idempotency_key equals key (the
// operation's origin row), via ux_idem_key; ok is false, with a nil error, when no row has it.
// Must be called outside a transaction.
func (s *Store) FindByIdempotencyKey(ctx context.Context, key string) (Event, bool, error) {
	return scan(s.db.QueryRowContext(ctx, qByKey, key))
}

// LatestState returns the state of the newest transition of cmdID ("" if none).
func (s *Store) LatestState(ctx context.Context, cmdID string) (string, error) {
	e, ok, err := s.Latest(ctx, cmdID)
	if !ok || err != nil {
		return "", err
	}
	var p struct{ State string }
	// Unmarshal first: Go leaves unspecified whether p.State in a return list is read
	// before or after a call in the same list.
	err = json.Unmarshal(e.Payload, &p)
	return p.State, err
}

// DispatchedCommands returns the newest transition of every command whose own
// newest state is DISPATCHED. Startup recovery reconciles exactly these: a
// command that already left DISPATCHED is settled and must gain no row. Ordered
// by seq; never a nil slice. Must be called outside a transaction.
func (s *Store) DispatchedCommands(ctx context.Context) ([]Event, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+cols+` FROM events e
WHERE type='command.transitioned' AND json_extract(payload,'$.state')='DISPATCHED'
AND seq=(SELECT max(seq) FROM events WHERE type='command.transitioned' AND correlation_id=e.correlation_id)
ORDER BY seq`)
	if err != nil {
		return nil, err
	}
	return scanRows(rows)
}

const qOpenCommandsAny = `SELECT ` + cols + ` FROM events e
WHERE type='command.transitioned'
AND seq=(SELECT max(seq) FROM events WHERE type='command.transitioned' AND correlation_id=e.correlation_id)
AND json_extract(payload,'$.state') NOT IN ('SUCCEEDED','REJECTED','CANCELLED','FAILED')`

const qOpenCommands = qOpenCommandsAny + `
AND session_id=?
ORDER BY seq`

// OpenCommands returns the newest transition of every command of sessionID whose own
// newest state is non-terminal, ordered by that row's seq; never a nil slice. One query,
// no per-command Latest. Must be called outside a transaction.
func (s *Store) OpenCommands(ctx context.Context, sessionID string) ([]Event, error) {
	rows, err := s.db.QueryContext(ctx, qOpenCommands, sessionID)
	if err != nil {
		return nil, err
	}
	return scanRows(rows)
}

// OpenAllCommands is OpenCommands over every session: the newest transition of every command
// whose own newest state is non-terminal, ordered by that row's seq; never a nil slice.
// Must be called outside a transaction.
func (s *Store) OpenAllCommands(ctx context.Context) ([]Event, error) {
	rows, err := s.db.QueryContext(ctx, qOpenCommandsAny+`
ORDER BY seq`)
	if err != nil {
		return nil, err
	}
	return scanRows(rows)
}

const qSessionProject = `SELECT project_id FROM events WHERE session_id=? AND project_id IS NOT NULL ORDER BY seq DESC LIMIT 1`

const qSessionProviders = `SELECT session_id, provider FROM events WHERE seq IN
(SELECT max(seq) FROM events WHERE session_id IS NOT NULL AND provider IS NOT NULL GROUP BY session_id)`

// SessionProviders maps every session to the provider of its newest row that has one; a session
// with no such row is absent. Must be called outside a transaction.
func (s *Store) SessionProviders(ctx context.Context) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, qSessionProviders)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var sid, p string
		if err := rows.Scan(&sid, &p); err != nil {
			return nil, err
		}
		out[sid] = p
	}
	return out, rows.Err()
}

// SessionProject returns the project_id of the newest row of sessionID that has one ("" with a
// nil error when none), via ix_session. Must be called outside a transaction.
func (s *Store) SessionProject(ctx context.Context, sessionID string) (string, error) {
	var p string
	err := s.db.QueryRowContext(ctx, qSessionProject, sessionID).Scan(&p)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return p, err
}

const qSessionTransitions = `SELECT ` + cols + ` FROM events
WHERE type='command.transitioned' AND session_id=?
ORDER BY seq`

// SessionTransitions returns EVERY command.transitioned row of sessionID, terminal and open
// alike, ascending by seq, via ix_session; never a nil slice. qOpenCommands keeps only each
// command's newest row and drops the settled ones, which is the wrong shape here: the caller
// rebuilds a command from its own complete group of rows, and its first row is the command's
// created_at. One query, no per-command Latest. Must be called outside a transaction.
func (s *Store) SessionTransitions(ctx context.Context, sessionID string) ([]Event, error) {
	rows, err := s.db.QueryContext(ctx, qSessionTransitions, sessionID)
	if err != nil {
		return nil, err
	}
	return scanRows(rows)
}

const qSessionKnown = `SELECT 1 FROM events WHERE session_id=? LIMIT 1`

// SessionKnown reports whether any row of the log carries sessionID (transitions or not), via
// ix_session: the last false is sql.ErrNoRows, not an error. Must be called outside a
// transaction.
func (s *Store) SessionKnown(ctx context.Context, sessionID string) (bool, error) {
	var one int
	err := s.db.QueryRowContext(ctx, qSessionKnown, sessionID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

const qProjectTransitions = `SELECT ` + cols + ` FROM events
WHERE type='command.transitioned' AND project_id=?
ORDER BY seq`

// ProjectTransitions returns EVERY command.transitioned row carrying projectID, terminal and
// open alike, ascending by seq, exactly as SessionTransitions does per session but across
// every session of the project; never a nil slice. The equality predicate is enough on its own:
// cols COALESCEs project_id to ” so a NULL project reaches Go as "" and matches no project.
// Unlike ix_session there is no index on project_id, so this is a scan: a project with a lot of
// history is the reason a project_id index is a measured follow-up, not a guess. Must be called
// outside a transaction.
func (s *Store) ProjectTransitions(ctx context.Context, projectID string) ([]Event, error) {
	rows, err := s.db.QueryContext(ctx, qProjectTransitions, projectID)
	if err != nil {
		return nil, err
	}
	return scanRows(rows)
}

const qProjectKnown = `SELECT 1 FROM events WHERE project_id=? LIMIT 1`

// ProjectKnown reports whether any row of the log carries projectID (transitions or not): the
// last false is sql.ErrNoRows, not an error. There is no projects table, so this is the same
// weak-but-honest notion SessionKnown is for a session. Must be called outside a transaction.
func (s *Store) ProjectKnown(ctx context.Context, projectID string) (bool, error) {
	var one int
	err := s.db.QueryRowContext(ctx, qProjectKnown, projectID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// FindNonTerminalCommand returns a command carrying permissionID whose own newest
// state is non-terminal (REQUESTED…DISPATCHED), if there is one. It holds the
// "at most one live approval per permission" invariant that 002 removed from the
// database: a FAILED, CANCELLED, REJECTED or SUCCEEDED command does not block a
// retry, a running one does. Must be called outside a transaction.
func (s *Store) FindNonTerminalCommand(ctx context.Context, permissionID string) (string, bool, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT correlation_id FROM events e
WHERE type='command.transitioned' AND json_extract(payload,'$.permission_id')=?
AND seq=(SELECT max(seq) FROM events WHERE type='command.transitioned' AND correlation_id=e.correlation_id)
AND json_extract(payload,'$.state') NOT IN ('SUCCEEDED','REJECTED','CANCELLED','FAILED')
ORDER BY seq DESC LIMIT 1`, permissionID).Scan(&id)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	return id, err == nil, err
}

// Approval is a permission request still awaiting a reply.
type Approval struct {
	PermissionID string          `json:"permission_id"`
	SessionID    string          `json:"session_id"`
	AskedSeq     int64           `json:"asked_seq"`
	Raw          json.RawMessage `json:"raw,omitempty"`
	CommandID    string          `json:"command_id,omitempty"`
	CommandState string          `json:"command_state,omitempty"`
}

// Pending returns the permissions asked but not replied, one per id (newest
// asked), whose latest command did not settle it, plus the log position asOf it
// was computed at. SUCCEEDED and REJECTED settle a permission; FAILED and CANCELLED
// do not (Service.resolved), so those stay listed with the failed command's state
// and the human can retry. The log is append-only, so bounding every query by seq<=asOf makes the snapshot exact
// without a tx.
func (s *Store) Pending(ctx context.Context) (asOf int64, out []Approval, err error) {
	if asOf, err = s.Head(ctx); err != nil {
		return 0, nil, err
	}
	rows, err := s.db.QueryContext(ctx, `WITH a AS (
  SELECT seq, COALESCE(session_id,'') sid, json_extract(payload,'$.permission_id') pid, json_extract(payload,'$.raw') raw
  FROM events WHERE type='provider.permission.asked' AND seq<=?1)
SELECT a.pid, a.sid, a.seq, COALESCE(a.raw,''), COALESCE(c.correlation_id,''), COALESCE(json_extract(c.payload,'$.state'),'')
FROM a LEFT JOIN events c ON c.seq=(SELECT max(seq) FROM events
  WHERE type='command.transitioned' AND seq<=?1 AND json_extract(payload,'$.permission_id')=a.pid)
WHERE a.seq=(SELECT max(seq) FROM a x WHERE x.pid=a.pid)
AND NOT EXISTS (SELECT 1 FROM events r WHERE r.type='provider.permission.replied' AND r.seq<=?1
  AND json_extract(r.payload,'$.permission_id')=a.pid)
AND COALESCE(json_extract(c.payload,'$.state'),'') NOT IN ('SUCCEEDED','REJECTED')
ORDER BY a.seq`, asOf)
	if err != nil {
		return 0, nil, err
	}
	defer rows.Close()
	out = []Approval{}
	for rows.Next() {
		var a Approval
		var raw string
		if err := rows.Scan(&a.PermissionID, &a.SessionID, &a.AskedSeq, &raw, &a.CommandID, &a.CommandState); err != nil {
			return 0, nil, err
		}
		if raw != "" {
			a.Raw = json.RawMessage(raw)
		}
		out = append(out, a)
	}
	return asOf, out, rows.Err()
}

// SessionStatus returns the latest provider.session.status type per session id
// (raw.status.type) and the log position it was computed at.
func (s *Store) SessionStatus(ctx context.Context) (asOf int64, st map[string]string, err error) {
	if asOf, err = s.Head(ctx); err != nil {
		return 0, nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT session_id, COALESCE(json_extract(payload,'$.raw.status.type'),'') FROM events e
WHERE type='provider.session.status' AND session_id IS NOT NULL AND seq<=?1
AND seq=(SELECT max(seq) FROM events WHERE type='provider.session.status' AND session_id=e.session_id AND seq<=?1)`, asOf)
	if err != nil {
		return 0, nil, err
	}
	defer rows.Close()
	st = map[string]string{}
	for rows.Next() {
		var sid, typ string
		if err := rows.Scan(&sid, &typ); err != nil {
			return 0, nil, err
		}
		st[sid] = typ
	}
	return asOf, st, rows.Err()
}
