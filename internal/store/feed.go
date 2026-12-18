package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"asterism/internal/domain"
)

// LastEventID returns the id of the newest event (0 when there is none).
func (s *Store) LastEventID(ctx context.Context) (int64, error) {
	var id int64
	err := s.tx(ctx, func(t *txn) error {
		return t.queryRow(ctx, "SELECT value FROM counters WHERE name = 'events'").Scan(&id)
	})
	return id, err
}

// Events returns the events with id > since that the caller may see, oldest
// first, at most limit of them; more tells whether others follow. Events with
// no thread (agent events) are global; the others follow the thread
// visibility at query time.
func (s *Store) Events(ctx context.Context, caller string, since int64, limit int) ([]domain.Event, bool, error) {
	limit = clampLimit(limit)
	out := []domain.Event{}
	err := s.tx(ctx, func(t *txn) error {
		args := append([]any{since}, visibleArgs(caller)...)
		args = append(args, limit+1)
		rows, err := t.query(ctx, `SELECT e.id, e.type, e.actor, e.thread_id, e.task_id, e.message_id, e.from_state, e.to_state, e.created_at, e.note_id
 FROM events e LEFT JOIN threads t ON t.id = e.thread_id
 WHERE e.id > ? AND (e.thread_id IS NULL OR `+visibleSQL+`)
 ORDER BY e.id LIMIT ?`, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var ev domain.Event
			var actor, thread, task, msg, from, to, note sql.NullString
			var created int64
			if err := rows.Scan(&ev.ID, &ev.Type, &actor, &thread, &task, &msg, &from, &to, &created, &note); err != nil {
				return err
			}
			ev.Actor, ev.ThreadID, ev.TaskID, ev.MessageID = actor.String, thread.String, task.String, msg.String
			ev.FromState, ev.ToState, ev.CreatedAt = domain.State(from.String), domain.State(to.String), fromMS(created)
			ev.NoteID = note.String
			out = append(out, ev)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, false, err
	}
	more := len(out) > limit
	if more {
		out = out[:limit]
	}
	return out, more, nil
}

// errNotExpired rolls back the thread touch when the task moved on meanwhile.
var errNotExpired = errors.New("task is no longer submitted")

// ExpireDue moves overdue submitted tasks to expired (at most 500 per call)
// and returns how many it expired. Safe to run on several replicas.
func (s *Store) ExpireDue(ctx context.Context) (int, error) {
	now := s.Now()
	type due struct{ id, thread string }
	var list []due
	err := s.tx(ctx, func(t *txn) error {
		rows, err := t.query(ctx, "SELECT id, thread_id FROM tasks WHERE state = 'submitted' AND expires_at <= ? ORDER BY expires_at LIMIT 500", ms(now))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var d due
			if err := rows.Scan(&d.id, &d.thread); err != nil {
				return err
			}
			list = append(list, d)
		}
		return rows.Err()
	})
	if err != nil {
		return 0, err
	}
	expired := 0
	for _, d := range list {
		err := s.tx(ctx, func(t *txn) error {
			// Lock order: thread row, then task row (see appendEvent). The
			// expiry counts as activity of the thread (it delays the automatic
			// archiving). updated_at never goes back.
			if _, err := t.exec(ctx, "UPDATE threads SET updated_at = ? WHERE id = ? AND updated_at < ?", ms(now), d.thread, ms(now)); err != nil {
				return err
			}
			res, err := t.exec(ctx, "UPDATE tasks SET state = 'expired', finished_at = ?, updated_at = ? WHERE id = ? AND state = 'submitted'", ms(now), ms(now), d.id)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return errNotExpired
			}
			expired++
			return t.emit(ctx, domain.Event{Type: "task.expired", ThreadID: d.thread, TaskID: d.id,
				FromState: domain.Submitted, ToState: domain.Expired, CreatedAt: now})
		})
		if err != nil && !errors.Is(err, errNotExpired) {
			return expired, err
		}
	}
	return expired, nil
}

// Metrics counts tasks by state (created at or after since, when given) and
// the average time from creation to acceptance.
func (s *Store) Metrics(ctx context.Context, since *time.Time) (domain.Metrics, error) {
	m := domain.Metrics{Since: since, Tasks: map[domain.State]int64{}}
	for _, st := range domain.States {
		m.Tasks[st] = 0
	}
	where, args := "", []any{}
	if since != nil {
		where, args = " WHERE created_at >= ?", []any{ms(*since)}
	}
	err := s.tx(ctx, func(t *txn) error {
		rows, err := t.query(ctx, "SELECT state, COUNT(*) FROM tasks"+where+" GROUP BY state", args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var st string
			var n int64
			if err := rows.Scan(&st, &n); err != nil {
				return err
			}
			m.Tasks[domain.State(st)] = n
		}
		if err := rows.Err(); err != nil {
			return err
		}
		rows.Close()
		accepted := "accepted_at IS NOT NULL"
		if since != nil {
			accepted += " AND created_at >= ?"
		}
		var total sql.NullInt64
		err = t.queryRow(ctx, "SELECT COUNT(*), CAST(SUM(accepted_at - created_at) AS BIGINT) FROM tasks WHERE "+accepted, args...).Scan(&m.Accepted, &total)
		if err != nil {
			return err
		}
		if m.Accepted > 0 {
			avg := float64(total.Int64) / float64(m.Accepted) / 1000
			m.AvgSecondsToAccept = &avg
		}
		return nil
	})
	return m, err
}
