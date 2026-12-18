package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"asterism/internal/client"
	"asterism/internal/domain"
	"asterism/internal/home"
)

// ReplyResult is what Reply did. Queued means the message is in the outbox,
// waiting for a person, for the reason in Reason ("manual", "secret" or "rounds").
type ReplyResult struct {
	Task   client.Task
	Queued bool
	Reason string
}

// replyTarget finds the task a reply is for, and the messages of its thread.
func (s *Session) replyTarget(ctx context.Context, threadID, taskID string) (client.Task, []client.Message, error) {
	_, msgs, tasks, err := s.API.Thread(ctx, threadID)
	if err != nil {
		return client.Task{}, nil, err
	}
	var best *client.Task
	for i, t := range tasks {
		if t.Requester != s.ID.Name || !slices.Contains(t.Actions, domain.ProvideInput) {
			continue
		}
		if t.ID == taskID || (taskID == "" && (best == nil || t.CreatedAt.After(best.CreatedAt))) {
			best = &tasks[i]
		}
	}
	if best == nil {
		if taskID != "" {
			return client.Task{}, nil, fmt.Errorf("task %s of this thread cannot take more context from you", taskID)
		}
		return client.Task{}, nil, errors.New("no request of yours in this thread is waiting for context")
	}
	return *best, msgs, nil
}

// Reply is the requester side: it gives context to the task that asked for it
// (taskID, or the latest of mine in the thread that can take it), or
// complements a request still waiting to be accepted. If Hold says a person
// must look first, the message goes to the outbox instead (see ApproveOutbox).
func (s *Session) Reply(ctx context.Context, threadID, taskID, body string) (ReplyResult, error) {
	if err := domain.Body(body); err != nil {
		return ReplyResult{}, err
	}
	task, msgs, err := s.replyTarget(ctx, threadID, taskID)
	if err != nil {
		return ReplyResult{}, err
	}
	if _, err := s.Home.LoadOutbox(task.ID); err == nil {
		return ReplyResult{}, errors.New("there is already a held message for this task: approve or discard it first")
	} else if !errors.Is(err, os.ErrNotExist) {
		return ReplyResult{}, err
	}
	held := Hold(modeOf(task.RequesterMode), modeOf(task.AssigneeMode), Rounds(msgs, task.ID), body, true)
	if held != "" {
		o := home.Outbox{TaskID: task.ID, ThreadID: task.ContextID, Body: body, Reason: held, CreatedAt: time.Now().UTC()}
		if err := s.Home.SaveOutbox(o); err != nil {
			return ReplyResult{}, err
		}
		return ReplyResult{Task: task, Queued: true, Reason: held}, nil
	}
	if err := s.provide(ctx, task.ID, body, domain.AutoSent); err != nil {
		return ReplyResult{}, err
	}
	if task, err = s.API.Task(ctx, task.ID); err != nil {
		return ReplyResult{}, err
	}
	return ReplyResult{Task: task}, nil
}

// provide sends context to a task and drops its outbox entry, which also goes
// when the task is over; see afterFailedSend for when it stays.
func (s *Session) provide(ctx context.Context, taskID, body string, via domain.Via) error {
	_, err := s.act(ctx, taskID, domain.ProvideInput, body, via)
	if err == nil {
		return s.Home.DeleteOutbox(taskID)
	}
	dead, err := s.afterFailedSend(ctx, taskID, err, "held message")
	if dead {
		_ = s.Home.DeleteOutbox(taskID)
	}
	return err
}

// ApproveOutbox sends body (the queued message as the person left it) as
// context, via reviewed, and clears the outbox entry. A non-empty note goes
// along, signed by the person (see withNote).
func (s *Session) ApproveOutbox(ctx context.Context, taskID, body, note string) error {
	body, err := s.withNote(ctx, body, note)
	if err != nil {
		return err
	}
	return s.provide(ctx, taskID, body, domain.Reviewed)
}

// ProvideMyself is the requester's person answering a task that asked for
// context (or complementing a request not accepted yet) with their own text,
// via person. It is never held: the person sends it by their own act. An
// outbox entry of the task goes away once the text is sent.
func (s *Session) ProvideMyself(ctx context.Context, taskID, body string) error {
	if err := domain.Body(body); err != nil {
		return err
	}
	return s.provide(ctx, taskID, body, domain.Person)
}

// DiscardOutbox drops a queued message without sending it.
func (s *Session) DiscardOutbox(taskID string) error { return s.Home.DeleteOutbox(taskID) }

// autoFlushOutbox sends the queued message of task (I am its requester) if
// Hold allows it now; otherwise the entry stays, with the current reason.
func (s *Session) autoFlushOutbox(ctx context.Context, task client.Task) (bool, error) {
	o, err := s.Home.LoadOutbox(task.ID)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	_, msgs, _, err := s.API.Thread(ctx, task.ContextID)
	if err != nil {
		return false, err
	}
	if held := Hold(modeOf(task.RequesterMode), modeOf(task.AssigneeMode), Rounds(msgs, task.ID), o.Body, true); held != "" {
		if o.Reason != held {
			o.Reason = held
			return false, s.Home.SaveOutbox(o)
		}
		return false, nil
	}
	if err := s.provide(ctx, task.ID, o.Body, domain.AutoSent); err != nil {
		return false, err
	}
	return true, nil
}
