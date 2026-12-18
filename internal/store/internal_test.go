package store

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"asterism/internal/domain"
)

func TestRebind(t *testing.T) {
	if got := rebind("a=? AND b=?"); got != "a=$1 AND b=$2" {
		t.Fatalf("got %q", got)
	}
	if got := rebind("no placeholders"); got != "no placeholders" {
		t.Fatalf("got %q", got)
	}
}

func TestMigrateIdempotent(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "m.db")
	for i := 0; i < 2; i++ {
		s, err := Open(ctx, path)
		if err != nil {
			t.Fatalf("open #%d: %v", i, err)
		}
		var n int
		if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM schema_migrations").Scan(&n); err != nil || n != 5 {
			t.Fatalf("open #%d: schema_migrations rows = %d, %v", i, n, err)
		}
		if s.Dialect() != "sqlite" {
			t.Fatalf("dialect %s", s.Dialect())
		}
		s.Close()
	}
}

func TestOpenPathWithSpecialChars(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a b#c.db")
	s, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
}

// Events must be written after all business rows, so that counters is the
// last lock taken (avoids deadlocks on PostgreSQL).
func TestEventsAreWrittenAtCommit(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "o.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	counter := func(t *txn) (v int64) {
		t.queryRow(ctx, "SELECT value FROM counters WHERE name = 'events'").Scan(&v)
		return v
	}
	err = s.tx(ctx, func(t *txn) error {
		if err := t.emit(ctx, domain.Event{Type: "x", CreatedAt: s.Now()}); err != nil {
			return err
		}
		if v := counter(t); v != 0 {
			return fmt.Errorf("counter touched before commit: %d", v)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	s.tx(ctx, func(t *txn) error {
		if v := counter(t); v != 1 {
			err = fmt.Errorf("counter = %d after commit", v)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestPickMigrations(t *testing.T) {
	file := &fstest.MapFile{Data: []byte("SELECT 1;\n")}
	names := func(l []migration) []string {
		var out []string
		for _, m := range l {
			out = append(out, m.name)
		}
		return out
	}
	ok := fstest.MapFS{
		"0003_c.sql":          file,
		"0001_a.sql":          file,
		"0002_b.postgres.sql": file,
		"0002_b.sqlite.sql":   file,
		"README.md":           file,
	}
	for _, c := range []struct {
		pg   bool
		want []string
	}{
		{false, []string{"0001_a.sql", "0002_b.sqlite.sql", "0003_c.sql"}},
		{true, []string{"0001_a.sql", "0002_b.postgres.sql", "0003_c.sql"}},
	} {
		got, err := pickMigrations(ok, c.pg)
		if err != nil || !slices.Equal(names(got), c.want) {
			t.Fatalf("pg=%v: %v, %v", c.pg, names(got), err)
		}
	}
	// A dialect with no file of its own for a version just skips it.
	got, err := pickMigrations(fstest.MapFS{"0001_a.sql": file, "0002_b.sqlite.sql": file}, true)
	if err != nil || !slices.Equal(names(got), []string{"0001_a.sql"}) {
		t.Fatalf("one dialect only: %v, %v", names(got), err)
	}

	for name, fsys := range map[string]fstest.MapFS{
		"plain and dialect":    {"0002_b.sql": file, "0002_b.sqlite.sql": file},
		"plain and postgres":   {"0002_b.sql": file, "0002_b.postgres.sql": file},
		"two plain":            {"0002_b.sql": file, "0002_c.sql": file},
		"two for one dialect":  {"0002_b.sqlite.sql": file, "0002_c.sqlite.sql": file},
		"bad name":             {"init.sql": file},
		"zero version":         {"0000_a.sql": file},
		"unknown dialect file": {"0002_b.mysql.sql": file},
	} {
		for _, pg := range []bool{false, true} {
			if _, err := pickMigrations(fsys, pg); err == nil {
				t.Errorf("%s (pg=%v): no error", name, pg)
			}
		}
	}
}

// v1Store opens a database that only has migration 0001, as the binary of the
// previous release left it, and returns its path.
func v1Store(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	v1, err := fs.ReadFile(migrations, "0001_init.sql")
	if err != nil {
		t.Fatal(err)
	}
	full := migrations
	migrations = fstest.MapFS{"0001_init.sql": &fstest.MapFile{Data: v1}}
	t.Cleanup(func() { migrations = full })
	path := filepath.Join(t.TempDir(), "v1.db")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, q := range []string{
		"INSERT INTO agents (name, role, public_key, token_hash, created_at, updated_at) VALUES ('alice', 'dev', 'k1', 'h1', 1000, 1000), ('bob', 'dev', 'k2', 'h2', 1000, 1000)",
		"INSERT INTO agent_tags (agent, tag) VALUES ('bob', 'review')",
		"INSERT INTO threads (id, kind, title, creator, tag, created_at, updated_at) VALUES ('thr_1', 'group', 'old thread', 'alice', 'review', 1000, 2000)",
		"INSERT INTO messages (id, thread_id, sender, kind, task_id, body, created_at) VALUES ('msg_1', 'thr_1', 'alice', 'info', NULL, 'an info', 1000)",
		"INSERT INTO messages (id, thread_id, sender, kind, task_id, body, created_at) VALUES ('msg_2', 'thr_1', 'alice', 'request', 'tsk_1', 'a request', 1100)",
		"INSERT INTO messages (id, thread_id, sender, kind, task_id, body, created_at) VALUES ('msg_3', 'thr_1', 'bob', 'response', 'tsk_1', 'an answer', 1200)",
		"INSERT INTO tasks (id, thread_id, message_id, requester, assignee, state, ttl_seconds, expires_at, created_at, updated_at, accepted_at, finished_at) VALUES ('tsk_1', 'thr_1', 'msg_2', 'alice', 'bob', 'completed', 3600, 3601100, 1100, 1200, 1150, 1200)",
		"INSERT INTO events (id, type, actor, thread_id, task_id, message_id, from_state, to_state, created_at) VALUES (1, 'task.completed', 'bob', 'thr_1', 'tsk_1', 'msg_3', 'working', 'completed', 1200)",
		"UPDATE counters SET value = 1 WHERE name = 'events'",
	} {
		if _, err := s.db.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	return path
}

func TestMigration0002KeepsV1Data(t *testing.T) {
	ctx := context.Background()
	path := v1Store(t)
	migrations = func() fs.FS { sub, _ := fs.Sub(migrationFiles, "migrations"); return sub }()

	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	scan := func(q string, dest ...any) {
		t.Helper()
		if err := s.db.QueryRowContext(ctx, q).Scan(dest...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	var n int
	var s1, s2 string
	scan("SELECT COUNT(*), GROUP_CONCAT(version) FROM schema_migrations", &n, &s1)
	if n != 5 || s1 != "1,2,3,4,5" {
		t.Fatalf("schema_migrations: %d %q", n, s1)
	}
	scan("SELECT COUNT(*), GROUP_CONCAT(kind) FROM (SELECT kind FROM messages ORDER BY id)", &n, &s1)
	if n != 3 || s1 != "info,request,response" {
		t.Fatalf("messages: %d %q", n, s1)
	}
	var body string
	var via sql.NullString
	scan("SELECT body, via FROM messages WHERE id = 'msg_3'", &body, &via)
	if body != "an answer" || via.Valid {
		t.Fatalf("msg_3: %q %v", body, via)
	}
	var state, reqMode string
	var assignee, assigneeMode, verdict sql.NullString
	var high sql.NullInt64
	var finished int64
	scan("SELECT state, assignee, finished_at, requester_mode, assignee_mode, verdict, accept_alerts_high FROM tasks WHERE id = 'tsk_1'",
		&state, &assignee, &finished, &reqMode, &assigneeMode, &verdict, &high)
	if state != "completed" || assignee.String != "bob" || finished != 1200 || reqMode != "manual" || assigneeMode.Valid || verdict.Valid || high.Valid {
		t.Fatalf("tsk_1: %s %v %d %s %v %v %v", state, assignee, finished, reqMode, assigneeMode, verdict, high)
	}
	scan("SELECT person_name, agent_name, (SELECT COUNT(*) FROM agent_tags) FROM agents WHERE name = 'bob'", &s1, &s2, &n)
	if s1 != "" || s2 != "" || n != 1 {
		t.Fatalf("bob: %q %q %d", s1, s2, n)
	}
	scan("SELECT COUNT(*), MAX(id) FROM events", &n, new(int64))
	if n != 1 {
		t.Fatalf("events: %d", n)
	}

	rows, err := s.db.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		t.Fatal(err)
	}
	if rows.Next() {
		t.Error("foreign_key_check reports a violation")
	}
	rows.Close()
	var fk int
	scan("PRAGMA foreign_keys", &fk)
	if fk != 1 {
		t.Fatalf("foreign_keys = %d after migrating, want 1", fk)
	}
	// The rebuilt tables are still the targets of the foreign keys.
	for q, want := range map[string]string{
		"SELECT \"table\" FROM pragma_foreign_key_list('events') WHERE \"from\" = 'task_id'":    "tasks",
		"SELECT \"table\" FROM pragma_foreign_key_list('events') WHERE \"from\" = 'message_id'": "messages",
		"SELECT \"table\" FROM pragma_foreign_key_list('tasks') WHERE \"from\" = 'message_id'":  "messages",
	} {
		scan(q, &s1)
		if s1 != want {
			t.Errorf("%s = %q, want %q", q, s1, want)
		}
	}
	scan("SELECT COUNT(*) FROM sqlite_master WHERE name IN ('messages_thread', 'tasks_state_expires', 'tasks_thread', 'messages_new', 'tasks_new')", &n)
	if n != 3 {
		t.Fatalf("indexes/leftovers: %d", n)
	}

	// New states and kinds are accepted, foreign keys are enforced.
	for _, q := range []string{
		"INSERT INTO messages (id, thread_id, sender, kind, task_id, body, created_at, via) VALUES ('msg_4', 'thr_1', 'alice', 'request', 'tsk_2', 'again', 2000, 'reviewed')",
		"INSERT INTO tasks (id, thread_id, message_id, requester, assignee, state, ttl_seconds, expires_at, created_at, updated_at, requester_mode, assignee_mode, verdict, accept_alerts_high, accept_alerts_medium) VALUES ('tsk_2', 'thr_1', 'msg_4', 'alice', 'bob', 'input-required', 60, 62000, 2000, 2000, 'auto', 'manual', 'seguro', 1, 2)",
		"INSERT INTO messages (id, thread_id, sender, kind, task_id, body, created_at, via) VALUES ('msg_5', 'thr_1', 'bob', 'context-request', 'tsk_2', 'which one?', 2100, 'auto')",
		"INSERT INTO messages (id, thread_id, sender, kind, task_id, body, created_at, via) VALUES ('msg_7', 'thr_1', 'bob', 'response', 'tsk_2', 'mine', 2200, 'person')",
	} {
		if _, err := s.db.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	for _, q := range []string{
		"INSERT INTO messages (id, thread_id, sender, kind, body, created_at) VALUES ('msg_6', 'thr_1', 'alice', 'other', 'x', 1)",
		"INSERT INTO messages (id, thread_id, sender, kind, body, created_at, via) VALUES ('msg_6', 'thr_1', 'alice', 'response', 'x', 1, 'robot')",
		"INSERT INTO messages (id, thread_id, sender, kind, body, created_at) VALUES ('msg_6', 'thr_none', 'alice', 'response', 'x', 1)",
		"INSERT INTO tasks (id, thread_id, message_id, requester, state, ttl_seconds, expires_at, created_at, updated_at) VALUES ('tsk_3', 'thr_1', 'msg_1', 'alice', 'paused', 1, 1, 1, 1)",
		"INSERT INTO tasks (id, thread_id, message_id, requester, state, ttl_seconds, expires_at, created_at, updated_at) VALUES ('tsk_3', 'thr_1', 'msg_1', 'ghost', 'submitted', 1, 1, 1, 1)",
	} {
		if _, err := s.db.ExecContext(ctx, q); err == nil {
			t.Errorf("accepted: %s", q)
		}
	}

	// The migrated database serves the store: old messages are read back.
	if _, msgs, tasks, err := s.GetThread(ctx, "alice", "thr_1"); err != nil || len(msgs) != 6 || len(tasks) != 2 {
		t.Fatalf("GetThread: %v %d %d", err, len(msgs), len(tasks))
	}
}

// A row that breaks a foreign key before the migration must stop it, leaving
// the database as it was.
func TestMigration0002RefusesForeignKeyViolation(t *testing.T) {
	ctx := context.Background()
	path := v1Store(t)
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, "PRAGMA foreign_keys = OFF"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, "INSERT INTO messages (id, thread_id, sender, kind, body, created_at) VALUES ('msg_x', 'thr_none', 'alice', 'info', 'orphan', 1)"); err != nil {
		t.Fatal(err)
	}
	s.Close()

	migrations = func() fs.FS { sub, _ := fs.Sub(migrationFiles, "migrations"); return sub }()
	if _, err := Open(ctx, path); err == nil || !strings.Contains(err.Error(), "foreign key") {
		t.Fatalf("Open: %v", err)
	}
	// Rolled back: still v1.
	migrations = func() fs.FS {
		v1, _ := fs.ReadFile(migrationFiles, "migrations/0001_init.sql")
		return fstest.MapFS{"0001_init.sql": &fstest.MapFile{Data: v1}}
	}()
	s, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var n int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM schema_migrations").Scan(&n); err != nil || n != 1 {
		t.Fatalf("schema_migrations: %d %v", n, err)
	}
	if _, err := s.db.ExecContext(ctx, "SELECT person_name FROM agents"); err == nil {
		t.Fatal("person_name exists: the migration was not rolled back")
	}
}
