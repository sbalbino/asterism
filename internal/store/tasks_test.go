package store_test

import (
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"asterism/internal/domain"
	"asterism/internal/store"
	"asterism/internal/store/storetest"
)

func TestFirstAcceptClaims(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		reg(t, s, "alice")
		reg(t, s, "bob", "review")
		reg(t, s, "carol", "review")
		th, first := groupRequest(t, s, "alice", 3600)
		_, second, err := s.PostMessage(ctx, "alice", th.ID, store.NewMessage{Kind: domain.Request, Body: "again", TTLSeconds: 3600})
		if err != nil {
			t.Fatal(err)
		}
		tk, _, err := s.Transition(ctx, "bob", first.ID, domain.Accept, "")
		if err != nil || tk.State != domain.Working || tk.Assignee != "bob" || tk.AcceptedAt == nil {
			t.Fatalf("accept: %+v %v", tk, err)
		}
		got := must(s.ThreadByID(ctx, "alice", th.ID))
		if got.Responsible != "bob" {
			t.Fatalf("responsible %q", got.Responsible)
		}
		_, _, err = s.Transition(ctx, "carol", second.ID, domain.Accept, "")
		wantCode(t, err, "thread_claimed")
		if _, _, err := s.Transition(ctx, "bob", second.ID, domain.Accept, ""); err != nil {
			t.Fatal(err)
		}
		if got := eventTypes(t, s, "carol"); slices.Index(got, "thread.claimed") < 0 || slices.Index(got, "task.accepted") < slices.Index(got, "thread.claimed") {
			t.Fatalf("events %v", got)
		}
	})
}

func TestConcurrentClaim(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		reg(t, s, "alice")
		var th domain.Thread
		var taskIDs []string
		for i := 0; i < 10; i++ {
			reg(t, s, fmt.Sprintf("agent%d", i), "review")
		}
		th, first := groupRequest(t, s, "alice", 3600)
		taskIDs = append(taskIDs, first.ID)
		for i := 1; i < 10; i++ {
			_, k, err := s.PostMessage(ctx, "alice", th.ID, store.NewMessage{Kind: domain.Request, Body: "r", TTLSeconds: 3600})
			if err != nil {
				t.Fatal(err)
			}
			taskIDs = append(taskIDs, k.ID)
		}
		errs := make([]error, 10)
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := range errs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				_, _, errs[i] = s.Transition(ctx, fmt.Sprintf("agent%d", i), taskIDs[i], domain.Accept, "")
			}()
		}
		close(start)
		wg.Wait()
		ok, claimed := 0, 0
		for _, err := range errs {
			switch code(err) {
			case "":
				ok++
			case "thread_claimed":
				claimed++
			default:
				t.Errorf("unexpected error %v", err)
			}
		}
		if ok != 1 || claimed != 9 {
			t.Fatalf("ok=%d claimed=%d", ok, claimed)
		}
	})
}

func TestReleaseReturnsPending(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		reg(t, s, "alice")
		reg(t, s, "bob", "review")
		reg(t, s, "carol", "review")
		th, working := groupRequest(t, s, "alice", 3600)
		_, pending, err := s.PostMessage(ctx, "alice", th.ID, store.NewMessage{Kind: domain.Request, Body: "second", TTLSeconds: 3600})
		if err != nil {
			t.Fatal(err)
		}
		must3(s.Transition(ctx, "bob", working.ID, domain.Accept, ""))

		_, err = s.ReleaseThread(ctx, "carol", th.ID)
		wantCode(t, err, "forbidden")
		_, err = s.ReleaseThread(ctx, "alice", th.ID)
		wantCode(t, err, "forbidden")
		got := must(s.ReleaseThread(ctx, "bob", th.ID))
		if got.Responsible != "" {
			t.Fatalf("responsible %q", got.Responsible)
		}
		if _, _, err := s.Transition(ctx, "carol", pending.ID, domain.Accept, ""); err != nil {
			t.Fatal(err)
		}
		k := must(s.GetTask(ctx, "bob", working.ID))
		if k.State != domain.Working || k.Assignee != "bob" {
			t.Fatalf("working task %+v", k)
		}
		if _, _, err := s.Transition(ctx, "bob", working.ID, domain.Complete, "done"); err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(eventTypes(t, s, "bob"), "thread.released") {
			t.Fatal("missing thread.released")
		}
	})
}

func TestCompleteCreatesResponse(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		reg(t, s, "alice")
		reg(t, s, "bob")
		th := directThread(t, s, "alice", "bob")
		_, tk, err := s.PostMessage(ctx, "alice", th.ID, store.NewMessage{Kind: domain.Request, Body: armor, TTLSeconds: 3600})
		if err != nil {
			t.Fatal(err)
		}
		must3(s.Transition(ctx, "bob", tk.ID, domain.Accept, ""))
		_, _, err = s.Transition(ctx, "bob", tk.ID, domain.Complete, "")
		wantCode(t, err, "invalid_request")
		_, _, err = s.Transition(ctx, "bob", tk.ID, domain.Complete, "plain text")
		wantCode(t, err, "not_encrypted")
		done, msg, err := s.Transition(ctx, "bob", tk.ID, domain.Complete, armor)
		if err != nil || msg == nil || done.State != domain.Completed || done.FinishedAt == nil {
			t.Fatalf("complete: %+v %+v %v", done, msg, err)
		}
		if msg.Kind != domain.Response || msg.TaskID != tk.ID || msg.Sender != "bob" || msg.ThreadID != th.ID {
			t.Fatalf("message %+v", msg)
		}
		if len(done.Actions) != 0 {
			t.Fatalf("actions %v", done.Actions)
		}
		evs, _, err := s.Events(ctx, "alice", 0, 500)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, e := range evs {
			if e.Type == "message.created" && e.MessageID == msg.ID {
				found = true
				if e.TaskID != tk.ID {
					t.Fatalf("message.created of a response has task %q, want %q", e.TaskID, tk.ID)
				}
			}
		}
		if !found {
			t.Fatal("no message.created for the response")
		}
		_, msgs, tasks, _ := s.GetThread(ctx, "alice", th.ID)
		if len(msgs) != 2 || msgs[1].ID != msg.ID || tasks[0].State != domain.Completed {
			t.Fatalf("thread %+v %+v", msgs, tasks)
		}
		_, _, err = s.Transition(ctx, "bob", tk.ID, domain.Complete, armor)
		wantCode(t, err, "invalid_transition")
	})
}

func TestCancelOnlyRequester(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		reg(t, s, "alice")
		reg(t, s, "bob")
		reg(t, s, "carol")
		th := directThread(t, s, "alice", "bob")
		_, tk, _ := s.PostMessage(ctx, "alice", th.ID, store.NewMessage{Kind: domain.Request, Body: armor, TTLSeconds: 3600})
		_, _, err := s.Transition(ctx, "bob", tk.ID, domain.Cancel, "")
		wantCode(t, err, "forbidden")
		_, _, err = s.Transition(ctx, "carol", tk.ID, domain.Cancel, "")
		wantCode(t, err, "not_found")
		done, msg, err := s.Transition(ctx, "alice", tk.ID, domain.Cancel, "")
		if err != nil || msg != nil || done.State != domain.Canceled || done.FinishedAt == nil {
			t.Fatalf("cancel: %+v %v %v", done, msg, err)
		}
	})
}

func TestRejectAndFail(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		reg(t, s, "alice")
		reg(t, s, "bob")
		th := directThread(t, s, "alice", "bob")
		post := func() domain.Task {
			_, tk, err := s.PostMessage(ctx, "alice", th.ID, store.NewMessage{Kind: domain.Request, Body: armor, TTLSeconds: 3600})
			if err != nil {
				t.Fatal(err)
			}
			return *tk
		}
		a := post()
		got, msg, err := s.Transition(ctx, "bob", a.ID, domain.Reject, armor)
		if err != nil || got.State != domain.Rejected || msg == nil {
			t.Fatalf("reject: %+v %v", got, err)
		}
		b := post()
		must3(s.Transition(ctx, "bob", b.ID, domain.Accept, ""))
		got, msg, err = s.Transition(ctx, "bob", b.ID, domain.Fail, "")
		if err != nil || got.State != domain.Failed || msg != nil {
			t.Fatalf("fail: %+v %v", got, err)
		}
		c := post()
		must3(s.Transition(ctx, "bob", c.ID, domain.Accept, ""))
		got, _, err = s.Transition(ctx, "bob", c.ID, domain.Reject, "")
		if err != nil || got.State != domain.Rejected {
			t.Fatalf("reject working: %+v %v", got, err)
		}
		_, _, err = s.Transition(ctx, "bob", "tsk_missing", domain.Accept, "")
		wantCode(t, err, "not_found")
	})
}

func TestAcceptExpired(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		clk := setup(s)
		reg(t, s, "alice")
		reg(t, s, "bob", "review")
		_, tk := groupRequest(t, s, "alice", 60)
		clk.Advance(61 * time.Second)
		_, _, err := s.Transition(ctx, "bob", tk.ID, domain.Accept, "")
		wantCode(t, err, "task_expired")
		got := must(s.GetTask(ctx, "bob", tk.ID))
		if got.State != domain.Submitted || len(got.Actions) != 0 {
			t.Fatalf("task %+v", got)
		}
		// the failed accept must not have claimed the thread
		if th := must(s.ThreadByID(ctx, "bob", tk.ThreadID)); th.Responsible != "" {
			t.Fatalf("responsible %q", th.Responsible)
		}
	})
}

func TestListTasks(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		clk := setup(s)
		reg(t, s, "alice")
		reg(t, s, "bob", "review")
		reg(t, s, "carol")
		_, first := groupRequest(t, s, "alice", 3600)
		clk.Advance(time.Second)
		_, second := groupRequest(t, s, "alice", 3600)
		clk.Advance(time.Second)

		ids := func(l []domain.Task) []string {
			var out []string
			for _, k := range l {
				out = append(out, k.ID)
			}
			return out
		}
		if got := ids(must(s.ListTasks(ctx, "bob", "", false, 100))); !slices.Equal(got, []string{second.ID, first.ID}) {
			t.Fatalf("all: %v", got)
		}
		if l := must(s.ListTasks(ctx, "carol", "", false, 100)); len(l) != 0 {
			t.Fatalf("carol sees %d", len(l))
		}
		l := must(s.ListTasks(ctx, "bob", "", true, 100))
		if len(l) != 2 || !slices.Equal(l[0].Actions, []domain.Action{domain.Accept}) {
			t.Fatalf("actionable bob: %+v", l)
		}
		l = must(s.ListTasks(ctx, "alice", "", true, 100))
		if len(l) != 2 || !slices.Equal(l[0].Actions, []domain.Action{domain.Cancel, domain.ProvideInput}) {
			t.Fatalf("actionable alice: %+v", l)
		}
		if l := must(s.ListTasks(ctx, "alice", "", true, 1)); len(l) != 1 || l[0].ID != second.ID {
			t.Fatalf("limit after filter: %+v", l)
		}
		must3(s.Transition(ctx, "bob", first.ID, domain.Accept, ""))
		// carol-like third party never gets actionable items, bob keeps the working one
		if l := must(s.ListTasks(ctx, "bob", domain.Working, false, 100)); len(l) != 1 || l[0].ID != first.ID {
			t.Fatalf("working: %+v", l)
		}
		if l := must(s.ListTasks(ctx, "bob", domain.Completed, false, 100)); len(l) != 0 {
			t.Fatalf("completed: %+v", l)
		}
		if _, err := s.GetTask(ctx, "carol", first.ID); code(err) != "not_found" {
			t.Fatalf("carol GetTask: %v", err)
		}
	})
}

func TestConcurrentClaimAndPost(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		reg(t, s, "alice")
		reg(t, s, "bob", "review")
		reg(t, s, "carol", "review")
		th, first := groupRequest(t, s, "alice", 3600)
		var wg sync.WaitGroup
		errs := make(chan error, 40)
		for i := 0; i < 10; i++ {
			wg.Add(3)
			go func() {
				defer wg.Done()
				_, _, err := s.PostMessage(ctx, "alice", th.ID, store.NewMessage{Kind: domain.Request, Body: "x", TTLSeconds: 60})
				errs <- err
			}()
			go func() {
				defer wg.Done()
				_, _, err := s.Transition(ctx, "bob", first.ID, domain.Accept, "")
				if c := code(err); c != "" && c != "invalid_transition" {
					errs <- err
				}
			}()
			go func() {
				defer wg.Done()
				_, err := s.ExpireDue(ctx)
				errs <- err
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Error(err)
			}
		}
	})
}
