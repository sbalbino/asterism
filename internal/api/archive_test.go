package api_test

import (
	"testing"
	"time"

	"asterism/internal/store"
	"asterism/internal/store/storetest"
)

func TestArchiveE2E(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		e := newEnv(t, s)
		alice := e.register("alice")
		bob := e.register("bob", "review")
		carol := e.register("carol")

		created := e.ok(alice, "POST", "/v1/threads", obj{
			"kind": "group", "tag": "review", "title": "Old subject",
			"message": obj{"kind": "request", "body": "look at it"},
		})
		threadID, task := str(created, "thread", "id"), str(created, "task", "id")
		path := "/v1/threads/" + threadID

		e.expectErr(alice, "POST", path+"/archive", nil, 409, "invalid_transition")
		e.ok(alice, "POST", "/v1/tasks/"+task+"/cancel", nil)
		e.expectErr(carol, "POST", path+"/archive", nil, 404, "not_found")

		arch := e.ok(alice, "POST", path+"/archive", nil)
		if str(arch, "thread", "archivedAt") == "" {
			t.Fatalf("archive %v", arch)
		}
		if l := list(e.ok(alice, "GET", "/v1/threads", nil), "threads"); len(l) != 1 || str(l[0].(obj), "archivedAt") == "" {
			t.Fatalf("alice threads %v", l)
		}
		if got := e.ok(alice, "GET", path, nil); str(got, "thread", "archivedAt") == "" {
			t.Fatalf("alice thread %v", got)
		}
		if got := e.ok(bob, "GET", path, nil); dig(got, "thread", "archivedAt") != nil {
			t.Fatalf("bob sees it archived: %v", got)
		}

		un := e.ok(alice, "POST", path+"/unarchive", nil)
		if dig(un, "thread", "archivedAt") != nil {
			t.Fatalf("unarchive %v", un)
		}
		if l := list(e.ok(alice, "GET", "/v1/threads", nil), "threads"); dig(l[0].(obj), "archivedAt") != nil {
			t.Fatalf("still archived %v", l)
		}
	})
}

func TestAutoArchiveE2E(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		e := newEnv(t, s)
		s.AutoArchive = 7 * 24 * time.Hour
		alice := e.register("alice")
		e.register("bob", "review")
		created := e.ok(alice, "POST", "/v1/threads", obj{
			"kind": "group", "tag": "review", "title": "Parada",
			"message": obj{"kind": "request", "body": "alguém?"},
		})
		path := "/v1/threads/" + str(created, "thread", "id")
		e.ok(alice, "POST", "/v1/tasks/"+str(created, "task", "id")+"/cancel", nil)

		e.clk.Advance(7 * 24 * time.Hour)
		got := e.ok(alice, "GET", path, nil)
		if str(got, "thread", "archivedAt") == "" || dig(got, "thread", "archivedAuto") != true {
			t.Fatalf("not auto-archived: %v", got["thread"])
		}
		e.ok(alice, "POST", path+"/archive", nil) // by hand: the flag goes away
		if got := e.ok(alice, "GET", path, nil); dig(got, "thread", "archivedAuto") != nil {
			t.Fatalf("archived by hand still auto: %v", got["thread"])
		}
	})
}
