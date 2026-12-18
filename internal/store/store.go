// Package store persists asterism state in SQLite or PostgreSQL through
// database/sql. All SQL uses "?" placeholders, rewritten to $n for PostgreSQL.
//
// SQLite runs with a single connection, so inside a transaction every query
// must go through the transaction, and every *sql.Rows must be closed before
// the next query.
package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib" // PostgreSQL driver
	_ "modernc.org/sqlite"             // SQLite driver

	"asterism/internal/domain"
)

type Store struct {
	// Now is the clock; tests replace it. Defaults to time.Now().UTC().
	Now func() time.Time
	// OnCommit, when set, is called after the commit of every transaction that
	// wrote at least one event, never for a read or a rolled-back transaction.
	// It runs on the committing goroutine, so it must not block.
	OnCommit func()
	// AutoArchive is how long a thread without open tasks stays still before
	// it counts as archived for every member (see setArchived); 0 turns it off.
	AutoArchive time.Duration
	db          *sql.DB
	pg          bool
}

func isPostgres(dsn string) bool {
	return strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://")
}

var sqlitePathEscaper = strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23")

// Open connects (a postgres:// or postgresql:// URL selects PostgreSQL, anything
// else is a SQLite file path) and applies pending migrations.
func Open(ctx context.Context, dsn string) (*Store, error) {
	pg := isPostgres(dsn)
	driver := "sqlite"
	if pg {
		driver = "pgx"
	} else {
		dsn = "file:" + sqlitePathEscaper.Replace(dsn) +
			"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)" +
			"&_pragma=synchronous(NORMAL)&_txlock=immediate"
	}
	db, err := sql.Open(driver, dsn)
	if err != nil {
		return nil, err
	}
	if !pg {
		db.SetMaxOpenConns(1)
	}
	s := &Store{db: db, pg: pg, Now: func() time.Time { return time.Now().UTC() }}
	if err := s.migrate(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

// Dialect returns "sqlite" or "postgres".
func (s *Store) Dialect() string {
	if s.pg {
		return "postgres"
	}
	return "sqlite"
}

// rebind replaces each "?" by $1..$n. It does not understand string literals,
// so queries must not contain a literal "?".
func rebind(q string) string {
	var b strings.Builder
	n := 0
	for i := 0; i < len(q); i++ {
		if q[i] == '?' {
			n++
			fmt.Fprintf(&b, "$%d", n)
		} else {
			b.WriteByte(q[i])
		}
	}
	return b.String()
}

func (s *Store) q(query string) string {
	if s.pg {
		return rebind(query)
	}
	return query
}

// txn is a transaction that rewrites placeholders for the dialect.
type txn struct {
	tx      *sql.Tx
	s       *Store
	pending []domain.Event
}

func (t *txn) exec(ctx context.Context, q string, args ...any) (sql.Result, error) {
	return t.tx.ExecContext(ctx, t.s.q(q), args...)
}

func (t *txn) query(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	return t.tx.QueryContext(ctx, t.s.q(q), args...)
}

func (t *txn) queryRow(ctx context.Context, q string, args ...any) *sql.Row {
	return t.tx.QueryRowContext(ctx, t.s.q(q), args...)
}

// tx runs f in a transaction, committing only if f returns nil.
func (s *Store) tx(ctx context.Context, f func(t *txn) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	t := &txn{tx: tx, s: s}
	err = f(t)
	// Events are written last, after every business row, so the counters row
	// is always the last lock taken (see appendEvent).
	for i := 0; err == nil && i < len(t.pending); i++ {
		err = t.appendEvent(ctx, t.pending[i])
	}
	if err != nil {
		tx.Rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if len(t.pending) > 0 && s.OnCommit != nil {
		s.OnCommit()
	}
	return nil
}

func ms(t time.Time) int64     { return t.UTC().UnixMilli() }
func fromMS(v int64) time.Time { return time.UnixMilli(v).UTC() }
func optMS(v sql.NullInt64) *time.Time {
	if !v.Valid {
		return nil
	}
	t := fromMS(v.Int64)
	return &t
}

// nullable maps "" to SQL NULL.
func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// emit queues an event; tx writes the queued events just before commit.
func (t *txn) emit(_ context.Context, ev domain.Event) error {
	t.pending = append(t.pending, ev)
	return nil
}

// appendEvent allocates the next event id from the counter row, which
// serializes writers so ids follow commit order, and inserts the event.
//
// LOCK ORDER RULE: threads, then tasks, then counters (never the reverse).
// appendEvent is only called by tx at the end of the transaction, after every
// UPDATE/INSERT on business rows (agents, threads, tasks, messages), so
// counters is always the last lock acquired. Taking it earlier can deadlock
// PostgreSQL against transactions that lock threads/tasks first.
func (t *txn) appendEvent(ctx context.Context, ev domain.Event) error {
	var id int64
	err := t.queryRow(ctx, "UPDATE counters SET value = value + 1 WHERE name = 'events' RETURNING value").Scan(&id)
	if err != nil {
		return err
	}
	_, err = t.exec(ctx,
		"INSERT INTO events (id, type, actor, thread_id, task_id, message_id, from_state, to_state, created_at, note_id) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
		id, ev.Type, nullable(ev.Actor), nullable(ev.ThreadID), nullable(ev.TaskID), nullable(ev.MessageID),
		nullable(string(ev.FromState)), nullable(string(ev.ToState)), ms(ev.CreatedAt), nullable(ev.NoteID))
	return err
}
