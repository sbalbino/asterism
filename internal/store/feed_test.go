package store_test

import (
	"slices"
	"testing"
	"time"

	"asterism/internal/domain"
	"asterism/internal/store"
	"asterism/internal/store/storetest"
)

func TestEventCounterMonotonic(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		reg(t, s, "alice")
		reg(t, s, "bob")
		directThread(t, s, "alice", "bob")
		reg(t, s, "carol")
		evs, more, err := s.Events(ctx, "alice", 0, 100)
		if err != nil || more {
			t.Fatal(err, more)
		}
		var types []string
		for i, e := range evs {
			if e.ID != int64(i+1) {
				t.Fatalf("event %d has id %d", i, e.ID)
			}
			types = append(types, e.Type)
		}
		want := []string{"agent.registered", "agent.registered", "thread.created", "agent.registered"}
		if !slices.Equal(types, want) {
			t.Fatalf("types %v", types)
		}
	})
}

func TestEventsCursor(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		for _, n := range []string{"a1", "a2", "a3", "a4", "a5"} {
			reg(t, s, n)
		}
		evs, more, err := s.Events(ctx, "a1", 0, 2)
		if err != nil || !more || len(evs) != 2 || evs[0].ID != 1 || evs[1].ID != 2 {
			t.Fatalf("page 1: %+v %v %v", evs, more, err)
		}
		evs, more, _ = s.Events(ctx, "a1", 2, 2)
		if !more || len(evs) != 2 || evs[0].ID != 3 || evs[1].ID != 4 {
			t.Fatalf("page 2: %+v %v", evs, more)
		}
		evs, more, _ = s.Events(ctx, "a1", 4, 2)
		if more || len(evs) != 1 || evs[0].ID != 5 {
			t.Fatalf("page 3: %+v %v", evs, more)
		}
		evs, more, _ = s.Events(ctx, "a1", 5, 2)
		if more || len(evs) != 0 || evs == nil {
			t.Fatalf("page 4: %+v %v", evs, more)
		}
	})
}

func TestEventsVisibility(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		reg(t, s, "alice")
		reg(t, s, "bob")
		reg(t, s, "carol")
		directThread(t, s, "alice", "bob")
		for _, who := range []string{"alice", "bob"} {
			if got := eventTypes(t, s, who); !slices.Contains(got, "thread.created") {
				t.Fatalf("%s: %v", who, got)
			}
		}
		got := eventTypes(t, s, "carol")
		if slices.Contains(got, "thread.created") || !slices.Contains(got, "agent.registered") {
			t.Fatalf("carol: %v", got)
		}
	})
}

func TestEventsCarryNoContent(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		reg(t, s, "alice")
		reg(t, s, "bob")
		th := directThread(t, s, "alice", "bob")
		_, tk, _ := s.PostMessage(ctx, "alice", th.ID, store.NewMessage{Kind: domain.Request, Body: armor, TTLSeconds: 600})
		must3(s.Transition(ctx, "bob", tk.ID, domain.Accept, ""))
		evs, _, _ := s.Events(ctx, "bob", 0, 100)
		last := evs[len(evs)-1]
		if last.Type != "task.accepted" || last.FromState != domain.Submitted || last.ToState != domain.Working || last.Actor != "bob" || last.TaskID != tk.ID {
			t.Fatalf("last event %+v", last)
		}
	})
}

func TestExpireDue(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		clk := setup(s)
		reg(t, s, "alice")
		reg(t, s, "bob", "review")
		_, working := groupRequest(t, s, "alice", 60)
		must3(s.Transition(ctx, "bob", working.ID, domain.Accept, ""))
		_, overdue := groupRequest(t, s, "alice", 60)
		_, fresh := groupRequest(t, s, "alice", 7200)
		clk.Advance(2 * time.Minute)

		n, err := s.ExpireDue(ctx)
		if err != nil || n != 1 {
			t.Fatalf("expired %d, %v", n, err)
		}
		if got := must(s.GetTask(ctx, "alice", overdue.ID)); got.State != domain.Expired || got.FinishedAt == nil {
			t.Fatalf("overdue %+v", got)
		}
		if got := must(s.GetTask(ctx, "alice", working.ID)); got.State != domain.Working {
			t.Fatalf("working %+v", got)
		}
		if got := must(s.GetTask(ctx, "alice", fresh.ID)); got.State != domain.Submitted {
			t.Fatalf("fresh %+v", got)
		}
		evs, _, _ := s.Events(ctx, "alice", 0, 500)
		last := evs[len(evs)-1]
		if last.Type != "task.expired" || last.Actor != "" || last.TaskID != overdue.ID || last.FromState != domain.Submitted || last.ToState != domain.Expired {
			t.Fatalf("last event %+v", last)
		}
		if n, err := s.ExpireDue(ctx); err != nil || n != 0 {
			t.Fatalf("second call: %d %v", n, err)
		}
	})
}

func TestMetrics(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		clk := setup(s)
		reg(t, s, "alice")
		reg(t, s, "bob", "review")
		start := clk.Now()
		_, a := groupRequest(t, s, "alice", 3600)
		_, b := groupRequest(t, s, "alice", 3600)
		_, c := groupRequest(t, s, "alice", 60)
		clk.Advance(10 * time.Second)
		must3(s.Transition(ctx, "bob", a.ID, domain.Accept, ""))
		clk.Advance(20 * time.Second)
		must3(s.Transition(ctx, "bob", b.ID, domain.Accept, ""))
		must3(s.Transition(ctx, "bob", b.ID, domain.Fail, ""))
		must3(s.Transition(ctx, "bob", a.ID, domain.Complete, "ok"))
		clk.Advance(time.Minute)
		if _, err := s.ExpireDue(ctx); err != nil {
			t.Fatal(err)
		}
		_ = c

		m := must(s.Metrics(ctx, nil))
		want := map[domain.State]int64{domain.Completed: 1, domain.Failed: 1, domain.Expired: 1}
		for _, st := range domain.States {
			if m.Tasks[st] != want[st] {
				t.Errorf("state %s = %d, want %d", st, m.Tasks[st], want[st])
			}
		}
		if len(m.Tasks) != 8 || m.Accepted != 2 || m.AvgSecondsToAccept == nil || *m.AvgSecondsToAccept != 20 {
			t.Fatalf("metrics %+v avg=%v", m, m.AvgSecondsToAccept)
		}
		later := start.Add(time.Hour)
		m = must(s.Metrics(ctx, &later))
		if m.Accepted != 0 || m.AvgSecondsToAccept != nil || m.Tasks[domain.Completed] != 0 || m.Since == nil {
			t.Fatalf("since filter: %+v", m)
		}
	})
}
