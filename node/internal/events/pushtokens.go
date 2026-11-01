package events

import "context"

// The push-token methods are plain SQL on s.db like the credential ones: the table is not
// part of the event log, so there is no Changed wake-up. A token is never logged here.

// PutPushToken stores token as the one push token of credential credID, replacing any earlier
// one. The same token under another credential is removed first (a re-paired phone is
// addressed once). A credential that is unknown or revoked stores nothing and is not an error.
func (s *Store) PutPushToken(ctx context.Context, credID, token string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM push_token WHERE token=? AND credential_id<>?`, token, credID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO push_token(credential_id,token,ts)
SELECT id,?,? FROM credential WHERE id=? AND revoked_at IS NULL
ON CONFLICT(credential_id) DO UPDATE SET token=excluded.token, ts=excluded.ts`,
		token, s.now().UnixMilli(), credID); err != nil {
		return err
	}
	return tx.Commit()
}

// DeletePushToken removes the credential's token; a missing one is not an error.
func (s *Store) DeletePushToken(ctx context.Context, credID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM push_token WHERE credential_id=?`, credID)
	return err
}

// DeletePushTokenByValue removes the row holding token (Expo said it is no longer registered).
func (s *Store) DeletePushTokenByValue(ctx context.Context, token string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM push_token WHERE token=?`, token)
	return err
}

// ActivePushTokens returns the token of every non-revoked credential, oldest credential first;
// never nil. The join is defence in depth: revoke already deletes the row.
func (s *Store) ActivePushTokens(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT p.token FROM push_token p
JOIN credential c ON c.id=p.credential_id WHERE c.revoked_at IS NULL ORDER BY c.created_at, c.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
