package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"asterism/internal/domain"
)

const taskCols = "k.id, k.thread_id, k.message_id, k.requester, k.assignee, k.state, k.ttl_seconds, k.expires_at, k.created_at, k.updated_at, k.accepted_at, k.finished_at," +
	" k.requester_mode, k.assignee_mode, k.verdict, k.accept_alerts_high, k.accept_alerts_medium"

// scanTaskWith scans the task columns followed by any extra destinations.
//
// The task it returns carries Verdict and AcceptAlerts as stored. They are
// for the assignee only: every method of the Store that hands a task to a
// caller goes through maskReview first, so the raw task never leaves the package.
func scanTaskWith(sc scanner, extra ...any) (domain.Task, error) {
	var tk domain.Task
	var assignee, assigneeMode, verdict sql.NullString
	var state, requesterMode string
	var expires, created, updated int64
	var accepted, finished, alertsHigh, alertsMedium sql.NullInt64
	dest := append([]any{&tk.ID, &tk.ThreadID, &tk.MessageID, &tk.Requester, &assignee, &state, &tk.TTLSeconds,
		&expires, &created, &updated, &accepted, &finished,
		&requesterMode, &assigneeMode, &verdict, &alertsHigh, &alertsMedium}, extra...)
	if err := sc.Scan(dest...); err != nil {
		return tk, err
	}
	tk.Assignee, tk.State = assignee.String, domain.State(state)
	tk.ExpiresAt, tk.CreatedAt, tk.UpdatedAt = fromMS(expires), fromMS(created), fromMS(updated)
	tk.AcceptedAt, tk.FinishedAt = optMS(accepted), optMS(finished)
	tk.RequesterMode, tk.AssigneeMode = domain.Mode(requesterMode), domain.Mode(assigneeMode.String)
	tk.Verdict = domain.Verdict(verdict.String)
	if alertsHigh.Valid && alertsMedium.Valid {
		tk.AcceptAlerts = &domain.Alerts{High: alertsHigh.Int64, Medium: alertsMedium.Int64}
	}
	return tk, nil
}

// maskReview drops the fields only the assignee may see (the evaluator's
// verdict and the alerts counted at the accept) when caller is anyone else:
// the requester, a member of the group or a bystander. The database keeps
// them for audit. No event carries them.
func maskReview(tk *domain.Task, caller string) {
	if tk.Assignee == "" || caller != tk.Assignee {
		tk.Verdict, tk.AcceptAlerts = "", nil
	}
}

// loadTask returns a task and its thread, or not_found.
func (t *txn) loadTask(ctx context.Context, id string) (domain.Task, domain.Thread, error) {
	row := t.queryRow(ctx, "SELECT "+taskCols+", "+threadCols+" FROM tasks k JOIN threads t ON t.id = k.thread_id WHERE k.id = ?", id)
	return scanTaskThread(row)
}

func scanTaskThread(sc scanner) (domain.Task, domain.Thread, error) {
	var th domain.Thread
	var kind string
	var recipient, tag, responsible sql.NullString
	var created, updated int64
	tk, err := scanTaskWith(sc, &th.ID, &kind, &th.Title, &th.Creator, &recipient, &tag, &responsible, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return tk, th, notFound()
	}
	if err != nil {
		return tk, th, err
	}
	th.Kind = domain.ThreadKind(kind)
	th.Recipient, th.Tag, th.Responsible = recipient.String, tag.String, responsible.String
	th.CreatedAt, th.UpdatedAt = fromMS(created), fromMS(updated)
	return tk, th, nil
}

// GetTask returns a task whose thread the caller can see, with the caller's
// actions. Verdict and AcceptAlerts are filled only for the task's assignee.
func (s *Store) GetTask(ctx context.Context, caller, id string) (domain.Task, error) {
	var tk domain.Task
	err := s.tx(ctx, func(t *txn) error {
		var th domain.Thread
		var err error
		if tk, th, err = t.loadTask(ctx, id); err != nil {
			return err
		}
		has, err := t.hasTag(ctx, caller, th.Tag)
		if err != nil {
			return err
		}
		if !domain.CanSee(th, caller, has) {
			return notFound()
		}
		tk.Actions = domain.AllowedActions(th, tk, caller, has, s.Now())
		maskReview(&tk, caller)
		return nil
	})
	return tk, err
}

// ListTasks returns visible tasks, newest first (Verdict and AcceptAlerts only
// for tasks assigned to the caller). state filters by state when not empty. With actionable, only tasks on which the caller has at least one
// action are returned; the limit applies after that filter.
func (s *Store) ListTasks(ctx context.Context, caller string, state domain.State, actionable bool, limit int) ([]domain.Task, error) {
	limit = clampLimit(limit)
	out := []domain.Task{}
	err := s.tx(ctx, func(t *txn) error {
		mine := map[string]bool{}
		trows, err := t.query(ctx, "SELECT tag FROM agent_tags WHERE agent = ?", caller)
		if err != nil {
			return err
		}
		for trows.Next() {
			var tag string
			if err := trows.Scan(&tag); err != nil {
				trows.Close()
				return err
			}
			mine[tag] = true
		}
		trows.Close()
		if err := trows.Err(); err != nil {
			return err
		}

		q := "SELECT " + taskCols + ", " + threadCols + " FROM tasks k JOIN threads t ON t.id = k.thread_id WHERE " + visibleSQL
		args := visibleArgs(caller)
		if state != "" {
			q += " AND k.state = ?"
			args = append(args, string(state))
		}
		if actionable {
			q += " AND k.state IN ('submitted', 'working', 'input-required')"
		}
		q += " ORDER BY k.created_at DESC, k.id DESC"
		if !actionable {
			q += " LIMIT ?"
			args = append(args, limit)
		}
		rows, err := t.query(ctx, q, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		now := s.Now()
		for rows.Next() {
			tk, th, err := scanTaskThread(rows)
			if err != nil {
				return err
			}
			tk.Actions = domain.AllowedActions(th, tk, caller, mine[th.Tag], now)
			maskReview(&tk, caller)
			if actionable && len(tk.Actions) == 0 {
				continue
			}
			out = append(out, tk)
			if len(out) == limit {
				break
			}
		}
		return rows.Err()
	})
	return out, err
}

var eventByAction = map[domain.Action]string{
	domain.Accept:       "task.accepted",
	domain.Reject:       "task.rejected",
	domain.Complete:     "task.completed",
	domain.Fail:         "task.failed",
	domain.Cancel:       "task.canceled",
	domain.RequestInput: "task.input_required",
	domain.ProvideInput: "task.resumed",
}

// TransitionIn carries the optional inputs of an action.
type TransitionIn struct {
	// Body becomes a message of the same transaction: required for complete,
	// request-input and provide-input, optional for reject, fail and cancel,
	// ignored for accept.
	Body string
	// Via records how the message left the client ("" when unknown).
	Via domain.Via
	// Mode and the alerts apply to accept only: the assignee's mode ("" means
	// manual) and the alerts counted when accepting (not negative).
	Mode                     domain.Mode
	AlertsHigh, AlertsMedium int64
}

// Transition applies an action with a body and nothing else; see TransitionWith.
func (s *Store) Transition(ctx context.Context, caller, taskID string, a domain.Action, body string) (domain.Task, *domain.Message, error) {
	return s.TransitionWith(ctx, caller, taskID, a, TransitionIn{Body: body})
}

// TransitionWith applies an action to a task. A non-empty body becomes a
// message of the same transaction: kind context-request for request-input,
// context for provide-input and response for the others.
//
// provide-input on a submitted task is a supplement from the requester: the
// state stays submitted and the only event is message.created.
//
// domain.Check runs first only to produce a precise error; the conditional
// UPDATEs below are what actually guard against concurrent callers.
//
// The returned task has Verdict and AcceptAlerts only when caller is its assignee.
func (s *Store) TransitionWith(ctx context.Context, caller, taskID string, a domain.Action, in TransitionIn) (domain.Task, *domain.Message, error) {
	if in.Via != "" && !in.Via.Valid() {
		return domain.Task{}, nil, domain.E(domain.CodeInvalidRequest, "via must be reviewed, auto or person")
	}
	mode := in.Mode
	if a == domain.Accept {
		if mode == "" {
			mode = domain.Manual
		}
		if !mode.Valid() {
			return domain.Task{}, nil, domain.E(domain.CodeInvalidRequest, "mode must be manual or auto")
		}
		if in.AlertsHigh < 0 || in.AlertsMedium < 0 {
			return domain.Task{}, nil, domain.E(domain.CodeInvalidRequest, "alerts must not be negative")
		}
	}
	var out domain.Task
	var msg *domain.Message
	err := s.tx(ctx, func(t *txn) error {
		body := in.Body
		now := s.Now()
		tk, th, err := t.loadTask(ctx, taskID)
		if err != nil {
			return err
		}
		has, err := t.hasTag(ctx, caller, th.Tag)
		if err != nil {
			return err
		}
		if err := domain.Check(a, th, tk, caller, has, now); err != nil {
			return err
		}
		if a == domain.Accept {
			body = ""
		}
		if a == domain.Complete || a == domain.RequestInput || a == domain.ProvideInput || body != "" {
			if err := domain.Body(body); err != nil {
				return err
			}
			if th.Kind == domain.Direct {
				if err := domain.DirectArmor(body); err != nil {
					return err
				}
			}
		}
		_, to := domain.Transition(a)
		supplement := a == domain.ProvideInput && tk.State == domain.Submitted
		if supplement {
			to = domain.Submitted
		}

		if a == domain.Accept && th.Kind == domain.Group && th.Responsible == "" {
			res, err := t.exec(ctx, "UPDATE threads SET responsible = ?, updated_at = ? WHERE id = ? AND (responsible IS NULL OR responsible = ?)",
				caller, ms(now), th.ID, caller)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return domain.E(domain.CodeThreadClaimed, "thread already claimed by another agent")
			}
			if err := t.emit(ctx, domain.Event{Type: "thread.claimed", Actor: caller, ThreadID: th.ID, CreatedAt: now}); err != nil {
				return err
			}
		} else if _, err := t.exec(ctx, "UPDATE threads SET updated_at = ? WHERE id = ?", ms(now), th.ID); err != nil {
			// Lock order: thread row, then task row (see appendEvent).
			return err
		}

		set := "state = ?, updated_at = ?"
		args := []any{string(to), ms(now)}
		if supplement {
			set, args = "updated_at = ?", []any{ms(now)}
		}
		if a == domain.Accept {
			set += ", assignee = ?, accepted_at = ?, assignee_mode = ?, accept_alerts_high = ?, accept_alerts_medium = ?"
			args = append(args, caller, ms(now), string(mode), in.AlertsHigh, in.AlertsMedium)
		}
		if to.Terminal() {
			set += ", finished_at = ?"
			args = append(args, ms(now))
		}
		where := " WHERE id = ? AND state = ?"
		args = append(args, tk.ID, string(tk.State))
		if tk.State == domain.Submitted {
			where += " AND expires_at > ?"
			args = append(args, ms(now))
		}
		res, err := t.exec(ctx, "UPDATE tasks SET "+set+where, args...)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return domain.E(domain.CodeInvalidTransition, "task state changed concurrently")
		}

		if body != "" {
			kind := domain.Response
			switch a {
			case domain.RequestInput:
				kind = domain.ContextRequest
			case domain.ProvideInput:
				kind = domain.Context
			}
			m := domain.Message{ID: domain.NewID("msg"), ThreadID: th.ID, Sender: caller, Kind: kind, TaskID: tk.ID, Body: body, Via: in.Via, CreatedAt: fromMS(ms(now))}
			if _, err := t.exec(ctx, "INSERT INTO messages (id, thread_id, sender, kind, task_id, body, via, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)",
				m.ID, m.ThreadID, caller, string(m.Kind), m.TaskID, m.Body, nullable(string(m.Via)), ms(now)); err != nil {
				return err
			}
			if err := t.emit(ctx, domain.Event{Type: "message.created", Actor: caller, ThreadID: th.ID, TaskID: tk.ID, MessageID: m.ID, CreatedAt: now}); err != nil {
				return err
			}
			msg = &m
		}
		if !supplement {
			if err := t.emit(ctx, domain.Event{Type: eventByAction[a], Actor: caller, ThreadID: th.ID, TaskID: tk.ID, FromState: tk.State, ToState: to, CreatedAt: now}); err != nil {
				return err
			}
		}
		out, th, err = t.loadTask(ctx, tk.ID)
		if err != nil {
			return err
		}
		out.Actions = domain.AllowedActions(th, out, caller, has, now)
		maskReview(&out, caller)
		return nil
	})
	if err != nil {
		return domain.Task{}, nil, err
	}
	return out, msg, nil
}

// reviewTask loads a task for SetMode and SetVerdict: not_found unless the
// caller is a member of its thread, invalid_transition once it is terminal.
func (t *txn) reviewTask(ctx context.Context, caller, taskID string) (domain.Task, error) {
	tk, th, err := t.loadTask(ctx, taskID)
	if err != nil {
		return tk, err
	}
	has, err := t.hasTag(ctx, caller, th.Tag)
	if err != nil {
		return tk, err
	}
	if !domain.CanSee(th, caller, has) {
		return tk, notFound()
	}
	return tk, nil
}

// touchTask runs an UPDATE on one open task and emits the event. Only the
// tasks row is written (then the event, at commit): threads is not locked, so
// the order threads, tasks, counters still holds.
func (t *txn) touchTask(ctx context.Context, caller string, tk domain.Task, set string, now time.Time, event string, val any) error {
	where := " WHERE id = ? AND state = ?"
	args := []any{val, ms(now), tk.ID, string(tk.State)}
	if tk.State == domain.Submitted {
		// Same guard as TransitionWith: a submitted task past its ttl is
		// about to be expired, so it takes no change.
		where += " AND expires_at > ?"
		args = append(args, ms(now))
	}
	res, err := t.exec(ctx, "UPDATE tasks SET "+set+", updated_at = ?"+where, args...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return domain.E(domain.CodeInvalidTransition, "task state changed concurrently")
	}
	return t.emit(ctx, domain.Event{Type: event, Actor: caller, ThreadID: tk.ThreadID, TaskID: tk.ID, CreatedAt: now})
}

// reload returns the task as the caller may see it.
func (t *txn) reload(ctx context.Context, caller, taskID string, now time.Time) (domain.Task, error) {
	out, th, err := t.loadTask(ctx, taskID)
	if err != nil {
		return out, err
	}
	has, err := t.hasTag(ctx, caller, th.Tag)
	if err != nil {
		return out, err
	}
	out.Actions = domain.AllowedActions(th, out, caller, has, now)
	maskReview(&out, caller)
	return out, nil
}

// SetMode changes the caller's mode on a task: the requester's or the
// assignee's. Any other member is forbidden, a non member gets not_found and
// a terminal task invalid_transition.
func (s *Store) SetMode(ctx context.Context, caller, taskID string, m domain.Mode) (domain.Task, error) {
	if !m.Valid() {
		return domain.Task{}, domain.E(domain.CodeInvalidRequest, "mode must be manual or auto")
	}
	var out domain.Task
	err := s.tx(ctx, func(t *txn) error {
		now := s.Now()
		tk, err := t.reviewTask(ctx, caller, taskID)
		if err != nil {
			return err
		}
		var col string
		switch caller {
		case tk.Requester:
			col = "requester_mode"
		case tk.Assignee:
			col = "assignee_mode"
		default:
			return domain.E(domain.CodeForbidden, "only the requester or the assignee can change the mode")
		}
		if tk.State.Terminal() {
			return domain.E(domain.CodeInvalidTransition, "cannot change the mode of a task in state %s", tk.State)
		}
		if tk.State == domain.Submitted && !now.Before(tk.ExpiresAt) {
			return domain.E(domain.CodeTaskExpired, "task expired")
		}
		if err := t.touchTask(ctx, caller, tk, col+" = ?", now, "task.mode_changed", string(m)); err != nil {
			return err
		}
		out, err = t.reload(ctx, caller, taskID, now)
		return err
	})
	return out, err
}

// SetVerdict records the evaluator's verdict. Only the assignee may, while the
// task is working or waiting for input, and it can be written again at every
// round. The verdict is stored for the audit and shown back only to the
// assignee; the event task.evaluated does not carry it.
func (s *Store) SetVerdict(ctx context.Context, caller, taskID string, v domain.Verdict) (domain.Task, error) {
	if !v.Valid() {
		return domain.Task{}, domain.E(domain.CodeInvalidRequest, "verdict must be seguro, suspeito or fora_da_atuacao")
	}
	var out domain.Task
	err := s.tx(ctx, func(t *txn) error {
		now := s.Now()
		tk, err := t.reviewTask(ctx, caller, taskID)
		if err != nil {
			return err
		}
		if tk.Assignee == "" || caller != tk.Assignee {
			return domain.E(domain.CodeForbidden, "only the assignee can set the verdict")
		}
		if tk.State != domain.Working && tk.State != domain.InputRequired {
			return domain.E(domain.CodeInvalidTransition, "cannot set the verdict of a task in state %s", tk.State)
		}
		if err := t.touchTask(ctx, caller, tk, "verdict = ?", now, "task.evaluated", string(v)); err != nil {
			return err
		}
		out, err = t.reload(ctx, caller, taskID, now)
		return err
	})
	return out, err
}
