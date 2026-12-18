package store

import (
	"context"

	"asterism/internal/domain"
)

const latestClientVersionKey = "latest_client_version"

// LatestClientVersion returns the highest client version any agent reported
// ("" when none did).
func (s *Store) LatestClientVersion(ctx context.Context) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, s.q("SELECT value FROM server_state WHERE name = ?"), latestClientVersionKey).Scan(&v)
	return v, err
}

// RaiseClientVersion records v when it is higher than the stored one and
// returns the version in force afterwards. Only the canonical "X.Y.Z" is
// stored (the suffix of what the client sent is free text and is dropped). The
// stored value never goes down; a v that is not a version ("dev", garbage, "")
// is ignored. The usual case, a version that does not raise anything, is a
// single read.
func (s *Store) RaiseClientVersion(ctx context.Context, v string) (string, error) {
	cur, err := s.LatestClientVersion(ctx)
	v, ok := domain.CanonicalVersion(v)
	if err != nil || !ok || !raises(v, cur) {
		return cur, err
	}
	err = s.tx(ctx, func(t *txn) error {
		// Read again under the lock (SQLite: the write transaction; PostgreSQL:
		// the row lock), so that two replicas cannot lower the value.
		q := "SELECT value FROM server_state WHERE name = ?"
		if s.pg {
			q += " FOR UPDATE"
		}
		if err := t.queryRow(ctx, q, latestClientVersionKey).Scan(&cur); err != nil {
			return err
		}
		if !raises(v, cur) {
			return nil
		}
		if _, err := t.exec(ctx, "UPDATE server_state SET value = ? WHERE name = ?", v, latestClientVersionKey); err != nil {
			return err
		}
		cur = v
		return nil
	})
	return cur, err
}

// raises reports whether the canonical version v replaces the stored cur. A
// stored value that is not a version (empty, or a bad manual repair such as
// "v0.2.0") is replaced, so a wrong value can never freeze the feature.
func raises(v, cur string) bool {
	if _, ok := domain.CanonicalVersion(cur); !ok {
		return true
	}
	return domain.NewerVersion(v, cur)
}
