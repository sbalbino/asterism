package domain

import (
	"slices"
	"time"
)

// CanSee reports whether caller is a member of the thread. callerHasTag says
// whether the caller currently carries the thread's tag.
func CanSee(th Thread, caller string, callerHasTag bool) bool {
	if caller == th.Creator {
		return true
	}
	if th.Kind == Direct {
		return caller == th.Recipient
	}
	return callerHasTag || (th.Responsible != "" && caller == th.Responsible)
}

// Transition returns the states an action may start from and the state it ends in.
func Transition(a Action) (from []State, to State) {
	switch a {
	case Accept:
		return []State{Submitted}, Working
	case Reject:
		return []State{Submitted, Working, InputRequired}, Rejected
	case Complete:
		return []State{Working}, Completed
	case Fail:
		return []State{Working, InputRequired}, Failed
	case Cancel:
		return []State{Submitted, Working, InputRequired}, Canceled
	case RequestInput:
		return []State{Working}, InputRequired
	case ProvideInput:
		// From Submitted it is a supplement: the store keeps the state.
		return []State{InputRequired, Submitted}, Working
	}
	return nil, ""
}

func forbidden() error { return E(CodeForbidden, "forbidden") }

// Check decides whether caller may apply action a to task tk of thread th.
// It is the single source of truth for authorization and for AllowedActions.
func Check(a Action, th Thread, tk Task, caller string, callerHasTag bool, now time.Time) error {
	if !CanSee(th, caller, callerHasTag) {
		return E(CodeNotFound, "not found")
	}
	from, _ := Transition(a)
	if !slices.Contains(from, tk.State) {
		return E(CodeInvalidTransition, "cannot %s a task in state %s", a, tk.State)
	}
	if tk.State == Submitted && !now.Before(tk.ExpiresAt) {
		return E(CodeTaskExpired, "task expired")
	}
	switch a {
	case Accept:
		if caller == tk.Requester {
			return forbidden()
		}
		if th.Kind == Direct {
			return nil
		}
		switch {
		case th.Responsible == caller:
			return nil
		case th.Responsible != "":
			return E(CodeThreadClaimed, "thread already claimed by another agent")
		case callerHasTag:
			return nil
		}
		return forbidden()
	case Reject:
		if tk.State != Submitted {
			if caller != tk.Assignee {
				return forbidden()
			}
			return nil
		}
		if caller == tk.Requester {
			return forbidden()
		}
		if th.Kind == Group && th.Responsible != caller {
			return forbidden()
		}
		return nil
	case Complete, Fail:
		if caller != tk.Assignee {
			return forbidden()
		}
		return nil
	case Cancel, ProvideInput:
		if caller != tk.Requester {
			return forbidden()
		}
		return nil
	case RequestInput:
		if caller != tk.Assignee {
			return forbidden()
		}
		return nil
	}
	return forbidden()
}

// AllowedActions lists, in order, the actions the caller may apply now.
// The result is never nil.
func AllowedActions(th Thread, tk Task, caller string, callerHasTag bool, now time.Time) []Action {
	out := []Action{}
	for _, a := range []Action{Accept, Reject, Complete, Fail, Cancel, RequestInput, ProvideInput} {
		if Check(a, th, tk, caller, callerHasTag, now) == nil {
			out = append(out, a)
		}
	}
	return out
}
