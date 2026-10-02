package events

import (
	"context"
	"time"
)

// Credential is one paired device. Hash is the lowercase hex sha256 of the secret, which is
// never stored. Times are unix milliseconds in the table.
type Credential struct {
	ID, Name, Hash string
	CreatedAt      time.Time
	LastUsedAt     *time.Time
	RevokedAt      *time.Time
}

// The credential methods are plain SQL on s.db: no transaction and no Changed wake-up,
// because the table is not part of the event log.

// CreateCredential stores a new credential identified by the sha256 hash of its secret.
func (s *Store) CreateCredential(ctx context.Context, name, hash string) (Credential, error) {
	c := Credential{ID: newUUID(), Name: name, Hash: hash, CreatedAt: s.now()}
	_, err := s.db.ExecContext(ctx, `INSERT INTO credential(id,name,hash,created_at) VALUES(?,?,?,?)`,
		c.ID, c.Name, c.Hash, c.CreatedAt.UnixMilli())
	return c, err
}

// ActiveCredentials returns every non-revoked credential, oldest first; never nil.
func (s *Store) ActiveCredentials(ctx context.Context) ([]Credential, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,name,hash,created_at,last_used_at FROM credential
WHERE revoked_at IS NULL ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Credential{}
	for rows.Next() {
		var c Credential
		var created int64
		var used *int64
		if err := rows.Scan(&c.ID, &c.Name, &c.Hash, &created, &used); err != nil {
			return nil, err
		}
		c.CreatedAt = time.UnixMilli(created)
		if used != nil {
			t := time.UnixMilli(*used)
			c.LastUsedAt = &t
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// TouchCredential records the last time the credential authenticated a request.
func (s *Store) TouchCredential(ctx context.Context, id string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE credential SET last_used_at=? WHERE id=?`, at.UnixMilli(), id)
	return err
}
