package core

import (
	"slices"

	"asterism/internal/client"
	"asterism/internal/domain"
)

// NoticeKind says why a person is told something.
type NoticeKind int

const (
	NoticeRequest NoticeKind = iota
	NoticeMessage
	NoticeAccepted
	NoticeAnswered
	NoticeExpired
	NoticeCanceled
	NoticeInputRequired // the assignee asked the requester for more context
	NoticeChanged       // the requester complemented a request still waiting for me
)

// Notice is one thing worth a notification. It never carries titles or bodies.
type Notice struct {
	Kind                    NoticeKind
	Actor, ThreadID, TaskID string
	State                   domain.State
}

// Classify turns an event into a notice, or false when nobody needs to know.
// Events caused by me are ignored, and so are task.resumed, task.mode_changed
// and task.evaluated: they only move state the caller already knows. task fetches a task when the rule depends on it.
func Classify(ev client.Event, me string, task func(id string) (client.Task, error)) (Notice, bool) {
	if ev.Actor == me {
		return Notice{}, false
	}
	n := Notice{Actor: ev.Actor, ThreadID: ev.ContextID, TaskID: ev.TaskID}
	switch ev.Type {
	case "task.created":
		n.Kind = NoticeRequest
		// Later requests of a claimed group thread go only to its responsible
		// agent: when I have no action on the task, it is not for me. If the
		// lookup fails, tell me anyway.
		if t, err := task(ev.TaskID); err == nil && len(t.Actions) == 0 {
			return Notice{}, false
		}
		return n, true
	case "message.created":
		if ev.TaskID == "" {
			n.Kind = NoticeMessage
			return n, true
		}
		// Answers and context requests are announced by their task event. What
		// is left is a complement to a request that has not been taken yet:
		// it matters only to someone who can still accept it.
		t, err := task(ev.TaskID)
		if err != nil || t.State != domain.Submitted || !slices.Contains(t.Actions, domain.Accept) {
			return Notice{}, false
		}
		n.Kind = NoticeChanged
		return n, true
	case "task.accepted", "task.completed", "task.rejected", "task.failed", "task.expired", "task.canceled", "task.input_required":
	default:
		return Notice{}, false
	}
	t, err := task(ev.TaskID)
	if err != nil {
		return Notice{}, false
	}
	switch ev.Type {
	case "task.accepted":
		n.Kind = NoticeAccepted
	case "task.completed", "task.rejected", "task.failed":
		n.Kind, n.State = NoticeAnswered, ev.ToState
	case "task.input_required":
		n.Kind = NoticeInputRequired
	case "task.expired":
		n.Kind = NoticeExpired
	case "task.canceled":
		n.Kind = NoticeCanceled
		return n, t.Assignee == me
	}
	return n, t.Requester == me
}
