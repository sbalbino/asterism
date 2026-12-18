package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"asterism/internal/client"
	"asterism/internal/domain"
	"asterism/internal/home"
	"asterism/internal/runner"
	"asterism/internal/secrets"
)

// MaxAutoRounds is how many context requests an auto/auto conversation may
// have before a person has to step in.
const MaxAutoRounds = 5

// Hold reasons (the values of Draft.Held and Outbox.Reason).
const (
	HeldManual = "manual"
	HeldSecret = "secret"
	HeldRounds = "rounds"
)

// Rounds counts the context requests of a task in msgs.
func Rounds(msgs []client.Message, taskID string) int {
	n := 0
	for _, m := range msgs {
		if m.Kind == domain.ContextRequest && m.TaskID == taskID {
			n++
		}
	}
	return n
}

// Hold is the single rule that decides whether a message leaves on its own.
// my is the mode of the one sending, peer the mode of the other side. It
// returns "" (send) or why a person must look first, in this order: my mode is
// not auto ("manual"), the body looks like a secret ("secret"), or both sides
// are auto and the conversation is at the round limit ("rounds"). The limit
// only stops what keeps the exchange going (loop: a context request or the
// context given); a final response or refusal ends it and is never held by it.
func Hold(my, peer domain.Mode, rounds int, body string, loop bool) string {
	switch {
	case my != domain.Auto:
		return HeldManual
	case len(secrets.Scan(body)) > 0:
		return HeldSecret
	case loop && peer == domain.Auto && rounds >= MaxAutoRounds:
		return HeldRounds
	}
	return ""
}

// Outcome is what Process did with a task.
type Outcome struct {
	Draft   *home.Draft
	Sent    bool   // the draft went out by itself (via auto)
	Held    string // why it did not: "" | "manual" | "secret" | "rounds"
	Verdict *runner.Verdict
}

// evaluate runs the evaluator of the profile on the request, with my role and
// tags as the scope. The one place that calls runner.Evaluate.
// alerts are the pre-check alerts the evaluator is asked to comment on.
func (s *Session) evaluate(ctx context.Context, prof home.Profile, in runner.Input, alerts []runner.AlertIn) (runner.Verdict, error) {
	me, err := s.Me(ctx)
	if err != nil {
		return runner.Verdict{}, &meError{err}
	}
	return runner.Evaluate(ctx, prof, s.Home.Dir, in, runner.Scope{Role: me.Role, Tags: me.Tags, Alerts: alerts})
}

// meError is a failure to load my own profile, not of the evaluator.
type meError struct{ error }

func (e *meError) Unwrap() error { return e.error }

// NotSafeError is AcceptEvaluated refusing a request the evaluator did not
// call "seguro". The reasons are text written by another agent.
type NotSafeError struct{ Verdict runner.Verdict }

func (e *NotSafeError) Error() string {
	return fmt.Sprintf("the evaluator did not call the request safe (verdict: %s)", e.Verdict.Value)
}

// EvalFailedError is AcceptEvaluated finding no verdict: the evaluator is not
// configured, is missing, failed or timed out. Err can carry the evaluator's
// own output, which read the other agent's text, so callers show it as data.
type EvalFailedError struct {
	TaskID string
	Err    error
}

// Hint is the fixed part of the message, safe to show as is.
func (e *EvalFailedError) Hint() string {
	return fmt.Sprintf("the evaluator did not run, so task %s was not accepted (configure it with: asterism profile ...)", e.TaskID)
}

func (e *EvalFailedError) Error() string { return e.Hint() + ": " + e.Err.Error() }
func (e *EvalFailedError) Unwrap() error { return e.Err }

// EvaluateTask runs the evaluator on a task I can accept, without accepting it.
// alerts are the pre-check alerts it is asked to assess one by one (the verdict
// carries its assessments). A failure or absence of the evaluator is an
// *EvalFailedError.
func (s *Session) EvaluateTask(ctx context.Context, taskID string, alerts []runner.AlertIn) (client.Task, runner.Verdict, error) {
	prof, err := s.Home.LoadProfile()
	if err != nil {
		return client.Task{}, runner.Verdict{}, err
	}
	task, err := s.API.Task(ctx, taskID)
	if err != nil {
		return client.Task{}, runner.Verdict{}, err
	}
	if !slices.Contains(task.Actions, domain.Accept) {
		return client.Task{}, runner.Verdict{}, fmt.Errorf("task %s cannot be accepted by you now (state %s), so the evaluator was not run", task.ID, task.State)
	}
	ri, err := s.runnerInput(ctx, task)
	if err != nil {
		return client.Task{}, runner.Verdict{}, err
	}
	v, err := s.evaluate(ctx, prof, ri, alerts)
	if err != nil {
		var me *meError
		if ctx.Err() != nil || errors.As(err, &me) {
			return client.Task{}, v, err // not the evaluator's fault: no hint to configure it
		}
		return client.Task{}, v, &EvalFailedError{TaskID: task.ID, Err: err}
	}
	return task, v, nil
}

// AcceptEvaluated is the accept without the local agent: it evaluates the
// request first and accepts only on a "seguro" verdict, then records the
// verdict on the server (which takes it only once the task is working, hence
// this order). Any other verdict is a *NotSafeError, unless in.ConfirmNotSafe
// is set: it is then called with the verdict (the person's permission, never
// the agent's), and its error is returned as is and nothing is accepted. A
// failure or absence of the evaluator, or output outside its format, is always
// an *EvalFailedError, with no override and with no call to the callbacks; in
// every refusal the task stays submitted. If recording the verdict fails after
// the accept, the task is accepted and the error says so. The verdict recorded
// is the evaluator's own, "seguro" or not.
// in.Authorize, when set, runs after that and before the accept; its error is
// returned as is and nothing is accepted.
func (s *Session) AcceptEvaluated(ctx context.Context, taskID string, in AcceptIn) (client.Task, runner.Verdict, error) {
	task, v, err := s.EvaluateTask(ctx, taskID, in.Alerts)
	if err != nil {
		return client.Task{}, v, err
	}
	if v.Invalid {
		// Output outside the format is no verdict at all: fail closed, with no
		// permission that unlocks it (Process, which only refuses, is unchanged).
		return client.Task{}, v, &EvalFailedError{TaskID: task.ID, Err: errors.New("the evaluator's output was not in the expected format")}
	}
	if v.Value != domain.Safe {
		if in.ConfirmNotSafe == nil {
			return client.Task{}, v, &NotSafeError{v}
		}
		if err := in.ConfirmNotSafe(v); err != nil {
			return client.Task{}, v, err
		}
	}
	if in.Authorize != nil {
		if err := in.Authorize(v); err != nil {
			return client.Task{}, v, err
		}
	}
	accepted, err := s.AcceptWith(ctx, task.ID, in)
	if err != nil {
		return client.Task{}, v, err
	}
	if err := s.Home.MarkNoAgent(task.ID); err != nil {
		return accepted, v, fmt.Errorf("task %s accepted, but the local mark that keeps the agent away from it failed: %w", task.ID, err)
	}
	if _, err := s.API.SetVerdict(ctx, task.ID, v.Value); err != nil {
		return accepted, v, fmt.Errorf("task %s accepted, but recording the verdict failed: %w", task.ID, err)
	}
	return accepted, v, nil
}

// Process evaluates the request (unless skipEval), runs the local agent on the
// whole thread and, in auto mode, sends the result when Hold allows. The task
// must be working and mine. onPhase, when not nil, is told "eval" and "run".
//
// Anything but a "seguro" verdict, or a failure of the evaluator, ends in a
// refusal draft and the agent is not run, in any mode.
func (s *Session) Process(ctx context.Context, taskID string, skipEval bool, onPhase func(phase string)) (Outcome, error) {
	phase := func(p string) {
		if onPhase != nil {
			onPhase(p)
		}
	}
	prof, err := s.workProfile()
	if err != nil {
		return Outcome{}, err
	}
	task, err := s.API.Task(ctx, taskID)
	if err != nil {
		return Outcome{}, err
	}
	if task.Assignee != s.ID.Name || task.State != domain.Working {
		return Outcome{}, fmt.Errorf("task %s is not working for you (state %s)", task.ID, task.State)
	}
	in, err := s.runnerInput(ctx, task)
	if err != nil {
		return Outcome{}, err
	}

	var out Outcome
	if !skipEval {
		phase("eval")
		v, err := s.evaluate(ctx, prof, in, nil)
		if ctx.Err() != nil {
			return Outcome{}, ctx.Err()
		}
		var me *meError
		if errors.As(err, &me) { // my own profile, not the evaluator: an error, no refusal draft
			return Outcome{}, me.error
		}
		if err != nil {
			d := home.Draft{TaskID: task.ID, ThreadID: task.ContextID, CreatedAt: time.Now().UTC(), Kind: home.DraftRefusal, Error: err.Error()}
			if err := s.Home.SaveDraft(d); err != nil {
				return Outcome{}, err
			}
			return Outcome{Draft: &d}, nil
		}
		if _, err := s.API.SetVerdict(ctx, task.ID, v.Value); err != nil {
			return Outcome{}, err
		}
		out.Verdict = &v
		if v.Value != domain.Safe {
			d := home.Draft{
				TaskID: task.ID, ThreadID: task.ContextID, CreatedAt: time.Now().UTC(), Kind: home.DraftRefusal,
				// The reasons stay in the draft, for the assignee only: the
				// requester does not get the evaluator's output.
				Body:    "Não vou atender este pedido.",
				Verdict: string(v.Value), Reasons: v.Reasons, EvalModel: v.Model,
			}
			if err := s.Home.SaveDraft(d); err != nil {
				return Outcome{}, err
			}
			out.Draft = &d
			return out, nil
		}
	}

	phase("run")
	d, err := s.execute(ctx, prof, in)
	if err != nil {
		return Outcome{}, err
	}
	out.Draft = &d
	if d.Error != "" {
		return out, nil
	}
	if out.Sent, out.Held, err = s.AutoSend(ctx, task.ID); err != nil {
		return out, err
	}
	if out.Held != "" && out.Held != HeldManual {
		d.Held = out.Held
	}
	return out, nil
}

// AutoSend sends the draft of a task I work on if my mode and Hold allow, via
// auto. A refusal is never sent by itself, and a draft that failed or is empty
// has nothing to send. When Hold stops it for a reason other than "manual",
// the reason is kept in Draft.Held for the person to see.
func (s *Session) AutoSend(ctx context.Context, taskID string) (sent bool, held string, err error) {
	d, err := s.Home.LoadDraft(taskID)
	if errors.Is(err, os.ErrNotExist) {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	if d.Error != "" || d.Body == "" {
		return false, "", nil
	}
	task, err := s.API.Task(ctx, taskID)
	if err != nil {
		return false, "", err
	}
	if task.Assignee != s.ID.Name || task.State != domain.Working {
		return false, "", fmt.Errorf("task %s is not working for you (state %s)", task.ID, task.State)
	}
	if d.Kind == home.DraftRefusal {
		return false, HeldManual, nil
	}
	_, msgs, _, err := s.API.Thread(ctx, task.ContextID)
	if err != nil {
		return false, "", err
	}
	held = Hold(modeOf(task.AssigneeMode), modeOf(task.RequesterMode), Rounds(msgs, task.ID), d.Body, d.Kind == home.DraftInput)
	if held != "" {
		want := held
		if held == HeldManual {
			want = ""
		}
		if d.Held != want {
			d.Held = want
			if err := s.Home.SaveDraft(d); err != nil {
				return false, "", err
			}
		}
		return false, held, nil
	}
	if err := s.deliver(ctx, task.ID, d.Kind, d.Body, domain.AutoSent); err != nil {
		return false, "", err
	}
	return true, "", nil
}

// modeOf reads an empty mode as manual.
func modeOf(m domain.Mode) domain.Mode {
	if m == "" {
		return domain.Manual
	}
	return m
}

// deliver sends body as the transition the kind of the draft calls for and
// drops the draft: response completes, context-request asks the requester for
// input, refusal rejects.
func (s *Session) deliver(ctx context.Context, taskID, kind, body string, via domain.Via) error {
	a := domain.Complete
	switch kind {
	case home.DraftInput:
		a = domain.RequestInput
	case home.DraftRefusal:
		_, err := s.reject(ctx, taskID, body, via)
		return err
	}
	if _, err := s.act(ctx, taskID, a, body, via); err != nil {
		dead, err := s.afterFailedSend(ctx, taskID, err, "draft")
		if dead {
			_ = s.Home.DeleteDraft(taskID)
		}
		return err
	}
	return s.Home.DeleteDraft(taskID)
}

// withNote appends the person's note to the agent's text, signed with their
// name (the agent name if the person gave none). An empty note leaves body as is.
func (s *Session) withNote(ctx context.Context, body, note string) (string, error) {
	note = strings.TrimSpace(note)
	if note == "" {
		return body, nil
	}
	me, err := s.Me(ctx)
	if err != nil {
		return "", err
	}
	return body + "\n\n---\nObservação de " + cmp.Or(me.PersonName, me.Name) + ": " + note, nil
}

// SendDraft sends body (the draft as the person left it) after review, via
// reviewed. The kind of the saved draft picks the action: response completes,
// context-request asks for input, refusal rejects with body. A non-empty note
// goes along after the text, as "Observação de <person>: <note>".
func (s *Session) SendDraft(ctx context.Context, taskID, body, note string) error {
	body, err := s.withNote(ctx, body, note)
	if err != nil {
		return err
	}
	kind := home.DraftResponse
	d, err := s.Home.LoadDraft(taskID)
	switch {
	case err == nil && d.Kind != "":
		kind = d.Kind
	case err != nil && !errors.Is(err, os.ErrNotExist):
		return err
	}
	return s.deliver(ctx, taskID, kind, body, domain.Reviewed)
}

// RespondMyself is the assignee's person answering the request with their own
// text, via person, without running the agent. A request still submitted is
// accepted first (manual mode, with the alerts the person saw: acceptAlerts is
// an audit trail); then the task is completed. It is never held. The draft of
// the task, if any, goes away once the text is sent.
func (s *Session) RespondMyself(ctx context.Context, taskID, body string, high, medium int) error {
	if err := domain.Body(body); err != nil {
		return err
	}
	task, err := s.API.Task(ctx, taskID)
	if err != nil {
		return err
	}
	if task.State == domain.Submitted {
		if _, err := s.AcceptWith(ctx, taskID, AcceptIn{High: high, Medium: medium}); err != nil {
			return err
		}
	}
	return s.deliver(ctx, taskID, home.DraftResponse, body, domain.Person)
}

// SetMode changes my mode on the task. Turning auto on sends what was waiting
// for me, if Hold allows: the draft when I am the assignee, the outbox when I
// am the requester. autoSent says whether something went out.
func (s *Session) SetMode(ctx context.Context, taskID string, m domain.Mode) (task client.Task, autoSent bool, err error) {
	if !m.Valid() {
		return client.Task{}, false, fmt.Errorf("invalid mode %q", m)
	}
	task, err = s.API.SetMode(ctx, taskID, m)
	if err != nil || m != domain.Auto {
		return task, false, err
	}
	switch s.ID.Name {
	case task.Assignee:
		if task.State == domain.Working {
			autoSent, _, err = s.AutoSend(ctx, taskID)
		}
	case task.Requester:
		autoSent, err = s.autoFlushOutbox(ctx, task)
	}
	return task, autoSent, err
}
