package events

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"time"
)

// LeaseTTL is how long a heartbeat keeps the lease: older than this it is stale and may be taken over.
const LeaseTTL = 15 * time.Second

var (
	// ErrLeaseHeld wraps every refusal to acquire (errors.Is); the concrete error is *LeaseHeldError.
	ErrLeaseHeld = errors.New("events: lease held by another node")
	// ErrLeaseLost is returned by Heartbeat when the lease no longer belongs to this instance.
	ErrLeaseLost = errors.New("events: lease lost")
)

// LeaseHeldError says who holds the lease and how long until it turns stale.
type LeaseHeldError struct {
	PID  int
	Wait time.Duration // whole seconds, at least 1s
}

func (e *LeaseHeldError) Error() string {
	return fmt.Sprintf("another Node holds this database (pid %d); retry in ~%ds", e.PID, int(e.Wait/time.Second))
}

func (e *LeaseHeldError) Is(target error) bool { return target == ErrLeaseHeld }

// ensureNode seeds the singleton row once; INSERT OR IGNORE is atomic, so racing opens agree.
func (s *Store) ensureNode() error {
	_, err := s.db.Exec(`INSERT OR IGNORE INTO node(id,node_id,created_at) VALUES(1,?,?)`,
		newUUID(), s.now().UTC().Format(time.RFC3339))
	return err
}

// NodeID returns the persistent, opaque identity of this database.
func (s *Store) NodeID(ctx context.Context) (string, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT node_id FROM node WHERE id=1`).Scan(&id)
	return id, err
}

// AcquireLease claims the lease for instanceID with one atomic conditional UPDATE; rows
// affected decides. It never uses a transaction, so it writes no event and wakes no Changed waiter.
func (s *Store) AcquireLease(ctx context.Context, instanceID string, pid int) error {
	now := s.now()
	res, err := s.db.ExecContext(ctx, `UPDATE node SET instance_id=?1, pid=?2, started_at=?3, heartbeat_at=?3
WHERE id=1 AND (instance_id IS NULL OR heartbeat_at < ?4)`, instanceID, pid, now.UnixMilli(), now.Add(-LeaseTTL).UnixMilli())
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 1 {
		return err
	}
	var holder int
	var hb int64
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(pid,0), COALESCE(heartbeat_at,0) FROM node WHERE id=1`).Scan(&holder, &hb); err != nil {
		return err
	}
	wait := (time.UnixMilli(hb).Add(LeaseTTL).Sub(now) + time.Second - 1).Truncate(time.Second)
	return &LeaseHeldError{PID: holder, Wait: max(wait, time.Second)}
}

// Heartbeat refreshes heartbeat_at while the lease is still instanceID's; otherwise ErrLeaseLost.
func (s *Store) Heartbeat(ctx context.Context, instanceID string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE node SET heartbeat_at=? WHERE id=1 AND instance_id=?`, s.now().UnixMilli(), instanceID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		if err == nil {
			err = ErrLeaseLost
		}
		return err
	}
	return nil
}

// ReleaseLease clears the lease if it is still instanceID's; anything else is a silent no-op.
func (s *Store) ReleaseLease(ctx context.Context, instanceID string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE node SET instance_id=NULL, pid=NULL, started_at=NULL, heartbeat_at=NULL
WHERE id=1 AND instance_id=?`, instanceID)
	return err
}

// NewInstanceID is a fresh random id for one lease claim.
func NewInstanceID() string { return newUUID() }

// newUUID is a random (version 4) UUID; crypto/rand does not fail on supported platforms.
func newUUID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}
