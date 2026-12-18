package store_test

import (
	"slices"
	"testing"
	"time"

	"asterism/internal/domain"
	"asterism/internal/store"
	"asterism/internal/store/storetest"
)

func TestRegisterDuplicateName(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		reg(t, s, "alice")
		_, err := s.RegisterAgent(ctx, store.NewAgent{Name: " Alice ", Role: "r", PublicKey: publicKey(t)}, domain.HashToken("other"))
		wantCode(t, err, "name_taken")
		_, err = s.RegisterAgent(ctx, store.NewAgent{Name: "me", Role: "r", PublicKey: publicKey(t)}, domain.HashToken("x"))
		wantCode(t, err, "invalid_request")
		_, err = s.RegisterAgent(ctx, store.NewAgent{Name: "bob", Role: "r", PublicKey: "age1bad"}, domain.HashToken("y"))
		wantCode(t, err, "invalid_request")
	})
}

func TestRegisterNormalizes(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		a, err := s.RegisterAgent(ctx, store.NewAgent{Name: " Bob ", Role: "dev", PublicKey: publicKey(t), Tags: []string{"Review", "build"}}, domain.HashToken("z"))
		if err != nil || a.Name != "bob" || !slices.Equal(a.Tags, []string{"build", "review"}) {
			t.Fatalf("got %+v, %v", a, err)
		}
		got := must(s.GetAgent(ctx, "bob"))
		if !slices.Equal(got.Tags, a.Tags) || got.PublicKey != publicKey(t) || got.LastSeenAt != nil {
			t.Fatalf("got %+v", got)
		}
		_, err = s.GetAgent(ctx, "nobody")
		wantCode(t, err, "not_found")
	})
}

func TestListByTagAndOnline(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		clk := setup(s)
		reg(t, s, "carol", "review")
		reg(t, s, "alice", "review", "build")
		reg(t, s, "bob")
		if err := s.TouchAgent(ctx, "alice"); err != nil {
			t.Fatal(err)
		}
		clk.Advance(30 * time.Second)
		if err := s.TouchAgent(ctx, "bob"); err != nil {
			t.Fatal(err)
		}
		names := func(f store.AgentFilter) []string {
			var out []string
			for _, a := range must(s.ListAgents(ctx, f)) {
				out = append(out, a.Name)
			}
			return out
		}
		if got := names(store.AgentFilter{}); !slices.Equal(got, []string{"alice", "bob", "carol"}) {
			t.Fatalf("all: %v", got)
		}
		if got := names(store.AgentFilter{Tag: "review"}); !slices.Equal(got, []string{"alice", "carol"}) {
			t.Fatalf("tag: %v", got)
		}
		yes, no := true, false
		cut := clk.Now().Add(-20 * time.Second) // alice was seen 30 s ago, bob just now
		if got := names(store.AgentFilter{Online: &yes, OnlineCutoff: cut}); !slices.Equal(got, []string{"bob"}) {
			t.Fatalf("online: %v", got)
		}
		if got := names(store.AgentFilter{Online: &no, OnlineCutoff: cut}); !slices.Equal(got, []string{"alice", "carol"}) {
			t.Fatalf("offline: %v", got)
		}
		if got := names(store.AgentFilter{Tag: "review", Online: &no, OnlineCutoff: cut}); !slices.Equal(got, []string{"alice", "carol"}) {
			t.Fatalf("tag+offline: %v", got)
		}
	})
}

func TestTouchThrottled(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		clk := setup(s)
		reg(t, s, "alice")
		first := clk.Now()
		s.TouchAgent(ctx, "alice")
		clk.Advance(3 * time.Second)
		s.TouchAgent(ctx, "alice") // within 5 s: no write
		a := must(s.GetAgent(ctx, "alice"))
		if a.LastSeenAt == nil || !a.LastSeenAt.Equal(first) {
			t.Fatalf("lastSeenAt = %v, want %v", a.LastSeenAt, first)
		}
		clk.Advance(3 * time.Second)
		s.TouchAgent(ctx, "alice")
		a = must(s.GetAgent(ctx, "alice"))
		if !a.LastSeenAt.Equal(clk.Now()) {
			t.Fatalf("lastSeenAt = %v, want %v", a.LastSeenAt, clk.Now())
		}
	})
}

func TestUpdateTagsReplaces(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		reg(t, s, "alice", "a", "b")
		tags := []string{"c", "B"}
		role := "lead"
		a := must(s.UpdateAgent(ctx, "alice", store.AgentPatch{Role: &role, Tags: &tags}))
		if !slices.Equal(a.Tags, []string{"b", "c"}) || a.Role != "lead" {
			t.Fatalf("got %+v", a)
		}
		// nil leaves things untouched
		a = must(s.UpdateAgent(ctx, "alice", store.AgentPatch{}))
		if !slices.Equal(a.Tags, []string{"b", "c"}) || a.Role != "lead" {
			t.Fatalf("got %+v", a)
		}
		empty := []string{}
		a = must(s.UpdateAgent(ctx, "alice", store.AgentPatch{Tags: &empty}))
		if len(a.Tags) != 0 {
			t.Fatalf("got %+v", a)
		}
		bad := []string{"ok", "no spaces"}
		_, err := s.UpdateAgent(ctx, "alice", store.AgentPatch{Tags: &bad})
		wantCode(t, err, "invalid_request")
		_, err = s.UpdateAgent(ctx, "ghost", store.AgentPatch{Role: &role})
		wantCode(t, err, "not_found")
		if got := eventTypes(t, s, "alice"); !slices.Contains(got, "agent.updated") {
			t.Fatalf("events %v", got)
		}
	})
}

func TestReregisterChangesToken(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		old := reg(t, s, "alice")
		if a := must(s.AgentByTokenHash(ctx, old)); a.Name != "alice" {
			t.Fatalf("got %+v", a)
		}
		fresh := domain.HashToken("new-token")
		if err := s.ReregisterAgent(ctx, "alice", publicKey(t), fresh); err != nil {
			t.Fatal(err)
		}
		_, err := s.AgentByTokenHash(ctx, old)
		wantCode(t, err, "not_found")
		if a := must(s.AgentByTokenHash(ctx, fresh)); a.Name != "alice" {
			t.Fatalf("got %+v", a)
		}
		wantCode(t, s.ReregisterAgent(ctx, "ghost", publicKey(t), "h"), "not_found")
		wantCode(t, s.ReregisterAgent(ctx, "alice", "bad", "h"), "invalid_request")
		if got := eventTypes(t, s, "alice"); !slices.Contains(got, "agent.key_changed") {
			t.Fatalf("events %v", got)
		}
	})
}
