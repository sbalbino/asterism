package store_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"asterism/internal/domain"
	"asterism/internal/store"
	"asterism/internal/store/storetest"
)

func directThread(t *testing.T, s *store.Store, from, to string) domain.Thread {
	t.Helper()
	th, _, _, err := s.CreateThread(ctx, from, store.NewThread{Kind: domain.Direct, Title: armor, Recipient: to})
	if err != nil {
		t.Fatal(err)
	}
	return th
}

func TestDirectVisibility(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		reg(t, s, "alice")
		reg(t, s, "bob")
		reg(t, s, "carol", "review")
		th := directThread(t, s, "alice", "bob")
		for _, who := range []string{"alice", "bob"} {
			got, _, _, err := s.GetThread(ctx, who, th.ID)
			if err != nil || got.ID != th.ID || got.Recipient != "bob" || got.Creator != "alice" {
				t.Fatalf("%s: %+v %v", who, got, err)
			}
			if l := must(s.ListThreads(ctx, who, 10)); len(l) != 1 {
				t.Fatalf("%s sees %d threads", who, len(l))
			}
		}
		_, _, _, err := s.GetThread(ctx, "carol", th.ID)
		wantCode(t, err, "not_found")
		_, err = s.ThreadByID(ctx, "carol", th.ID)
		wantCode(t, err, "not_found")
		_, _, err = s.PostMessage(ctx, "carol", th.ID, store.NewMessage{Kind: domain.Request, Body: armor, TTLSeconds: 60})
		wantCode(t, err, "not_found")
		if l := must(s.ListThreads(ctx, "carol", 10)); len(l) != 0 {
			t.Fatalf("carol sees %d threads", len(l))
		}
		_, _, _, err = s.GetThread(ctx, "alice", "thr_missing")
		wantCode(t, err, "not_found")
	})
}

func TestCreateThreadValidation(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		reg(t, s, "alice")
		reg(t, s, "bob")
		create := func(in store.NewThread) error {
			_, _, _, err := s.CreateThread(ctx, "alice", in)
			return err
		}
		wantCode(t, create(store.NewThread{Kind: domain.Direct, Title: armor, Recipient: "alice"}), "invalid_request")
		wantCode(t, create(store.NewThread{Kind: domain.Direct, Title: armor, Recipient: "ghost"}), "not_found")
		wantCode(t, create(store.NewThread{Kind: domain.Direct, Title: armor}), "invalid_request")
		wantCode(t, create(store.NewThread{Kind: domain.Group, Title: "t"}), "invalid_request")
		wantCode(t, create(store.NewThread{Kind: "other", Title: "t"}), "invalid_request")
		wantCode(t, create(store.NewThread{Kind: domain.Group, Title: "", Tag: "review"}), "invalid_request")
		wantCode(t, create(store.NewThread{Kind: domain.Group, Title: "t", Tag: "review",
			Message: &store.NewMessage{Kind: domain.Response, Body: "x"}}), "invalid_request")
		wantCode(t, create(store.NewThread{Kind: domain.Group, Title: "t", Tag: "review",
			Message: &store.NewMessage{Kind: domain.Request, Body: "x"}}), "invalid_request") // no ttl
		// nothing was written by the failed attempts
		if l := must(s.ListThreads(ctx, "alice", 10)); len(l) != 0 {
			t.Fatalf("%d threads", len(l))
		}
	})
}

func TestDirectBodyMustBeArmored(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		reg(t, s, "alice")
		reg(t, s, "bob")
		_, _, _, err := s.CreateThread(ctx, "alice", store.NewThread{Kind: domain.Direct, Title: "plain", Recipient: "bob"})
		wantCode(t, err, "not_encrypted")
		_, _, _, err = s.CreateThread(ctx, "alice", store.NewThread{Kind: domain.Direct, Title: armor, Recipient: "bob",
			Message: &store.NewMessage{Kind: domain.Request, Body: "plain", TTLSeconds: 60}})
		wantCode(t, err, "not_encrypted")
		th := directThread(t, s, "alice", "bob")
		_, _, err = s.PostMessage(ctx, "bob", th.ID, store.NewMessage{Kind: domain.Request, Body: "plain", TTLSeconds: 3600})
		wantCode(t, err, "not_encrypted")
		if _, _, err := s.PostMessage(ctx, "bob", th.ID, store.NewMessage{Kind: domain.Request, Body: armor, TTLSeconds: 3600}); err != nil {
			t.Fatal(err)
		}
		// group threads are not checked
		if _, _, _, err := s.CreateThread(ctx, "alice", store.NewThread{Kind: domain.Group, Title: "plain", Tag: "review"}); err != nil {
			t.Fatal(err)
		}
	})
}

func TestGroupVisibleToLateTagAdopter(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		reg(t, s, "alice")
		reg(t, s, "dave")
		th, _ := groupRequest(t, s, "alice", 3600)
		if _, _, _, err := s.GetThread(ctx, "dave", th.ID); code(err) != "not_found" {
			t.Fatalf("before: %v", err)
		}
		if evs, _, _ := s.Events(ctx, "dave", 0, 100); slices.ContainsFunc(evs, func(e domain.Event) bool { return e.ThreadID == th.ID }) {
			t.Fatal("dave saw thread events before adopting the tag")
		}
		tags := []string{"review"}
		must(s.UpdateAgent(ctx, "dave", store.AgentPatch{Tags: &tags}))
		got, msgs, tasks, err := s.GetThread(ctx, "dave", th.ID)
		if err != nil || got.ID != th.ID || len(msgs) != 1 || len(tasks) != 1 {
			t.Fatalf("after: %v %d %d", err, len(msgs), len(tasks))
		}
		if !slices.Equal(tasks[0].Actions, []domain.Action{domain.Accept}) {
			t.Fatalf("actions %v", tasks[0].Actions)
		}
		evs, _, _ := s.Events(ctx, "dave", 0, 100)
		if !slices.ContainsFunc(evs, func(e domain.Event) bool { return e.Type == "task.created" && e.ThreadID == th.ID }) {
			t.Fatalf("dave misses history: %v", evs)
		}
		// removing the tag hides it again
		none := []string{}
		must(s.UpdateAgent(ctx, "dave", store.AgentPatch{Tags: &none}))
		_, _, _, err = s.GetThread(ctx, "dave", th.ID)
		wantCode(t, err, "not_found")
	})
}

func TestPostMessageAndOrdering(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		clk := setup(s)
		reg(t, s, "alice")
		reg(t, s, "bob")
		th := directThread(t, s, "alice", "bob")
		clk.Advance(time.Second)
		// info messages were removed: the message is refused and nothing is written
		_, _, err := s.PostMessage(ctx, "alice", th.ID, store.NewMessage{Kind: domain.Info, Body: armor, TTLSeconds: 99})
		wantCode(t, err, "invalid_request")
		if !strings.Contains(err.Error(), "info messages were removed") {
			t.Fatalf("info error: %v", err)
		}
		_, _, err = s.PostMessage(ctx, "alice", th.ID, store.NewMessage{Kind: domain.Request, Body: armor, TTLSeconds: 99, Mode: "other"})
		wantCode(t, err, "invalid_request")
		m1, k1, err := s.PostMessage(ctx, "alice", th.ID, store.NewMessage{Kind: domain.Request, Body: armor, TTLSeconds: 99, Mode: domain.Auto})
		if err != nil || k1 == nil || m1.TaskID != k1.ID || k1.RequesterMode != domain.Auto {
			t.Fatalf("first request: %+v %v %v", m1, k1, err)
		}
		clk.Advance(time.Second)
		m2, k2, err := s.PostMessage(ctx, "bob", th.ID, store.NewMessage{Kind: domain.Request, Body: armor, TTLSeconds: 120})
		if err != nil || k2 == nil || m2.TaskID != k2.ID || k2.State != domain.Submitted || k2.Requester != "bob" {
			t.Fatalf("request: %+v %+v %v", m2, k2, err)
		}
		if !k2.ExpiresAt.Equal(clk.Now().Add(2*time.Minute)) || k2.TTLSeconds != 120 {
			t.Fatalf("expiry %v", k2.ExpiresAt)
		}
		_, _, err = s.PostMessage(ctx, "bob", th.ID, store.NewMessage{Kind: domain.Response, Body: armor})
		wantCode(t, err, "invalid_request")
		_, _, err = s.PostMessage(ctx, "bob", th.ID, store.NewMessage{Kind: domain.Request, Body: "", TTLSeconds: 60})
		wantCode(t, err, "invalid_request")

		_, msgs, tasks, err := s.GetThread(ctx, "alice", th.ID)
		if err != nil || len(msgs) != 2 || msgs[0].ID != m1.ID || msgs[1].ID != m2.ID || len(tasks) != 2 {
			t.Fatalf("thread content: %v %+v", err, msgs)
		}
		if tasks[0].RequesterMode != domain.Auto || tasks[1].RequesterMode != domain.Manual {
			t.Fatalf("requester modes %q %q", tasks[0].RequesterMode, tasks[1].RequesterMode)
		}
		if !slices.Equal(tasks[0].Actions, []domain.Action{domain.Cancel, domain.ProvideInput}) ||
			!slices.Equal(tasks[1].Actions, []domain.Action{domain.Accept, domain.Reject}) {
			t.Fatalf("alice actions %v / %v", tasks[0].Actions, tasks[1].Actions)
		}
		if got := eventTypes(t, s, "alice"); !slices.Equal(got[len(got)-3:], []string{"thread.created", "task.created", "task.created"}) {
			t.Fatalf("events %v", got)
		}
	})
}

func TestListThreadsOrder(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		clk := setup(s)
		reg(t, s, "alice")
		reg(t, s, "bob")
		first := directThread(t, s, "alice", "bob")
		clk.Advance(time.Second)
		second := directThread(t, s, "alice", "bob")
		clk.Advance(time.Second)
		must3(s.PostMessage(ctx, "bob", first.ID, store.NewMessage{Kind: domain.Request, Body: armor, TTLSeconds: 60})) // bumps first
		l := must(s.ListThreads(ctx, "alice", 10))
		if len(l) != 2 || l[0].ID != first.ID || l[1].ID != second.ID {
			t.Fatalf("order %+v", l)
		}
		if l := must(s.ListThreads(ctx, "alice", 1)); len(l) != 1 || l[0].ID != first.ID {
			t.Fatalf("limit %+v", l)
		}
	})
}
