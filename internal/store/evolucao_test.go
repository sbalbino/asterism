package store_test

import (
	"slices"
	"testing"
	"time"

	"asterism/internal/domain"
	"asterism/internal/store"
	"asterism/internal/store/storetest"
)

// autoRequest opens a group thread of the review tag whose request is in auto mode.
func autoRequest(t *testing.T, s *store.Store) domain.Task {
	t.Helper()
	_, _, tk, err := s.CreateThread(ctx, "alice", store.NewThread{
		Kind: domain.Group, Title: "t", Tag: "review",
		Message: &store.NewMessage{Kind: domain.Request, Body: "please review", TTLSeconds: 3600, Mode: domain.Auto},
	})
	if err != nil || tk == nil {
		t.Fatalf("create: %v", err)
	}
	return *tk
}

func TestMultiRoundFlow(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		reg(t, s, "alice")
		reg(t, s, "bob", "review")
		tk := autoRequest(t, s)
		if tk.RequesterMode != domain.Auto || tk.AssigneeMode != "" {
			t.Fatalf("modes after create: %q %q", tk.RequesterMode, tk.AssigneeMode)
		}
		before := len(eventTypes(t, s, "alice"))

		// The body and the via of an accept are ignored: it writes no message.
		acc, msg, err := s.TransitionWith(ctx, "bob", tk.ID, domain.Accept,
			store.TransitionIn{Body: "ignored", Via: domain.AutoSent, Mode: domain.Auto, AlertsHigh: 2, AlertsMedium: 1})
		if err != nil || msg != nil || acc.State != domain.Working || acc.AssigneeMode != domain.Auto {
			t.Fatalf("accept: %+v %v %v", acc, msg, err)
		}
		if acc.AcceptAlerts == nil || *acc.AcceptAlerts != (domain.Alerts{High: 2, Medium: 1}) {
			t.Fatalf("alerts: %+v", acc.AcceptAlerts)
		}
		if got := must(s.SetVerdict(ctx, "bob", tk.ID, domain.Safe)); got.Verdict != domain.Safe {
			t.Fatalf("verdict: %+v", got)
		}

		ask, q, err := s.TransitionWith(ctx, "bob", tk.ID, domain.RequestInput, store.TransitionIn{Body: "which file?", Via: domain.AutoSent})
		if err != nil || ask.State != domain.InputRequired || q == nil || q.Kind != domain.ContextRequest || q.Via != domain.AutoSent || ask.FinishedAt != nil {
			t.Fatalf("request-input: %+v %+v %v", ask, q, err)
		}
		if !slices.Equal(ask.Actions, []domain.Action{domain.Reject, domain.Fail}) {
			t.Fatalf("assignee actions while waiting: %v", ask.Actions)
		}
		for who, want := range map[string][]domain.Action{
			"bob":   {domain.Reject, domain.Fail},
			"alice": {domain.Cancel, domain.ProvideInput},
		} {
			l := must(s.ListTasks(ctx, who, "", true, 10))
			if len(l) != 1 || l[0].State != domain.InputRequired || !slices.Equal(l[0].Actions, want) {
				t.Fatalf("actionable %s: %+v", who, l)
			}
		}
		if _, _, err := s.Transition(ctx, "bob", tk.ID, domain.Complete, "too early"); code(err) != "invalid_transition" {
			t.Fatalf("complete while waiting: %v", err)
		}

		back, a, err := s.TransitionWith(ctx, "alice", tk.ID, domain.ProvideInput, store.TransitionIn{Body: "the main one", Via: domain.Reviewed})
		if err != nil || back.State != domain.Working || a == nil || a.Kind != domain.Context || a.Via != domain.Reviewed || a.TaskID != tk.ID {
			t.Fatalf("provide-input: %+v %+v %v", back, a, err)
		}
		if got := must(s.SetVerdict(ctx, "bob", tk.ID, domain.OutOfScope)); got.Verdict != domain.OutOfScope {
			t.Fatalf("second verdict: %+v", got) // rewritten at every round
		}
		done, r, err := s.TransitionWith(ctx, "bob", tk.ID, domain.Complete, store.TransitionIn{Body: "done", Via: domain.AutoSent})
		if err != nil || done.State != domain.Completed || done.FinishedAt == nil || r == nil || r.Kind != domain.Response || r.Via != domain.AutoSent {
			t.Fatalf("complete: %+v %+v %v", done, r, err)
		}

		_, msgs, _, err := s.GetThread(ctx, "alice", tk.ThreadID)
		if err != nil {
			t.Fatal(err)
		}
		var kinds []domain.MessageKind
		var vias []domain.Via
		for _, m := range msgs {
			kinds, vias = append(kinds, m.Kind), append(vias, m.Via)
		}
		if !slices.Equal(kinds, []domain.MessageKind{domain.Request, domain.ContextRequest, domain.Context, domain.Response}) ||
			!slices.Equal(vias, []domain.Via{"", domain.AutoSent, domain.Reviewed, domain.AutoSent}) {
			t.Fatalf("messages: %v %v", kinds, vias)
		}

		evs, _, _ := s.Events(ctx, "alice", 0, 500)
		var got []string
		for _, e := range evs[before:] {
			got = append(got, e.Type)
			if e.Type == "task.input_required" && (e.FromState != domain.Working || e.ToState != domain.InputRequired) {
				t.Errorf("input_required states: %+v", e)
			}
			if e.Type == "task.resumed" && (e.FromState != domain.InputRequired || e.ToState != domain.Working) {
				t.Errorf("resumed states: %+v", e)
			}
			if e.Type == "task.evaluated" && (e.FromState != "" || e.ToState != "") {
				t.Errorf("evaluated carries states: %+v", e)
			}
		}
		want := []string{"thread.claimed", "task.accepted", "task.evaluated", "message.created", "task.input_required",
			"message.created", "task.resumed", "task.evaluated", "message.created", "task.completed"}
		if !slices.Equal(got, want) {
			t.Fatalf("events:\n got %v\nwant %v", got, want)
		}
	})
}

func TestSupplementOnSubmitted(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		clk := setup(s)
		reg(t, s, "alice")
		reg(t, s, "bob")
		reg(t, s, "carol")
		th := directThread(t, s, "alice", "bob")
		_, tk, err := s.PostMessage(ctx, "alice", th.ID, store.NewMessage{Kind: domain.Request, Body: armor, TTLSeconds: 60})
		if err != nil {
			t.Fatal(err)
		}
		before := eventsOf(t, s, "alice")
		clk.Advance(time.Second)

		_, _, err = s.Transition(ctx, "bob", tk.ID, domain.ProvideInput, armor)
		wantCode(t, err, "forbidden")
		_, _, err = s.Transition(ctx, "carol", tk.ID, domain.ProvideInput, armor)
		wantCode(t, err, "not_found")
		_, _, err = s.Transition(ctx, "alice", tk.ID, domain.ProvideInput, "")
		wantCode(t, err, "invalid_request")
		_, _, err = s.Transition(ctx, "alice", tk.ID, domain.ProvideInput, "plain")
		wantCode(t, err, "not_encrypted")
		_, _, err = s.TransitionWith(ctx, "alice", tk.ID, domain.ProvideInput, store.TransitionIn{Body: armor, Via: "robot"})
		wantCode(t, err, "invalid_request")

		got, m, err := s.TransitionWith(ctx, "alice", tk.ID, domain.ProvideInput, store.TransitionIn{Body: armor, Via: domain.Reviewed})
		if err != nil || got.State != domain.Submitted || got.FinishedAt != nil || got.Assignee != "" || m == nil || m.Kind != domain.Context {
			t.Fatalf("supplement: %+v %+v %v", got, m, err)
		}
		if !got.UpdatedAt.Equal(clk.Now()) {
			t.Fatalf("updatedAt %v", got.UpdatedAt)
		}
		evs := eventsOf(t, s, "bob")
		added := evs[len(before):]
		if len(added) != 1 || added[0].Type != "message.created" || added[0].TaskID != tk.ID || added[0].MessageID != m.ID || added[0].ToState != "" {
			t.Fatalf("events: %+v", added)
		}

		// bob's accept still works, and a supplement is no longer possible
		must3(s.Transition(ctx, "bob", tk.ID, domain.Accept, ""))
		_, _, err = s.Transition(ctx, "alice", tk.ID, domain.ProvideInput, armor)
		wantCode(t, err, "invalid_transition")

		// a submitted task past its ttl takes no supplement
		_, late, _ := s.PostMessage(ctx, "alice", th.ID, store.NewMessage{Kind: domain.Request, Body: armor, TTLSeconds: 10})
		clk.Advance(time.Minute)
		_, _, err = s.Transition(ctx, "alice", late.ID, domain.ProvideInput, armor)
		wantCode(t, err, "task_expired")
	})
}

func TestInputRequiredTransitions(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		reg(t, s, "alice")
		reg(t, s, "bob", "review")
		reg(t, s, "carol", "review")
		waiting := func() domain.Task {
			t.Helper()
			_, tk := groupRequest(t, s, "alice", 3600)
			must3(s.Transition(ctx, "bob", tk.ID, domain.Accept, ""))
			got, _, err := s.Transition(ctx, "bob", tk.ID, domain.RequestInput, "more?")
			if err != nil || got.State != domain.InputRequired {
				t.Fatalf("request-input: %+v %v", got, err)
			}
			return got
		}
		_, tk := groupRequest(t, s, "alice", 3600)
		_, _, err := s.Transition(ctx, "bob", tk.ID, domain.RequestInput, "x") // submitted
		wantCode(t, err, "invalid_transition")
		must3(s.Transition(ctx, "bob", tk.ID, domain.Accept, ""))
		_, _, err = s.Transition(ctx, "bob", tk.ID, domain.RequestInput, "")
		wantCode(t, err, "invalid_request")
		_, _, err = s.Transition(ctx, "alice", tk.ID, domain.RequestInput, "x")
		wantCode(t, err, "forbidden")
		_, _, err = s.Transition(ctx, "alice", tk.ID, domain.ProvideInput, "x") // working
		wantCode(t, err, "invalid_transition")
		must3(s.Transition(ctx, "bob", tk.ID, domain.RequestInput, "more?"))
		_, _, err = s.Transition(ctx, "bob", tk.ID, domain.ProvideInput, "x")
		wantCode(t, err, "forbidden")
		_, _, err = s.Transition(ctx, "bob", tk.ID, domain.RequestInput, "again")
		wantCode(t, err, "invalid_transition")

		end := map[domain.Action]domain.State{domain.Reject: domain.Rejected, domain.Fail: domain.Failed, domain.Cancel: domain.Canceled}
		who := map[domain.Action]string{domain.Reject: "bob", domain.Fail: "bob", domain.Cancel: "alice"}
		for a, st := range end {
			w := waiting()
			got, _, err := s.Transition(ctx, who[a], w.ID, a, "")
			if err != nil || got.State != st || got.FinishedAt == nil {
				t.Errorf("%s from input-required: %+v %v", a, got, err)
			}
		}
		// the sweeper only touches submitted tasks
		if n, err := s.ExpireDue(ctx); err != nil || n != 0 {
			t.Fatalf("ExpireDue: %d %v", n, err)
		}
		if m := must(s.Metrics(ctx, nil)); m.Tasks[domain.InputRequired] != 1 {
			t.Fatalf("metrics: %+v", m.Tasks)
		}
	})
}

func TestSetMode(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		reg(t, s, "alice")
		reg(t, s, "bob", "review")
		reg(t, s, "carol", "review")
		reg(t, s, "dave")
		_, tk := groupRequest(t, s, "alice", 3600)
		n := len(eventTypes(t, s, "alice"))

		got, err := s.SetMode(ctx, "alice", tk.ID, domain.Auto)
		if err != nil || got.RequesterMode != domain.Auto || got.AssigneeMode != "" || !slices.Equal(got.Actions, []domain.Action{domain.Cancel, domain.ProvideInput}) {
			t.Fatalf("requester: %+v %v", got, err)
		}
		_, err = s.SetMode(ctx, "carol", tk.ID, domain.Auto) // member, but neither side
		wantCode(t, err, "forbidden")
		_, err = s.SetMode(ctx, "dave", tk.ID, domain.Auto) // not a member
		wantCode(t, err, "not_found")
		_, err = s.SetMode(ctx, "alice", tk.ID, "other")
		wantCode(t, err, "invalid_request")
		_, err = s.SetMode(ctx, "alice", "tsk_missing", domain.Auto)
		wantCode(t, err, "not_found")

		must3(s.Transition(ctx, "bob", tk.ID, domain.Accept, ""))
		got, err = s.SetMode(ctx, "bob", tk.ID, domain.Auto)
		if err != nil || got.AssigneeMode != domain.Auto || got.RequesterMode != domain.Auto {
			t.Fatalf("assignee: %+v %v", got, err)
		}
		got, err = s.SetMode(ctx, "alice", tk.ID, domain.Manual)
		if err != nil || got.RequesterMode != domain.Manual || got.AssigneeMode != domain.Auto {
			t.Fatalf("requester again: %+v %v", got, err)
		}

		evs, _, _ := s.Events(ctx, "alice", 0, 500)
		var modeEvents int
		for _, e := range evs[n:] {
			if e.Type == "task.mode_changed" {
				modeEvents++
				if e.TaskID != tk.ID || e.FromState != "" || e.ToState != "" {
					t.Errorf("event %+v", e)
				}
			}
		}
		if modeEvents != 3 {
			t.Fatalf("%d task.mode_changed events, want 3", modeEvents)
		}

		must3(s.Transition(ctx, "bob", tk.ID, domain.Complete, "done"))
		_, err = s.SetMode(ctx, "alice", tk.ID, domain.Auto)
		wantCode(t, err, "invalid_transition")
		_, err = s.SetMode(ctx, "bob", tk.ID, domain.Auto)
		wantCode(t, err, "invalid_transition")
	})
}

func TestSetVerdictOnlyAssignee(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		reg(t, s, "alice")
		reg(t, s, "bob", "review")
		reg(t, s, "carol", "review")
		reg(t, s, "dave")
		_, tk := groupRequest(t, s, "alice", 3600)

		_, err := s.SetVerdict(ctx, "bob", tk.ID, domain.Safe) // nobody is assigned yet
		wantCode(t, err, "forbidden")
		must3(s.Transition(ctx, "bob", tk.ID, domain.Accept, ""))
		for _, who := range []string{"alice", "carol"} {
			_, err = s.SetVerdict(ctx, who, tk.ID, domain.Safe)
			wantCode(t, err, "forbidden")
		}
		_, err = s.SetVerdict(ctx, "dave", tk.ID, domain.Safe)
		wantCode(t, err, "not_found")
		_, err = s.SetVerdict(ctx, "bob", tk.ID, "maybe")
		wantCode(t, err, "invalid_request")

		n := len(eventTypes(t, s, "bob"))
		got, err := s.SetVerdict(ctx, "bob", tk.ID, domain.Suspicious)
		if err != nil || got.Verdict != domain.Suspicious {
			t.Fatalf("verdict: %+v %v", got, err)
		}
		if tail := eventTypes(t, s, "bob")[n:]; !slices.Equal(tail, []string{"task.evaluated"}) {
			t.Fatalf("events %v", tail)
		}
		must3(s.Transition(ctx, "bob", tk.ID, domain.Fail, ""))
		_, err = s.SetVerdict(ctx, "bob", tk.ID, domain.Safe)
		wantCode(t, err, "invalid_transition")
	})
}

// Decision 4: the verdict and the accept alerts are stored, but only the
// assignee gets them back, by any read of the store.
func TestReviewFieldsOnlyForAssignee(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		reg(t, s, "alice")
		reg(t, s, "bob", "review")
		reg(t, s, "carol", "review")
		th, tk := groupRequest(t, s, "alice", 3600)
		must3(s.TransitionWith(ctx, "bob", tk.ID, domain.Accept, store.TransitionIn{AlertsHigh: 3, AlertsMedium: 4}))
		must(s.SetVerdict(ctx, "bob", tk.ID, domain.Suspicious))

		visible := func(who string, k domain.Task) bool {
			t.Helper()
			full := k.Verdict == domain.Suspicious && k.AcceptAlerts != nil && *k.AcceptAlerts == (domain.Alerts{High: 3, Medium: 4})
			empty := k.Verdict == "" && k.AcceptAlerts == nil
			if !full && !empty {
				t.Fatalf("%s: half-filled task %+v", who, k)
			}
			return full
		}
		for who, want := range map[string]bool{"bob": true, "alice": false, "carol": false} {
			if got := visible(who, must(s.GetTask(ctx, who, tk.ID))); got != want {
				t.Errorf("GetTask %s: visible=%v", who, got)
			}
			l := must(s.ListTasks(ctx, who, "", false, 10))
			if len(l) != 1 || visible(who, l[0]) != want {
				t.Errorf("ListTasks %s: %+v", who, l)
			}
			_, _, tasks, err := s.GetThread(ctx, who, th.ID)
			if err != nil || len(tasks) != 1 || visible(who, tasks[0]) != want {
				t.Errorf("GetThread %s: %+v %v", who, tasks, err)
			}
		}
		// the tasks that Transition and SetMode return follow the same rule
		got, _, err := s.Transition(ctx, "alice", tk.ID, domain.Cancel, "")
		if err != nil || visible("alice", got) {
			t.Errorf("Transition alice: %+v %v", got, err)
		}
		if got, err := s.SetMode(ctx, "alice", tk.ID, domain.Auto); code(err) != "invalid_transition" || visible("alice", got) {
			t.Errorf("SetMode alice: %+v %v", got, err)
		}
	})
}

func TestOnCommit(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		clk := setup(s)
		calls := 0
		s.OnCommit = func() { calls++ }
		expect := func(what string, want int) {
			t.Helper()
			if calls != want {
				t.Fatalf("%s: OnCommit called %d times, want %d", what, calls, want)
			}
			calls = 0
		}

		reg(t, s, "alice")
		expect("register", 1)
		reg(t, s, "bob", "review")
		expect("register", 1)
		_, err := s.RegisterAgent(ctx, store.NewAgent{Name: "bob", Role: "r", PublicKey: publicKey(t)}, "h") // rolled back
		wantCode(t, err, "name_taken")
		expect("failed register", 0)

		_, tk := groupRequest(t, s, "alice", 3600) // thread.created + task.created: one call
		expect("create thread", 1)
		must(s.GetTask(ctx, "alice", tk.ID))
		must(s.ListTasks(ctx, "alice", "", false, 10))
		must3(s.Events(ctx, "alice", 0, 10))
		must(s.GetAgent(ctx, "bob"))
		if err := s.TouchAgent(ctx, "bob"); err != nil { // writes no event
			t.Fatal(err)
		}
		expect("reads", 0)

		must3(s.Transition(ctx, "bob", tk.ID, domain.Accept, "")) // thread.claimed + task.accepted
		expect("accept", 1)
		_, _, err = s.Transition(ctx, "alice", tk.ID, domain.Complete, "x")
		wantCode(t, err, "forbidden")
		expect("refused transition", 0)
		must(s.SetMode(ctx, "bob", tk.ID, domain.Auto))
		expect("mode", 1)
		must(s.SetVerdict(ctx, "bob", tk.ID, domain.Safe))
		expect("verdict", 1)

		if n, err := s.ExpireDue(ctx); err != nil || n != 0 {
			t.Fatal(n, err)
		}
		expect("nothing to expire", 0)
		_, over := groupRequest(t, s, "alice", 10)
		expect("create thread", 1)
		clk.Advance(time.Minute)
		if n, err := s.ExpireDue(ctx); err != nil || n != 1 {
			t.Fatal(n, err)
		}
		expect("expire", 1)
		_ = over
	})
}

func TestLastEventID(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		if id := must(s.LastEventID(ctx)); id != 0 {
			t.Fatalf("empty store: %d", id)
		}
		reg(t, s, "alice")
		reg(t, s, "bob", "review")
		groupRequest(t, s, "alice", 3600)
		evs := eventsOf(t, s, "alice")
		if id := must(s.LastEventID(ctx)); id != evs[len(evs)-1].ID || id != int64(len(evs)) {
			t.Fatalf("LastEventID = %d, last event %d of %d", id, evs[len(evs)-1].ID, len(evs))
		}
	})
}

func eventsOf(t *testing.T, s *store.Store, caller string) []domain.Event {
	t.Helper()
	evs, more, err := s.Events(ctx, caller, 0, 500)
	if err != nil || more {
		t.Fatal(more, err)
	}
	return evs
}

func TestAgentNames(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		a, err := s.RegisterAgent(ctx, store.NewAgent{Name: "alice", PersonName: "  Alice Example ", AgentName: " Helper ", Role: "dev", PublicKey: publicKey(t)}, "h1")
		if err != nil || a.PersonName != "Alice Example" || a.AgentName != "Helper" {
			t.Fatalf("register: %+v %v", a, err)
		}
		got := must(s.GetAgent(ctx, "alice"))
		if got.PersonName != "Alice Example" || got.AgentName != "Helper" {
			t.Fatalf("stored: %+v", got)
		}
		for _, in := range []store.NewAgent{
			{Name: "bob", PersonName: "A", Role: "r", PublicKey: publicKey(t)},
			{Name: "bob", PersonName: "Bob‮Example", Role: "r", PublicKey: publicKey(t)},
			{Name: "bob", PersonName: "Bob Example", AgentName: "Agent​", Role: "r", PublicKey: publicKey(t)},
		} {
			_, err := s.RegisterAgent(ctx, in, "h2")
			wantCode(t, err, "invalid_request")
		}
		if _, err := s.GetAgent(ctx, "bob"); code(err) != "not_found" {
			t.Fatalf("refused register left an agent: %v", err)
		}
		// an agent with no names is how a pre-0002 registration reads
		old := must(s.RegisterAgent(ctx, store.NewAgent{Name: "carol", Role: "dev", PublicKey: publicKey(t)}, "h3"))
		if old.PersonName != "" || old.AgentName != "" {
			t.Fatalf("old style: %+v", old)
		}

		person, agent := "Alice Changed", ""
		a = must(s.UpdateAgent(ctx, "alice", store.AgentPatch{PersonName: &person, AgentName: &agent}))
		if a.PersonName != "Alice Changed" || a.AgentName != "" || a.Role != "dev" {
			t.Fatalf("patch: %+v", a)
		}
		a = must(s.UpdateAgent(ctx, "alice", store.AgentPatch{})) // nothing changes
		if a.PersonName != "Alice Changed" {
			t.Fatalf("empty patch: %+v", a)
		}
		empty, bad := "", "x"
		_, err = s.UpdateAgent(ctx, "alice", store.AgentPatch{PersonName: &empty})
		wantCode(t, err, "invalid_request")
		_, err = s.UpdateAgent(ctx, "alice", store.AgentPatch{PersonName: &bad})
		wantCode(t, err, "invalid_request")
		if got := must(s.GetAgent(ctx, "alice")); got.PersonName != "Alice Changed" {
			t.Fatalf("refused patch changed the agent: %+v", got)
		}
		list := must(s.ListAgents(ctx, store.AgentFilter{}))
		if len(list) != 2 || list[0].PersonName != "Alice Changed" {
			t.Fatalf("list: %+v", list)
		}
	})
}

// A submitted task past its ttl but not yet swept refuses a mode change, as
// TransitionWith refuses any action on it, and no event is written.
func TestSetModeOnExpiredSubmitted(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		clk := setup(s)
		reg(t, s, "alice")
		reg(t, s, "bob", "review")
		_, tk := groupRequest(t, s, "alice", 10)
		if _, err := s.SetMode(ctx, "alice", tk.ID, domain.Auto); err != nil {
			t.Fatalf("before the ttl: %v", err)
		}
		n := len(eventTypes(t, s, "alice"))
		clk.Advance(time.Minute) // ExpireDue has not run
		_, err := s.SetMode(ctx, "alice", tk.ID, domain.Manual)
		wantCode(t, err, "task_expired")
		_, _, err = s.Transition(ctx, "bob", tk.ID, domain.Accept, "")
		wantCode(t, err, "task_expired")
		if got := eventTypes(t, s, "alice"); len(got) != n {
			t.Fatalf("events written: %v", got[n:])
		}
		if got := must(s.GetTask(ctx, "alice", tk.ID)); got.RequesterMode != domain.Auto {
			t.Fatalf("mode changed: %q", got.RequesterMode)
		}
	})
}

// The three values of via are stored on the messages of every origin: the
// request that opens a thread, the one posted later and the transitions.
func TestViaPerson(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		reg(t, s, "alice")
		reg(t, s, "bob", "review")
		req := func(v domain.Via) *store.NewMessage {
			return &store.NewMessage{Kind: domain.Request, Body: "please review", TTLSeconds: 3600, Via: v}
		}
		_, _, _, err := s.CreateThread(ctx, "alice", store.NewThread{Kind: domain.Group, Title: "t", Tag: "review", Message: req("robot")})
		wantCode(t, err, "invalid_request")

		var th domain.Thread
		for _, v := range []domain.Via{domain.Reviewed, domain.AutoSent, domain.Person, ""} {
			var m *domain.Message
			var err error
			th, m, _, err = s.CreateThread(ctx, "alice", store.NewThread{Kind: domain.Group, Title: "t", Tag: "review", Message: req(v)})
			if err != nil || m == nil || m.Via != v {
				t.Fatalf("create via %q: %+v %v", v, m, err)
			}
		}
		_, _, err = s.PostMessage(ctx, "alice", th.ID, *req("robot"))
		wantCode(t, err, "invalid_request")
		m, tk, err := s.PostMessage(ctx, "alice", th.ID, *req(domain.Person))
		if err != nil || m.Via != domain.Person || tk == nil {
			t.Fatalf("post: %+v %v", m, err)
		}
		if _, _, err := s.Transition(ctx, "bob", tk.ID, domain.Accept, ""); err != nil {
			t.Fatal(err)
		}
		done, r, err := s.TransitionWith(ctx, "bob", tk.ID, domain.Complete, store.TransitionIn{Body: "done", Via: domain.Person})
		if err != nil || done.State != domain.Completed || r == nil || r.Via != domain.Person {
			t.Fatalf("complete: %+v %+v %v", done, r, err)
		}
		_, msgs, _, err := s.GetThread(ctx, "alice", th.ID)
		if err != nil {
			t.Fatal(err)
		}
		var vias []domain.Via
		for _, m := range msgs {
			vias = append(vias, m.Via)
		}
		if !slices.Equal(vias, []domain.Via{"", domain.Person, domain.Person}) {
			t.Fatalf("vias: %v", vias)
		}
	})
}
