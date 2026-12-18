package domain

import (
	"errors"
	"slices"
	"testing"
	"time"
)

var t0 = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

func direct() Thread {
	return Thread{ID: "thr_1", Kind: Direct, Creator: "alice", Recipient: "bob"}
}

func group(responsible string) Thread {
	return Thread{ID: "thr_2", Kind: Group, Creator: "alice", Tag: "review", Responsible: responsible}
}

func task(state State, requester, assignee string) Task {
	return Task{ID: "tsk_1", State: state, Requester: requester, Assignee: assignee, ExpiresAt: t0.Add(time.Hour)}
}

func code(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	if err == nil {
		return ""
	}
	return "other:" + err.Error()
}

func TestCheck(t *testing.T) {
	expired := task(Submitted, "alice", "")
	expired.ExpiresAt = t0
	tests := []struct {
		name   string
		a      Action
		th     Thread
		tk     Task
		caller string
		tag    bool
		want   string // "" = allowed
	}{
		// not visible
		{"stranger direct", Accept, direct(), task(Submitted, "alice", ""), "carol", false, "not_found"},
		{"stranger group without tag", Accept, group(""), task(Submitted, "alice", ""), "carol", false, "not_found"},
		// accept
		{"direct recipient accepts", Accept, direct(), task(Submitted, "alice", ""), "bob", false, ""},
		{"direct creator accepts request of recipient", Accept, direct(), task(Submitted, "bob", ""), "alice", false, ""},
		{"requester cannot accept", Accept, direct(), task(Submitted, "alice", ""), "alice", false, "forbidden"},
		{"group tag holder claims", Accept, group(""), task(Submitted, "alice", ""), "bob", true, ""},
		{"group creator without tag cannot accept others", Accept, group(""), task(Submitted, "bob", ""), "alice", false, "forbidden"},
		{"group responsible accepts", Accept, group("bob"), task(Submitted, "alice", ""), "bob", true, ""},
		{"group other responsible", Accept, group("bob"), task(Submitted, "alice", ""), "carol", true, "thread_claimed"},
		{"group requester with tag cannot accept", Accept, group(""), task(Submitted, "bob", ""), "bob", true, "forbidden"},
		{"accept working", Accept, direct(), task(Working, "alice", "bob"), "bob", false, "invalid_transition"},
		{"accept terminal", Accept, direct(), task(Completed, "alice", "bob"), "bob", false, "invalid_transition"},
		{"accept expired", Accept, direct(), expired, "bob", false, "task_expired"},
		// reject submitted
		{"direct recipient rejects", Reject, direct(), task(Submitted, "alice", ""), "bob", false, ""},
		{"requester cannot reject", Reject, direct(), task(Submitted, "alice", ""), "alice", false, "forbidden"},
		{"group reject without responsible", Reject, group(""), task(Submitted, "alice", ""), "bob", true, "forbidden"},
		{"group responsible rejects", Reject, group("bob"), task(Submitted, "alice", ""), "bob", true, ""},
		{"group reject by other member", Reject, group("bob"), task(Submitted, "alice", ""), "carol", true, "forbidden"},
		// reject working
		{"assignee rejects working", Reject, direct(), task(Working, "alice", "bob"), "bob", false, ""},
		{"non-assignee rejects working", Reject, direct(), task(Working, "alice", "bob"), "alice", false, "forbidden"},
		{"reject terminal", Reject, direct(), task(Failed, "alice", "bob"), "bob", false, "invalid_transition"},
		// complete / fail
		{"assignee completes", Complete, direct(), task(Working, "alice", "bob"), "bob", false, ""},
		{"requester cannot complete", Complete, direct(), task(Working, "alice", "bob"), "alice", false, "forbidden"},
		{"complete submitted", Complete, direct(), task(Submitted, "alice", ""), "bob", false, "invalid_transition"},
		{"assignee fails", Fail, direct(), task(Working, "alice", "bob"), "bob", false, ""},
		{"requester cannot fail", Fail, direct(), task(Working, "alice", "bob"), "alice", false, "forbidden"},
		{"fail terminal", Fail, direct(), task(Expired, "alice", ""), "bob", false, "invalid_transition"},
		// cancel
		{"requester cancels submitted", Cancel, direct(), task(Submitted, "alice", ""), "alice", false, ""},
		{"requester cancels working", Cancel, direct(), task(Working, "alice", "bob"), "alice", false, ""},
		{"third party cannot cancel", Cancel, direct(), task(Submitted, "alice", ""), "bob", false, "forbidden"},
		{"group member cannot cancel", Cancel, group("bob"), task(Working, "alice", "bob"), "bob", true, "forbidden"},
		{"cancel terminal", Cancel, direct(), task(Canceled, "alice", ""), "alice", false, "invalid_transition"},
		{"cancel expired but unswept", Cancel, direct(), expired, "alice", false, "task_expired"},
		{"unknown action", Action("x"), direct(), task(Submitted, "alice", ""), "bob", false, "invalid_transition"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := code(Check(tc.a, tc.th, tc.tk, tc.caller, tc.tag, t0))
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// TestCheckMatrix covers every action in every state for the requester, the
// assignee, a tag member and a stranger of a claimed group thread.
func TestCheckMatrix(t *testing.T) {
	allActions := []Action{Accept, Reject, Complete, Fail, Cancel, RequestInput, ProvideInput}
	type who struct {
		name, caller string
		tag          bool
	}
	roles := []who{{"requester", "alice", false}, {"assignee", "bob", true}, {"member", "carol", true}, {"stranger", "dave", false}}
	// ok[action][state] = the caller allowed (requester/assignee/member), "" = none
	type rule struct{ requester, assignee, member bool }
	allowed := map[Action]map[State]rule{
		Accept:       {Submitted: {false, true, false}},
		Reject:       {Submitted: {false, true, false}, Working: {false, true, false}, InputRequired: {false, true, false}},
		Complete:     {Working: {false, true, false}},
		Fail:         {Working: {false, true, false}, InputRequired: {false, true, false}},
		Cancel:       {Submitted: {true, false, false}, Working: {true, false, false}, InputRequired: {true, false, false}},
		RequestInput: {Working: {false, true, false}},
		ProvideInput: {Submitted: {true, false, false}, InputRequired: {true, false, false}},
	}
	for _, a := range allActions {
		for _, st := range States {
			r, validState := allowed[a][st]
			for i, w := range roles {
				var want string
				switch {
				case w.name == "stranger":
					want = "not_found"
				case !validState:
					want = "invalid_transition"
				case i == 0 && r.requester, i == 1 && r.assignee:
					want = ""
				case a == Accept && w.name == "member":
					want = "thread_claimed"
				default:
					want = "forbidden"
				}
				tk := task(st, "alice", "bob")
				got := code(Check(a, group("bob"), tk, w.caller, w.tag, t0))
				if got != want {
					t.Errorf("%s in %s by %s: got %q, want %q", a, st, w.name, got, want)
				}
			}
		}
	}
}

func TestProvideInputExpired(t *testing.T) {
	tk := task(Submitted, "alice", "")
	tk.ExpiresAt = t0
	if got := code(Check(ProvideInput, direct(), tk, "alice", false, t0)); got != "task_expired" {
		t.Fatalf("got %q", got)
	}
	// input-required never expires
	tk = task(InputRequired, "alice", "bob")
	tk.ExpiresAt = t0
	if got := code(Check(ProvideInput, direct(), tk, "alice", false, t0)); got != "" {
		t.Fatalf("got %q", got)
	}
}

func TestTransitionNewActions(t *testing.T) {
	from, to := Transition(ProvideInput)
	if to != Working || !slices.Equal(from, []State{InputRequired, Submitted}) {
		t.Fatalf("provide-input: %v -> %s", from, to)
	}
	from, to = Transition(RequestInput)
	if to != InputRequired || !slices.Equal(from, []State{Working}) {
		t.Fatalf("request-input: %v -> %s", from, to)
	}
}

func TestEnums(t *testing.T) {
	if !Manual.Valid() || !Auto.Valid() || Mode("x").Valid() || Mode("").Valid() {
		t.Fatal("mode")
	}
	if !Reviewed.Valid() || !AutoSent.Valid() || !Person.Valid() || Via("x").Valid() {
		t.Fatal("via")
	}
	if !Safe.Valid() || !Suspicious.Valid() || !OutOfScope.Valid() || Verdict("x").Valid() {
		t.Fatal("verdict")
	}
}

func TestAllowedActions(t *testing.T) {
	tests := []struct {
		name   string
		th     Thread
		tk     Task
		caller string
		tag    bool
		want   []Action
	}{
		{"requester", direct(), task(Submitted, "alice", ""), "alice", false, []Action{Cancel, ProvideInput}},
		{"recipient", direct(), task(Submitted, "alice", ""), "bob", false, []Action{Accept, Reject}},
		{"assignee", direct(), task(Working, "alice", "bob"), "bob", false, []Action{Reject, Complete, Fail, RequestInput}},
		{"group unclaimed", group(""), task(Submitted, "alice", ""), "bob", true, []Action{Accept}},
		{"group claimed other", group("bob"), task(Submitted, "alice", ""), "carol", true, []Action{}},
		{"assignee input-required", direct(), task(InputRequired, "alice", "bob"), "bob", false, []Action{Reject, Fail}},
		{"requester input-required", direct(), task(InputRequired, "alice", "bob"), "alice", false, []Action{Cancel, ProvideInput}},
		{"assignee working", direct(), task(Working, "alice", "bob"), "bob", false, []Action{Reject, Complete, Fail, RequestInput}},
		{"requester submitted", direct(), task(Submitted, "alice", ""), "alice", false, []Action{Cancel, ProvideInput}},
		{"terminal", direct(), task(Completed, "alice", "bob"), "bob", false, []Action{}},
		{"stranger", direct(), task(Submitted, "alice", ""), "carol", false, []Action{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := AllowedActions(tc.th, tc.tk, tc.caller, tc.tag, t0)
			if got == nil || !slices.Equal(got, tc.want) {
				t.Fatalf("got %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestCanSee(t *testing.T) {
	if CanSee(direct(), "carol", true) {
		t.Fatal("tag must not open a direct thread")
	}
	if !CanSee(group("bob"), "bob", false) {
		t.Fatal("responsible must see the group thread")
	}
	if !CanSee(group(""), "carol", true) || CanSee(group(""), "carol", false) {
		t.Fatal("tag controls group visibility")
	}
}

func TestTerminalAndValid(t *testing.T) {
	for _, s := range States {
		want := s != Submitted && s != Working && s != InputRequired
		if s.Terminal() != want || !s.Valid() {
			t.Fatalf("state %s", s)
		}
	}
	if State("nope").Valid() {
		t.Fatal("unknown state is valid")
	}
}
