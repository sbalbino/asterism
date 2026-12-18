package store

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"sort"
	"strconv"
	"strings"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// migrations holds the migration files, at the root of the FS. It is a
// variable so that a test can swap it (for instance to build a v1 database
// and then migrate it).
var migrations fs.FS = func() fs.FS {
	sub, err := fs.Sub(migrationFiles, "migrations")
	if err != nil {
		panic(err)
	}
	return sub
}()

type migration struct {
	version int
	name    string
}

// pickMigrations selects the files for one dialect, ordered by version.
// NNNN_x.sql runs on both databases, NNNN_x.sqlite.sql only on SQLite and
// NNNN_x.postgres.sql only on PostgreSQL. A version must come from one file
// per dialect: a plain file and a dialect file with the same version are an
// error (on either dialect, so a mistake does not wait for the other database
// to show up), and so are two files of the same kind.
func pickMigrations(fsys fs.FS, pg bool) ([]migration, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, err
	}
	const sqliteExt, postgresExt = ".sqlite.sql", ".postgres.sql"
	type files struct{ plain, sqlite, postgres string }
	byVersion := map[int]*files{}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".sql") {
			continue
		}
		prefix, rest, ok := strings.Cut(name, "_")
		version, err := strconv.Atoi(prefix)
		if !ok || err != nil || version <= 0 {
			return nil, fmt.Errorf("migration %s: bad name", name)
		}
		f := byVersion[version]
		if f == nil {
			f = &files{}
			byVersion[version] = f
		}
		slot := &f.plain
		switch {
		case strings.HasSuffix(name, sqliteExt):
			slot = &f.sqlite
		case strings.HasSuffix(name, postgresExt):
			slot = &f.postgres
		case strings.Contains(strings.TrimSuffix(rest, ".sql"), "."):
			// Not a dialect we know: running it everywhere would be wrong.
			return nil, fmt.Errorf("migration %s: unknown dialect suffix", name)
		}
		if *slot != "" {
			return nil, fmt.Errorf("migration version %d in both %s and %s", version, *slot, name)
		}
		*slot = name
	}
	out := make([]migration, 0, len(byVersion))
	for v, f := range byVersion {
		if f.plain != "" && (f.sqlite != "" || f.postgres != "") {
			return nil, fmt.Errorf("migration version %d in both %s and %s", v, f.plain, strings.TrimSpace(f.sqlite+" "+f.postgres))
		}
		name := f.plain
		if pg && f.postgres != "" {
			name = f.postgres
		} else if !pg && f.sqlite != "" {
			name = f.sqlite
		}
		if name != "" {
			out = append(out, migration{v, name})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })
	return out, nil
}

// migrate applies every migration not yet recorded in schema_migrations, each
// in its own transaction. The version row is inserted first, so two replicas
// migrating at once collide on the primary key instead of applying the same
// file twice. Statements are separated by ";" at the end of a line, so a ";"
// cannot appear inside a string literal.
//
// SQLite: a migration may rebuild a table (DROP + RENAME), which is only safe
// with foreign keys off. PRAGMA foreign_keys is a no-op inside a transaction,
// so it is turned off here, before the loop, on the single connection (see
// Open), and restored on exit. Each transaction ends with a foreign_key_check
// and fails on any violation, which rolls the whole migration back.
func (s *Store) migrate(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx,
		"CREATE TABLE IF NOT EXISTS schema_migrations (version INTEGER PRIMARY KEY, applied_at BIGINT NOT NULL)"); err != nil {
		// Another replica may have created it concurrently.
		if _, err2 := s.db.ExecContext(ctx, "SELECT COUNT(*) FROM schema_migrations"); err2 != nil {
			return err
		}
	}
	list, err := pickMigrations(migrations, s.pg)
	if err != nil {
		return err
	}
	if !s.pg {
		if _, err := s.db.ExecContext(ctx, "PRAGMA foreign_keys = OFF"); err != nil {
			return err
		}
		defer s.db.ExecContext(context.Background(), "PRAGMA foreign_keys = ON")
	}
	for _, m := range list {
		version, name := m.version, m.name
		body, err := fs.ReadFile(migrations, name)
		if err != nil {
			return err
		}
		err = s.tx(ctx, func(t *txn) error {
			var n int
			if err := t.queryRow(ctx, "SELECT COUNT(*) FROM schema_migrations WHERE version = ?", version).Scan(&n); err != nil {
				return err
			}
			if n > 0 {
				return nil
			}
			if _, err := t.exec(ctx, "INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)", version, ms(s.Now())); err != nil {
				return err
			}
			for _, stmt := range strings.Split(string(body), ";\n") {
				if strings.TrimSpace(stmt) == "" {
					continue
				}
				// Executed as is: migrations contain no placeholders.
				if _, err := t.tx.ExecContext(ctx, stmt); err != nil {
					return fmt.Errorf("migration %s: %w", name, err)
				}
			}
			if !s.pg {
				return foreignKeyCheck(ctx, t, name)
			}
			return nil
		})
		if err != nil {
			// A replica migrating at the same time may have won: if the
			// version is recorded now, carry on.
			var n int
			q := s.q("SELECT COUNT(*) FROM schema_migrations WHERE version = ?")
			if s.db.QueryRowContext(ctx, q, version).Scan(&n) == nil && n > 0 {
				continue
			}
			return err
		}
	}
	return nil
}

// foreignKeyCheck fails when the SQLite database holds a row that breaks a
// foreign key.
func foreignKeyCheck(ctx context.Context, t *txn, name string) error {
	rows, err := t.query(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return err
	}
	defer rows.Close()
	if rows.Next() {
		var table, parent string
		var rowid, fkid any
		if err := rows.Scan(&table, &rowid, &parent, &fkid); err != nil {
			return err
		}
		return fmt.Errorf("migration %s: foreign key violation in %s (parent %s)", name, table, parent)
	}
	return rows.Err()
}
