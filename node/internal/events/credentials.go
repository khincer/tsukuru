package events

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Credential is one paired device. Hash is the lowercase hex sha256 of the secret, which is
// never stored. Times are unix milliseconds in the table.
type Credential struct {
	ID, Name, Hash string
	CreatedAt      time.Time
	LastUsedAt     *time.Time
	RevokedAt      *time.Time
	HasPush        bool // a push token is registered; the token itself is never read here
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
	return s.credentials(ctx, ` WHERE credential.revoked_at IS NULL`)
}

// ListCredentials returns every credential, revoked ones included, oldest first; never nil.
func (s *Store) ListCredentials(ctx context.Context) ([]Credential, error) {
	return s.credentials(ctx, ``)
}

func (s *Store) credentials(ctx context.Context, where string) ([]Credential, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT credential.id,name,hash,created_at,last_used_at,revoked_at,p.credential_id IS NOT NULL
FROM credential LEFT JOIN push_token p ON p.credential_id=credential.id`+
		where+` ORDER BY created_at, credential.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Credential{}
	for rows.Next() {
		var c Credential
		var created int64
		var used, revoked *int64
		if err := rows.Scan(&c.ID, &c.Name, &c.Hash, &created, &used, &revoked, &c.HasPush); err != nil {
			return nil, err
		}
		c.CreatedAt = time.UnixMilli(created)
		if used != nil {
			t := time.UnixMilli(*used)
			c.LastUsedAt = &t
		}
		if revoked != nil {
			t := time.UnixMilli(*revoked)
			c.RevokedAt = &t
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// RevokeCredential sets revoked_at once; the row stays. Revoking an already revoked id is
// not an error (found is true); an unknown id reports found=false. The credential's push
// token is deleted in the same transaction, also for an already revoked id: foreign keys are
// off, so nothing cascades.
func (s *Store) RevokeCredential(ctx context.Context, id string) (found bool, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE credential SET revoked_at=? WHERE id=? AND revoked_at IS NULL`,
		s.now().UnixMilli(), id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM push_token WHERE credential_id=?`, id); err != nil {
		return false, err
	}
	if n == 0 {
		err = tx.QueryRowContext(ctx, `SELECT 1 FROM credential WHERE id=?`, id).Scan(new(int))
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	}
	return true, tx.Commit()
}

// TouchCredential records the last time the credential authenticated a request.
func (s *Store) TouchCredential(ctx context.Context, id string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE credential SET last_used_at=? WHERE id=?`, at.UnixMilli(), id)
	return err
}
