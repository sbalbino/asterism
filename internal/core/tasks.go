package core

import (
	"context"
	"errors"
	"fmt"
	"time"

	"asterism/internal/client"
	"asterism/internal/domain"
	"asterism/internal/home"
	"asterism/internal/runner"
)

// Tasks lists tasks, without the ones this client refused locally.
func (s *Session) Tasks(ctx context.Context, state domain.State, actionable bool, limit int) ([]client.Task, error) {
	ts, err := s.API.Tasks(ctx, state, actionable, limit)
	if err != nil {
		return nil, err
	}
	dismissed, err := s.Home.Dismissed()
	if err != nil {
		return nil, err
	}
	out := ts[:0]
	for _, t := range ts {
		if !dismissed[t.ID] {
			out = append(out, t)
		}
	}
	return out, nil
}

// AcceptIn is what the assignee decides when claiming a task: its mode
// (empty = manual) and how many pre-check alerts it saw and accepted.
// Alerts, Authorize and ConfirmNotSafe are only for AcceptEvaluated: the alerts
// the evaluator assesses, the last check before the accept, and the person's
// permission to accept a request the evaluator did not call "seguro" (see there).
type AcceptIn struct {
	Mode           domain.Mode
	High, Medium   int
	Alerts         []runner.AlertIn
	Authorize      func(runner.Verdict) error
	ConfirmNotSafe func(runner.Verdict) error
}

// AcceptWith claims the task with the assignee's mode and the alerts it acknowledged.
func (s *Session) AcceptWith(ctx context.Context, taskID string, in AcceptIn) (client.Task, error) {
	if in.Mode != "" && !in.Mode.Valid() {
		return client.Task{}, fmt.Errorf("invalid mode %q", in.Mode)
	}
	if in.High < 0 || in.Medium < 0 {
		return client.Task{}, errors.New("alert counts cannot be negative")
	}
	t, _, err := s.API.Accept(ctx, taskID, client.AcceptIn{Mode: in.Mode, Alerts: client.Alerts{High: in.High, Medium: in.Medium}})
	return t, err
}

// workProfile loads the profile and requires a workdir.
func (s *Session) workProfile() (home.Profile, error) {
	prof, err := s.Home.LoadProfile()
	if err != nil {
		return home.Profile{}, err
	}
	if runner.RunWorkdir(prof) == "" {
		return home.Profile{}, errors.New("profile has no workdir; set it with: asterism profile --workdir DIR")
	}
	return prof, nil
}

// runnerInput is what the local agent sees of the task: the thread up to the
// request, plus the later messages of this task (context requests and the
// context given), in order.
func (s *Session) runnerInput(ctx context.Context, task client.Task) (runner.Input, error) {
	v, err := s.Thread(ctx, task.ContextID)
	if err != nil {
		return runner.Input{}, err
	}
	in := runner.Input{ThreadID: v.Thread.ID, TaskID: task.ID, Title: v.Thread.Title, Requester: task.Requester}
	atRequest := false
	for _, m := range v.Messages {
		if atRequest && m.TaskID != task.ID {
			continue
		}
		in.Messages = append(in.Messages, runner.Msg{Sender: m.Sender, Kind: m.Kind, CreatedAt: m.CreatedAt, Body: m.Body})
		if m.ID == task.MessageID {
			atRequest = true
		}
	}
	return in, nil
}

// Execute runs the profile's command on the whole thread of the task and
// saves the draft. A failure of the command is kept in Draft.Error, not
// returned. The task stays working: a person (or the auto mode) decides what
// happens next. It does not evaluate the request; see Process.
func (s *Session) Execute(ctx context.Context, taskID string) (home.Draft, error) {
	prof, err := s.workProfile()
	if err != nil {
		return home.Draft{}, err
	}
	task, err := s.API.Task(ctx, taskID)
	if err != nil {
		return home.Draft{}, err
	}
	in, err := s.runnerInput(ctx, task)
	if err != nil {
		return home.Draft{}, err
	}
	return s.execute(ctx, prof, in)
}

func (s *Session) execute(ctx context.Context, prof home.Profile, in runner.Input) (home.Draft, error) {
	d := home.Draft{TaskID: in.TaskID, ThreadID: in.ThreadID, CreatedAt: time.Now().UTC(), Kind: home.DraftResponse}
	out, err := runner.Run(ctx, prof, s.Home.Dir, in)
	if ctx.Err() != nil {
		return home.Draft{}, ctx.Err()
	}
	if err != nil {
		d.Error = err.Error()
	} else {
		d.Kind, d.Body = runner.ParseOutput(out)
		if d.Body == "" {
			// The marker without a question: there is nothing to ask, so the
			// raw text stays as an ordinary answer for a person to read.
			d.Kind, d.Body = home.DraftResponse, out
		}
	}
	if err := s.Home.SaveDraft(d); err != nil {
		return home.Draft{}, err
	}
	return d, nil
}

// act runs a transition; a non-empty body is encrypted when the thread is
// direct. via records how the message left this client ("" = not told).
func (s *Session) act(ctx context.Context, taskID string, a domain.Action, body string, via domain.Via) (client.Thread, error) {
	task, err := s.API.Task(ctx, taskID)
	if err != nil {
		return client.Thread{}, err
	}
	t, _, _, err := s.API.Thread(ctx, task.ContextID)
	if err != nil {
		return client.Thread{}, err
	}
	if body != "" {
		if body, err = s.sealBody(ctx, t, body); err != nil {
			return t, err
		}
	}
	_, _, err = s.API.Act(ctx, taskID, a, client.ActIn{Body: body, Via: via})
	return t, err
}

// afterFailedSend decides what a failed send means for the local entry kept
// for it (a draft or an outbox message, named by what). dead says the entry
// has no reader left, because the task expired or is in a terminal state, and
// can go. When the server only refuses the transition while the task is still
// alive (say, it was accepted after a complement was queued), the entry must
// stay so the person's text is not lost, and the error says so.
func (s *Session) afterFailedSend(ctx context.Context, taskID string, err error, what string) (dead bool, out error) {
	var ae *client.APIError
	if !errors.As(err, &ae) {
		return false, err
	}
	switch ae.Code {
	case domain.CodeTaskExpired:
		return true, err
	case domain.CodeInvalidTransition:
		if t, terr := s.API.Task(ctx, taskID); terr == nil && t.State.Terminal() {
			return true, err
		}
		return false, fmt.Errorf("the task cannot take this message in its current state; the %s was kept (send it another way or discard it): %w", what, err)
	}
	return false, err
}

// Reject refuses a request. In a group without a responsible agent the
// server answers forbidden: the refusal then stays local (local=true).
func (s *Session) Reject(ctx context.Context, taskID, body string) (local bool, err error) {
	return s.reject(ctx, taskID, body, "")
}

func (s *Session) reject(ctx context.Context, taskID, body string, via domain.Via) (local bool, err error) {
	t, err := s.act(ctx, taskID, domain.Reject, body, via)
	var ae *client.APIError
	if errors.As(err, &ae) && ae.Code == domain.CodeForbidden && t.Kind == domain.Group && t.Responsible == "" {
		if err := s.Home.Dismiss(taskID); err != nil {
			return false, err
		}
		local, err = true, nil
	}
	// A network failure keeps the draft; a task that is over has nothing left
	// to answer, so its draft goes too.
	if err != nil {
		var dead bool
		if dead, err = s.afterFailedSend(ctx, taskID, err, "draft"); dead {
			_ = s.Home.DeleteDraft(taskID)
		}
		return local, err
	}
	return local, s.Home.DeleteDraft(taskID)
}

// Complete answers the request (the body is required) and drops the draft.
func (s *Session) Complete(ctx context.Context, taskID, body string) error {
	if _, err := s.act(ctx, taskID, domain.Complete, body, ""); err != nil {
		return err
	}
	_ = s.Home.ClearNoAgent(taskID)
	return s.Home.DeleteDraft(taskID)
}

// Fail marks the task failed and drops the draft.
func (s *Session) Fail(ctx context.Context, taskID, body string) error {
	if _, err := s.act(ctx, taskID, domain.Fail, body, ""); err != nil {
		return err
	}
	_ = s.Home.ClearNoAgent(taskID)
	return s.Home.DeleteDraft(taskID)
}

// Cancel withdraws a request I made.
func (s *Session) Cancel(ctx context.Context, taskID, body string) error {
	_, err := s.act(ctx, taskID, domain.Cancel, body, "")
	return err
}
