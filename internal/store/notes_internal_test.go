package store

import (
	"context"
	"io/fs"
	"path/filepath"
	"testing"
	"testing/fstest"
)

// A v3 database with data takes migration 0004 without losing anything, and
// the old events read back with no note.
func TestMigration0004OnV3(t *testing.T) {
	ctx := context.Background()
	full := migrations
	v3 := fstest.MapFS{}
	for _, name := range []string{"0001_init.sql", "0002_evolucao.sqlite.sql", "0003_client_version.sql"} {
		b, err := fs.ReadFile(full, name)
		if err != nil {
			t.Fatal(err)
		}
		v3[name] = &fstest.MapFile{Data: b}
	}
	migrations = v3
	t.Cleanup(func() { migrations = full })
	path := filepath.Join(t.TempDir(), "v3.db")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		"INSERT INTO agents (name, role, public_key, token_hash, created_at, updated_at) VALUES ('alice', 'dev', 'k1', 'h1', 1000, 1000)",
		"INSERT INTO threads (id, kind, title, creator, tag, created_at, updated_at) VALUES ('thr_1', 'group', 'old', 'alice', 'review', 1000, 2000)",
		"INSERT INTO events (id, type, actor, thread_id, created_at) VALUES (1, 'thread.created', 'alice', 'thr_1', 1000)",
		"UPDATE counters SET value = 1 WHERE name = 'events'",
	} {
		if _, err := s.db.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	s.Close()

	migrations = full
	s, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var versions string
	if err := s.db.QueryRowContext(ctx, "SELECT GROUP_CONCAT(version) FROM schema_migrations").Scan(&versions); err != nil || versions != "1,2,3,4,5" {
		t.Fatalf("versions %q: %v", versions, err)
	}
	evs, _, err := s.Events(ctx, "alice", 0, 10)
	if err != nil || len(evs) != 1 || evs[0].Type != "thread.created" || evs[0].NoteID != "" {
		t.Fatalf("old events: %+v %v", evs, err)
	}
	n, err := s.CreateNote(ctx, "alice", NewNote{Title: "t", Body: "b", Tags: []string{"x"}})
	if err != nil {
		t.Fatal(err)
	}
	if evs, _, _ := s.Events(ctx, "alice", 1, 10); len(evs) != 1 || evs[0].NoteID != n.ID || evs[0].ID != 2 {
		t.Fatalf("new events: %+v", evs)
	}
}

// Retiring blanks the stored text and keeps the row, author, tags and dates.
func TestRetireKeepsRow(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, "INSERT INTO agents (name, role, public_key, token_hash, created_at, updated_at) VALUES ('alice', 'dev', 'k1', 'h1', 1000, 1000)"); err != nil {
		t.Fatal(err)
	}
	n, err := s.CreateNote(ctx, "alice", NewNote{Title: "leaky", Body: "secret", Tags: []string{"ops"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.RetireNote(ctx, "alice", n.ID); err != nil {
		t.Fatal(err)
	}
	var title, body, author string
	var created, updated, retired int64
	var tags int
	err = s.db.QueryRowContext(ctx, `SELECT title, body, author, created_at, updated_at, retired_at,
 (SELECT COUNT(*) FROM note_tags WHERE note_id = notes.id) FROM notes WHERE id = ?`, n.ID).Scan(&title, &body, &author, &created, &updated, &retired, &tags)
	if err != nil || title != "" || body != "" || author != "alice" || created != ms(n.CreatedAt) || retired == 0 || updated != retired || tags != 1 {
		t.Fatalf("row: %q %q %q %d %d %d %d %v", title, body, author, created, updated, retired, tags, err)
	}
}
