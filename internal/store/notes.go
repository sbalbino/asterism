package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"asterism/internal/domain"
)

type NewNote struct {
	Title, Body string
	Tags        []string
}

// NotePatch changes the fields that are set. Tags replaces the whole set.
type NotePatch struct {
	Title, Body *string
	Tags        *[]string
}

type NoteFilter struct {
	Author, Tag string
	Limit       int
}

// noteCols selects a note with its body; noteColsLite leaves the body out.
const (
	noteCols     = "n.id, n.author, n.title, n.body, n.created_at, n.updated_at, n.retired_at"
	noteColsLite = "n.id, n.author, n.title, '', n.created_at, n.updated_at, n.retired_at"
)

func scanNote(sc scanner) (domain.Note, error) {
	var n domain.Note
	var created, updated int64
	var retired sql.NullInt64
	if err := sc.Scan(&n.ID, &n.Author, &n.Title, &n.Body, &created, &updated, &retired); err != nil {
		return n, err
	}
	n.CreatedAt, n.UpdatedAt, n.RetiredAt = fromMS(created), fromMS(updated), optMS(retired)
	n.Tags = []string{}
	return n, nil
}

// loadNotes scans every row, closing rows before it returns.
func loadNotes(rows *sql.Rows, err error) ([]domain.Note, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.Note{}
	for rows.Next() {
		n, err := scanNote(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// fillTags sets the (sorted) tags of every note, in as few queries as it can.
// The note rows must already be closed.
func (t *txn) fillTags(ctx context.Context, notes []domain.Note) error {
	const chunk = 500
	for start := 0; start < len(notes); start += chunk {
		part := notes[start:min(start+chunk, len(notes))]
		args := make([]any, len(part))
		at := make(map[string]int, len(part))
		for i, n := range part {
			args[i] = n.ID
			at[n.ID] = start + i
		}
		rows, err := t.query(ctx, "SELECT note_id, tag FROM note_tags WHERE note_id IN ("+placeholders(len(part))+") ORDER BY note_id, tag", args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id, tag string
			if err := rows.Scan(&id, &tag); err != nil {
				rows.Close()
				return err
			}
			notes[at[id]].Tags = append(notes[at[id]].Tags, tag)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?, ", n), ", ")
}

// loadNote returns the active note with the body and tags, or not_found.
func (t *txn) loadNote(ctx context.Context, id string) (domain.Note, error) {
	n, err := scanNote(t.queryRow(ctx, "SELECT "+noteCols+" FROM notes n WHERE n.id = ? AND n.retired_at IS NULL", id))
	if errors.Is(err, sql.ErrNoRows) {
		return n, notFound()
	}
	if err != nil {
		return n, err
	}
	list := []domain.Note{n}
	if err := t.fillTags(ctx, list); err != nil {
		return n, err
	}
	return list[0], nil
}

func (t *txn) setNoteTags(ctx context.Context, id string, tags []string) error {
	if _, err := t.exec(ctx, "DELETE FROM note_tags WHERE note_id = ?", id); err != nil {
		return err
	}
	for _, tag := range tags {
		if _, err := t.exec(ctx, "INSERT INTO note_tags (note_id, tag) VALUES (?, ?) ON CONFLICT (note_id, tag) DO NOTHING", id, tag); err != nil {
			return err
		}
	}
	return nil
}

// CreateNote publishes a note authored by caller.
func (s *Store) CreateNote(ctx context.Context, caller string, in NewNote) (domain.Note, error) {
	title, err := domain.NoteTitle(in.Title)
	if err != nil {
		return domain.Note{}, err
	}
	if err := domain.NoteBody(in.Body); err != nil {
		return domain.Note{}, err
	}
	tags, err := domain.Tags(in.Tags)
	if err != nil {
		return domain.Note{}, err
	}
	now := s.Now()
	n := domain.Note{ID: domain.NewID("mem"), Author: caller, Title: title, Body: in.Body, Tags: tags, CreatedAt: now, UpdatedAt: now}
	err = s.tx(ctx, func(t *txn) error {
		if _, err := t.exec(ctx, "INSERT INTO notes (id, author, title, body, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)",
			n.ID, n.Author, n.Title, n.Body, ms(now), ms(now)); err != nil {
			return err
		}
		if err := t.setNoteTags(ctx, n.ID, tags); err != nil {
			return err
		}
		return t.emit(ctx, domain.Event{Type: "note.published", Actor: caller, NoteID: n.ID, CreatedAt: now})
	})
	return n, err
}

// GetNote returns an active note; unknown and retired ids are not_found.
func (s *Store) GetNote(ctx context.Context, id string) (n domain.Note, err error) {
	err = s.tx(ctx, func(t *txn) (err error) {
		n, err = t.loadNote(ctx, id)
		return err
	})
	return n, err
}

// ListNotes returns the active notes without body, newest update first.
func (s *Store) ListNotes(ctx context.Context, f NoteFilter) ([]domain.Note, error) {
	q := "SELECT " + noteColsLite + " FROM notes n WHERE n.retired_at IS NULL"
	var args []any
	if f.Author != "" {
		q += " AND n.author = ?"
		args = append(args, f.Author)
	}
	if f.Tag != "" {
		q += " AND EXISTS (SELECT 1 FROM note_tags g WHERE g.note_id = n.id AND g.tag = ?)"
		args = append(args, f.Tag)
	}
	q += " ORDER BY n.updated_at DESC, n.id DESC LIMIT ?"
	args = append(args, clampLimit(f.Limit))
	return s.readNotes(ctx, q, args)
}

// ActiveNotes returns every active note with its body, ordered by id.
func (s *Store) ActiveNotes(ctx context.Context) ([]domain.Note, error) {
	return s.readNotes(ctx, "SELECT "+noteCols+" FROM notes n WHERE n.retired_at IS NULL ORDER BY n.id", nil)
}

// NotesByID returns the active notes among ids, without body, keyed by id.
func (s *Store) NotesByID(ctx context.Context, ids []string) (map[string]domain.Note, error) {
	out := map[string]domain.Note{}
	if len(ids) == 0 {
		return out, nil
	}
	const chunk = 500
	for start := 0; start < len(ids); start += chunk {
		part := ids[start:min(start+chunk, len(ids))]
		args := make([]any, len(part))
		for i, id := range part {
			args[i] = id
		}
		list, err := s.readNotes(ctx, "SELECT "+noteColsLite+" FROM notes n WHERE n.retired_at IS NULL AND n.id IN ("+placeholders(len(part))+")", args)
		if err != nil {
			return nil, err
		}
		for _, n := range list {
			out[n.ID] = n
		}
	}
	return out, nil
}

// readNotes runs a note query and then loads the tags, in one transaction.
func (s *Store) readNotes(ctx context.Context, q string, args []any) (out []domain.Note, err error) {
	err = s.tx(ctx, func(t *txn) error {
		rows, err := t.query(ctx, q, args...)
		if out, err = loadNotes(rows, err); err != nil {
			return err
		}
		return t.fillTags(ctx, out)
	})
	return out, err
}

// ownNote loads an active note and checks that caller wrote it.
func (t *txn) ownNote(ctx context.Context, caller, id string) (domain.Note, error) {
	n, err := t.loadNote(ctx, id)
	if err != nil {
		return n, err
	}
	if n.Author != caller {
		return n, domain.E(domain.CodeForbidden, "only the author can change a note")
	}
	return n, nil
}

// UpdateNote changes the fields set in p; only the author may.
func (s *Store) UpdateNote(ctx context.Context, caller, id string, p NotePatch) (domain.Note, error) {
	var n domain.Note
	now := s.Now()
	err := s.tx(ctx, func(t *txn) error {
		var err error
		if n, err = t.ownNote(ctx, caller, id); err != nil {
			return err
		}
		if p.Title == nil && p.Body == nil && p.Tags == nil {
			return domain.E(domain.CodeInvalidRequest, "nothing to update")
		}
		// Only the columns sent are written, so two concurrent edits of
		// different fields do not undo each other.
		set, args := []string{"updated_at = ?"}, []any{ms(now)}
		var tags []string
		if p.Title != nil {
			title, err := domain.NoteTitle(*p.Title)
			if err != nil {
				return err
			}
			set, args = append(set, "title = ?"), append(args, title)
		}
		if p.Body != nil {
			if err := domain.NoteBody(*p.Body); err != nil {
				return err
			}
			set, args = append(set, "body = ?"), append(args, *p.Body)
		}
		if p.Tags != nil {
			if tags, err = domain.Tags(*p.Tags); err != nil {
				return err
			}
		}
		// retired_at IS NULL keeps a concurrent retire from being undone.
		res, err := t.exec(ctx, "UPDATE notes SET "+strings.Join(set, ", ")+" WHERE id = ? AND retired_at IS NULL", append(args, id)...)
		if err != nil {
			return err
		}
		if c, err := res.RowsAffected(); err != nil {
			return err
		} else if c == 0 {
			return notFound()
		}
		if p.Tags != nil {
			if err := t.setNoteTags(ctx, id, tags); err != nil {
				return err
			}
		}
		// Read back, so the answer shows what is stored.
		if n, err = t.loadNote(ctx, id); err != nil {
			return err
		}
		return t.emit(ctx, domain.Event{Type: "note.updated", Actor: caller, NoteID: id, CreatedAt: now})
	})
	if err != nil {
		return domain.Note{}, err
	}
	return n, nil
}

// RetireNote blanks the title and body of a note and marks it retired; the id,
// author, tags and dates stay for audit. Only the author may.
func (s *Store) RetireNote(ctx context.Context, caller, id string) (domain.Note, error) {
	var n domain.Note
	now := s.Now()
	err := s.tx(ctx, func(t *txn) error {
		var err error
		if n, err = t.ownNote(ctx, caller, id); err != nil {
			return err
		}
		res, err := t.exec(ctx, "UPDATE notes SET title = '', body = '', retired_at = ?, updated_at = ? WHERE id = ? AND retired_at IS NULL", ms(now), ms(now), id)
		if err != nil {
			return err
		}
		if c, err := res.RowsAffected(); err != nil {
			return err
		} else if c == 0 {
			return notFound()
		}
		n.Title, n.Body, n.UpdatedAt, n.RetiredAt = "", "", now, &now
		return t.emit(ctx, domain.Event{Type: "note.retired", Actor: caller, NoteID: id, CreatedAt: now})
	})
	if err != nil {
		return domain.Note{}, err
	}
	return n, nil
}
