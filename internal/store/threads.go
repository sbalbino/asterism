package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"asterism/internal/domain"
)

type NewMessage struct {
	// Kind must be domain.Request: info was removed, and the other kinds only
	// come out of Transition.
	Kind domain.MessageKind
	Body string
	// TTLSeconds is required (> 0).
	TTLSeconds int64
	// Mode becomes the requester's mode on the task; "" means manual.
	Mode domain.Mode
	// Via records how the message left the client ("" when unknown).
	Via domain.Via
}

type NewThread struct {
	Kind                  domain.ThreadKind
	Title, Recipient, Tag string
	Message               *NewMessage
}

// visibleSQL filters threads (alias t) visible to a caller; it takes the
// caller four times, see visibleArgs.
const visibleSQL = `(t.creator = ? OR t.recipient = ? OR t.responsible = ?
 OR (t.tag IS NOT NULL AND EXISTS (SELECT 1 FROM agent_tags g WHERE g.agent = ? AND g.tag = t.tag)))`

func visibleArgs(caller string) []any { return []any{caller, caller, caller, caller} }

const threadCols = "t.id, t.kind, t.title, t.creator, t.recipient, t.tag, t.responsible, t.created_at, t.updated_at"

type scanner interface{ Scan(dest ...any) error }

// scanThread reads the threadCols; extra are the columns selected after them.
func scanThread(sc scanner, extra ...any) (domain.Thread, error) {
	var th domain.Thread
	var kind string
	var recipient, tag, responsible sql.NullString
	var created, updated int64
	dest := append([]any{&th.ID, &kind, &th.Title, &th.Creator, &recipient, &tag, &responsible, &created, &updated}, extra...)
	if err := sc.Scan(dest...); err != nil {
		return th, err
	}
	th.Kind = domain.ThreadKind(kind)
	th.Recipient, th.Tag, th.Responsible = recipient.String, tag.String, responsible.String
	th.CreatedAt, th.UpdatedAt = fromMS(created), fromMS(updated)
	return th, nil
}

func (t *txn) loadThread(ctx context.Context, id string) (domain.Thread, error) {
	th, err := scanThread(t.queryRow(ctx, "SELECT "+threadCols+" FROM threads t WHERE t.id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return th, notFound()
	}
	return th, err
}

// openStates are the states of a task that is not over (not
// domain.State.Terminal), as an SQL list.
var openStates = func() string {
	var q []string
	for _, st := range domain.States {
		if !st.Terminal() {
			q = append(q, "'"+string(st)+"'")
		}
	}
	return "(" + strings.Join(q, ", ") + ")"
}()

// openTasksSQL counts the open tasks of the thread t.
var openTasksSQL = "(SELECT COUNT(*) FROM tasks k WHERE k.thread_id = t.id AND k.state IN " + openStates + ")"

// archiveRow is what decides whether a thread is archived for a caller: the
// caller's row of thread_archives (both NULL without one) and the number of
// open tasks of the thread.
type archiveRow struct {
	archived, kept sql.NullInt64
	open           int64
}

// setArchived fills th.ArchivedAt for the caller. A thread is archived:
//   - by hand, while nothing happened in it after the archiving (archived_at
//     after updated_at, strictly), so new activity brings it back by itself;
//   - automatically, when it has no open task and stayed still for AutoArchive
//     since its last activity or since the caller last unarchived it (kept_at).
//     It counts as archived from the end of that wait.
func (s *Store) setArchived(th *domain.Thread, r archiveRow) {
	th.ArchivedAt, th.ArchivedAuto = nil, false
	updated := ms(th.UpdatedAt)
	if r.archived.Valid && r.archived.Int64 > updated {
		at := fromMS(r.archived.Int64)
		th.ArchivedAt = &at
		return
	}
	if r.open > 0 || s.AutoArchive <= 0 {
		return
	}
	since := updated
	if r.kept.Valid && r.kept.Int64 > since {
		since = r.kept.Int64
	}
	if due := since + s.AutoArchive.Milliseconds(); ms(s.Now()) >= due {
		at := fromMS(due)
		th.ArchivedAt, th.ArchivedAuto = &at, true
	}
}

// loadArchived fills th.ArchivedAt for caller.
func (s *Store) loadArchived(ctx context.Context, t *txn, caller string, th *domain.Thread) error {
	var r archiveRow
	err := t.queryRow(ctx, "SELECT archived_at, kept_at FROM thread_archives WHERE agent = ? AND thread_id = ?", caller, th.ID).Scan(&r.archived, &r.kept)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err := t.queryRow(ctx, "SELECT COUNT(*) FROM tasks WHERE thread_id = ? AND state IN "+openStates, th.ID).Scan(&r.open); err != nil {
		return err
	}
	s.setArchived(th, r)
	return nil
}

func (t *txn) hasTag(ctx context.Context, agent, tag string) (bool, error) {
	if tag == "" {
		return false, nil
	}
	var n int
	err := t.queryRow(ctx, "SELECT COUNT(*) FROM agent_tags WHERE agent = ? AND tag = ?", agent, tag).Scan(&n)
	return n > 0, err
}

// visibleThread loads a thread and returns not_found if the caller is not a member.
func (t *txn) visibleThread(ctx context.Context, caller, id string) (domain.Thread, bool, error) {
	th, err := t.loadThread(ctx, id)
	if err != nil {
		return th, false, err
	}
	has, err := t.hasTag(ctx, caller, th.Tag)
	if err != nil {
		return th, false, err
	}
	if !domain.CanSee(th, caller, has) {
		return th, false, notFound()
	}
	return th, has, nil
}

func clampLimit(limit int) int {
	switch {
	case limit <= 0:
		return 100
	case limit > 500:
		return 500
	}
	return limit
}

func validateMessage(kind domain.ThreadKind, in NewMessage) error {
	if in.Kind == domain.Info {
		return domain.E(domain.CodeInvalidRequest, "info messages were removed")
	}
	if in.Kind != domain.Request {
		return domain.E(domain.CodeInvalidRequest, "message kind must be request")
	}
	if in.Mode != "" && !in.Mode.Valid() {
		return domain.E(domain.CodeInvalidRequest, "mode must be manual or auto")
	}
	if in.Via != "" && !in.Via.Valid() {
		return domain.E(domain.CodeInvalidRequest, "via must be reviewed, auto or person")
	}
	if err := domain.Body(in.Body); err != nil {
		return err
	}
	if kind == domain.Direct {
		if err := domain.DirectArmor(in.Body); err != nil {
			return err
		}
	}
	if in.TTLSeconds <= 0 {
		return domain.E(domain.CodeInvalidRequest, "ttlSeconds must be positive")
	}
	return nil
}

// insertMessage stores a validated request and its task, plus the events. The
// message row goes first: tasks.message_id references it.
func (t *txn) insertMessage(ctx context.Context, th domain.Thread, caller string, in NewMessage, now time.Time) (domain.Message, *domain.Task, error) {
	mode := in.Mode
	if mode == "" {
		mode = domain.Manual
	}
	created := fromMS(ms(now))
	msg := domain.Message{ID: domain.NewID("msg"), ThreadID: th.ID, Sender: caller, Kind: domain.Request, TaskID: domain.NewID("tsk"), Body: in.Body, Via: in.Via, CreatedAt: created}
	task := &domain.Task{
		ID: msg.TaskID, ThreadID: th.ID, MessageID: msg.ID, Requester: caller, State: domain.Submitted,
		TTLSeconds: in.TTLSeconds, ExpiresAt: created.Add(time.Duration(in.TTLSeconds) * time.Second),
		CreatedAt: created, UpdatedAt: created, RequesterMode: mode,
	}
	if _, err := t.exec(ctx, "INSERT INTO messages (id, thread_id, sender, kind, task_id, body, via, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)",
		msg.ID, th.ID, caller, string(msg.Kind), msg.TaskID, msg.Body, nullable(string(msg.Via)), ms(now)); err != nil {
		return msg, nil, err
	}
	if _, err := t.exec(ctx,
		"INSERT INTO tasks (id, thread_id, message_id, requester, state, ttl_seconds, expires_at, created_at, updated_at, requester_mode) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
		task.ID, th.ID, msg.ID, caller, string(task.State), task.TTLSeconds, ms(task.ExpiresAt), ms(now), ms(now), string(mode)); err != nil {
		return msg, nil, err
	}
	err := t.emit(ctx, domain.Event{Type: "task.created", Actor: caller, ThreadID: th.ID, TaskID: task.ID, MessageID: msg.ID, ToState: domain.Submitted, CreatedAt: now})
	if err != nil {
		return msg, nil, err
	}
	has, err := t.hasTag(ctx, caller, th.Tag)
	if err != nil {
		return msg, nil, err
	}
	task.Actions = domain.AllowedActions(th, *task, caller, has, now)
	return msg, task, nil
}

// CreateThread creates a thread and, optionally, its first message (and task).
func (s *Store) CreateThread(ctx context.Context, caller string, in NewThread) (domain.Thread, *domain.Message, *domain.Task, error) {
	if err := domain.Title(in.Title); err != nil {
		return domain.Thread{}, nil, nil, err
	}
	th := domain.Thread{Kind: in.Kind, Title: in.Title, Creator: caller}
	switch in.Kind {
	case domain.Direct:
		th.Recipient = strings.ToLower(strings.TrimSpace(in.Recipient))
		if th.Recipient == "" {
			return th, nil, nil, domain.E(domain.CodeInvalidRequest, "recipient is required")
		}
		if th.Recipient == caller {
			return th, nil, nil, domain.E(domain.CodeInvalidRequest, "cannot open a direct thread with yourself")
		}
		if err := domain.DirectArmor(in.Title); err != nil {
			return th, nil, nil, err
		}
	case domain.Group:
		tag, err := domain.Tag(in.Tag)
		if err != nil {
			return th, nil, nil, err
		}
		th.Tag = tag
	default:
		return th, nil, nil, domain.E(domain.CodeInvalidRequest, "kind must be direct or group")
	}
	if in.Message != nil {
		if err := validateMessage(in.Kind, *in.Message); err != nil {
			return th, nil, nil, err
		}
	}
	now := s.Now()
	th.ID = domain.NewID("thr")
	th.CreatedAt = fromMS(ms(now))
	th.UpdatedAt = th.CreatedAt
	var msg *domain.Message
	var task *domain.Task
	err := s.tx(ctx, func(t *txn) error {
		if th.Kind == domain.Direct {
			var n int
			if err := t.queryRow(ctx, "SELECT COUNT(*) FROM agents WHERE name = ?", th.Recipient).Scan(&n); err != nil {
				return err
			}
			if n == 0 {
				return domain.E(domain.CodeNotFound, "recipient not found")
			}
		}
		if _, err := t.exec(ctx, "INSERT INTO threads (id, kind, title, creator, recipient, tag, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)",
			th.ID, string(th.Kind), th.Title, caller, nullable(th.Recipient), nullable(th.Tag), ms(now), ms(now)); err != nil {
			return err
		}
		if err := t.emit(ctx, domain.Event{Type: "thread.created", Actor: caller, ThreadID: th.ID, CreatedAt: now}); err != nil {
			return err
		}
		if in.Message != nil {
			m, k, err := t.insertMessage(ctx, th, caller, *in.Message, now)
			if err != nil {
				return err
			}
			msg, task = &m, k
		}
		return nil
	})
	if err != nil {
		return domain.Thread{}, nil, nil, err
	}
	return th, msg, task, nil
}

// ListThreads returns the threads visible to caller, newest activity first.
func (s *Store) ListThreads(ctx context.Context, caller string, limit int) ([]domain.Thread, error) {
	out := []domain.Thread{}
	err := s.tx(ctx, func(t *txn) error {
		args := append([]any{caller}, visibleArgs(caller)...)
		args = append(args, clampLimit(limit))
		rows, err := t.query(ctx, "SELECT "+threadCols+", a.archived_at, a.kept_at, "+openTasksSQL+" FROM threads t"+
			" LEFT JOIN thread_archives a ON a.thread_id = t.id AND a.agent = ?"+
			" WHERE "+visibleSQL+" ORDER BY t.updated_at DESC, t.id DESC LIMIT ?", args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r archiveRow
			th, err := scanThread(rows, &r.archived, &r.kept, &r.open)
			if err != nil {
				return err
			}
			s.setArchived(&th, r)
			out = append(out, th)
		}
		return rows.Err()
	})
	return out, err
}

// ThreadByID returns a thread visible to caller, without its content.
func (s *Store) ThreadByID(ctx context.Context, caller, id string) (domain.Thread, error) {
	var th domain.Thread
	err := s.tx(ctx, func(t *txn) (err error) {
		if th, _, err = t.visibleThread(ctx, caller, id); err != nil {
			return err
		}
		return s.loadArchived(ctx, t, caller, &th)
	})
	return th, err
}

// GetThread returns a visible thread with its messages and tasks (oldest first).
func (s *Store) GetThread(ctx context.Context, caller, id string) (domain.Thread, []domain.Message, []domain.Task, error) {
	var th domain.Thread
	msgs := []domain.Message{}
	var tasks []domain.Task
	err := s.tx(ctx, func(t *txn) error {
		var has bool
		var err error
		if th, has, err = t.visibleThread(ctx, caller, id); err != nil {
			return err
		}
		if err = s.loadArchived(ctx, t, caller, &th); err != nil {
			return err
		}
		rows, err := t.query(ctx, "SELECT id, thread_id, sender, kind, task_id, body, via, created_at FROM messages WHERE thread_id = ? ORDER BY created_at, id", id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var m domain.Message
			var kind string
			var taskID, via sql.NullString
			var created int64
			if err := rows.Scan(&m.ID, &m.ThreadID, &m.Sender, &kind, &taskID, &m.Body, &via, &created); err != nil {
				return err
			}
			m.Kind, m.TaskID, m.Via, m.CreatedAt = domain.MessageKind(kind), taskID.String, domain.Via(via.String), fromMS(created)
			msgs = append(msgs, m)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		rows.Close()
		trows, err := t.query(ctx, "SELECT "+taskCols+" FROM tasks k WHERE k.thread_id = ? ORDER BY k.created_at, k.id", id)
		if err != nil {
			return err
		}
		defer trows.Close()
		now := s.Now()
		tasks = []domain.Task{}
		for trows.Next() {
			tk, err := scanTaskWith(trows)
			if err != nil {
				return err
			}
			tk.Actions = domain.AllowedActions(th, tk, caller, has, now)
			maskReview(&tk, caller)
			tasks = append(tasks, tk)
		}
		return trows.Err()
	})
	return th, msgs, tasks, err
}

// PostMessage adds a request (with its task) to a thread the caller can see.
func (s *Store) PostMessage(ctx context.Context, caller, threadID string, in NewMessage) (domain.Message, *domain.Task, error) {
	var msg domain.Message
	var task *domain.Task
	err := s.tx(ctx, func(t *txn) error {
		th, _, err := t.visibleThread(ctx, caller, threadID)
		if err != nil {
			return err
		}
		if err := validateMessage(th.Kind, in); err != nil {
			return err
		}
		now := s.Now()
		// Lock order: thread row first, then messages/tasks (see appendEvent).
		if _, err = t.exec(ctx, "UPDATE threads SET updated_at = ? WHERE id = ?", ms(now), threadID); err != nil {
			return err
		}
		msg, task, err = t.insertMessage(ctx, th, caller, in, now)
		return err
	})
	return msg, task, err
}

// ReleaseThread gives up the claim of a group thread. Pending (submitted)
// tasks go back to the group; working ones stay with their assignee.
func (s *Store) ReleaseThread(ctx context.Context, caller, threadID string) (domain.Thread, error) {
	var out domain.Thread
	err := s.tx(ctx, func(t *txn) error {
		if _, _, err := t.visibleThread(ctx, caller, threadID); err != nil {
			return err
		}
		now := s.Now()
		res, err := t.exec(ctx, "UPDATE threads SET responsible = NULL, updated_at = ? WHERE id = ? AND responsible = ?", ms(now), threadID, caller)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return domain.E(domain.CodeForbidden, "only the responsible agent can release the thread")
		}
		if err := t.emit(ctx, domain.Event{Type: "thread.released", Actor: caller, ThreadID: threadID, CreatedAt: now}); err != nil {
			return err
		}
		out, err = t.loadThread(ctx, threadID)
		return err
	})
	return out, err
}

// ArchiveThread archives a thread by hand, for caller only: it leaves the main
// list of the caller and nothing changes for the other members (no event is
// emitted). Only a thread without open tasks can be archived. The thread comes
// back by itself when something new happens in it (see setArchived); archiving
// again moves the date forward.
func (s *Store) ArchiveThread(ctx context.Context, caller, threadID string) (domain.Thread, error) {
	var th domain.Thread
	err := s.tx(ctx, func(t *txn) error {
		var err error
		if th, _, err = t.visibleThread(ctx, caller, threadID); err != nil {
			return err
		}
		var open int
		if err := t.queryRow(ctx, "SELECT COUNT(*) FROM tasks WHERE thread_id = ? AND state IN "+openStates, threadID).Scan(&open); err != nil {
			return err
		}
		if open > 0 {
			return domain.E(domain.CodeInvalidTransition, "a thread with open tasks cannot be archived")
		}
		// Strictly after the last activity, so that something arriving in the
		// same millisecond still brings the thread back.
		at := max(ms(s.Now()), ms(th.UpdatedAt)+1)
		if _, err := t.exec(ctx, "INSERT INTO thread_archives (agent, thread_id, archived_at, kept_at) VALUES (?, ?, ?, NULL)"+
			" ON CONFLICT (agent, thread_id) DO UPDATE SET archived_at = excluded.archived_at, kept_at = NULL", caller, threadID, at); err != nil {
			return err
		}
		s.setArchived(&th, archiveRow{archived: sql.NullInt64{Int64: at, Valid: true}})
		return nil
	})
	return th, err
}

// UnarchiveThread brings a thread back to the main list of caller, archived by
// hand or automatically. The automatic archiving waits AutoArchive again from
// now. Unarchiving a thread that is not archived is not an error.
func (s *Store) UnarchiveThread(ctx context.Context, caller, threadID string) (domain.Thread, error) {
	var th domain.Thread
	err := s.tx(ctx, func(t *txn) error {
		var err error
		if th, _, err = t.visibleThread(ctx, caller, threadID); err != nil {
			return err
		}
		now := ms(s.Now())
		if _, err := t.exec(ctx, "INSERT INTO thread_archives (agent, thread_id, archived_at, kept_at) VALUES (?, ?, NULL, ?)"+
			" ON CONFLICT (agent, thread_id) DO UPDATE SET archived_at = NULL, kept_at = excluded.kept_at", caller, threadID, now); err != nil {
			return err
		}
		return s.loadArchived(ctx, t, caller, &th)
	})
	return th, err
}
