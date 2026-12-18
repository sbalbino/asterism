package api_test

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"asterism/internal/store"
	"asterism/internal/store/storetest"
)

// hasKey reports whether key appears anywhere in a decoded JSON value.
func hasKey(v any, key string) bool {
	switch v := v.(type) {
	case obj:
		for k, x := range v {
			if k == key || hasKey(x, key) {
				return true
			}
		}
	case []any:
		for _, x := range v {
			if hasKey(x, key) {
				return true
			}
		}
	}
	return false
}

func actions(m obj) string {
	var out []string
	for _, a := range list(m, "actions") {
		out = append(out, a.(string))
	}
	return strings.Join(out, ",")
}

// groupTask creates a group thread by alice for tag "review" with a request.
func groupTask(e *env, alice string, mode string) (threadID, taskID string) {
	e.t.Helper()
	msg := obj{"kind": "request", "body": "look at it"}
	if mode != "" {
		msg["mode"] = mode
	}
	out := e.ok(alice, "POST", "/v1/threads", obj{"kind": "group", "tag": "review", "title": "t", "message": msg})
	return str(out, "thread", "id"), str(out, "task", "id")
}

func TestModesOnMessages(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		e := newEnv(t, s)
		alice := e.register("alice")
		th, task := groupTask(e, alice, "")
		if got := e.ok(alice, "GET", "/v1/tasks/"+task, nil); str(got, "requesterMode") != "manual" || got["assigneeMode"] != nil {
			t.Fatalf("default modes %v", got)
		}
		auto := e.ok(alice, "POST", "/v1/threads/"+th+"/messages", obj{"kind": "request", "body": "again", "mode": "auto"})
		if str(auto, "task", "requesterMode") != "auto" {
			t.Fatalf("auto %v", auto)
		}
		e.expectErr(alice, "POST", "/v1/threads/"+th+"/messages", obj{"kind": "request", "body": "x", "mode": "robot"}, 400, "invalid_request")
		e.expectErr(alice, "POST", "/v1/threads", obj{"kind": "group", "tag": "review", "title": "t",
			"message": obj{"kind": "request", "body": "x", "mode": "robot"}}, 400, "invalid_request")
		e.expectErr(alice, "POST", "/v1/threads/"+th+"/messages", obj{"kind": "request", "body": "x", "via": "robot"}, 400, "invalid_request")
		e.expectErr(alice, "POST", "/v1/threads", obj{"kind": "group", "tag": "review", "title": "t",
			"message": obj{"kind": "request", "body": "x", "via": "robot"}}, 400, "invalid_request")
		for _, via := range []string{"reviewed", "auto", "person"} {
			got := e.ok(alice, "POST", "/v1/threads/"+th+"/messages", obj{"kind": "request", "body": "x", "via": via})
			if str(got, "message", "via") != via {
				t.Fatalf("post via %s: %v", via, got)
			}
			opened := e.ok(alice, "POST", "/v1/threads", obj{"kind": "group", "tag": "review", "title": "t",
				"message": obj{"kind": "request", "body": "x", "via": via}})
			if str(opened, "message", "via") != via {
				t.Fatalf("create via %s: %v", via, opened)
			}
		}
		e.expectErr(alice, "POST", "/v1/threads/"+th+"/messages", obj{"kind": "info", "body": "x"}, 400, "invalid_request")
		e.expectErr(alice, "POST", "/v1/threads/"+th+"/messages", obj{"kind": "response", "body": "x"}, 400, "invalid_request")
	})
}

func TestInputRounds(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		e := newEnv(t, s)
		alice := e.register("alice")
		bob := e.register("bob", "review")
		carol := e.register("carol", "review")
		thread, task := groupTask(e, alice, "auto")
		path := "/v1/tasks/" + task

		acc := e.ok(bob, "POST", path+"/accept", obj{"mode": "auto", "alerts": obj{"high": 2, "medium": 1}})
		if str(acc, "task", "assigneeMode") != "auto" || str(acc, "task", "requesterMode") != "auto" ||
			dig(acc, "task", "acceptAlerts", "high") != float64(2) || dig(acc, "task", "acceptAlerts", "medium") != float64(1) {
			t.Fatalf("accept %v", acc)
		}

		// request-input: assignee only, body required, via checked
		e.expectErr(alice, "POST", path+"/request-input", obj{"body": "q"}, 403, "forbidden")
		e.expectErr(carol, "POST", path+"/request-input", obj{"body": "q"}, 403, "forbidden")
		e.expectErr(bob, "POST", path+"/request-input", obj{}, 400, "invalid_request")
		e.expectErr(bob, "POST", path+"/request-input", obj{"body": "q", "via": "robot"}, 400, "invalid_request")
		e.expectErr(bob, "POST", path+"/provide-input", obj{"body": "a"}, 409, "invalid_transition")
		e.clk.Advance(time.Second) // messages sort by time: keep them apart
		ask := e.ok(bob, "POST", path+"/request-input", obj{"body": "which file?", "via": "auto"})
		if str(ask, "task", "state") != "input-required" || str(ask, "message", "kind") != "context-request" ||
			str(ask, "message", "via") != "auto" || str(ask, "message", "taskId") != task {
			t.Fatalf("request-input %v", ask)
		}
		if got := e.ok(bob, "GET", path, nil); actions(got) != "reject,fail" {
			t.Fatalf("assignee actions %q", actions(got))
		}
		if got := e.ok(alice, "GET", path, nil); actions(got) != "cancel,provide-input" {
			t.Fatalf("requester actions %q", actions(got))
		}
		e.expectErr(bob, "POST", path+"/complete", obj{"body": "x"}, 409, "invalid_transition")
		// actionable: the requester has to answer, the assignee has reject/fail
		for _, tok := range []string{alice, bob} {
			if got := list(e.ok(tok, "GET", "/v1/tasks?actionable=true", nil), "tasks"); len(got) != 1 {
				t.Fatalf("actionable %v", got)
			}
		}
		if got := list(e.ok(carol, "GET", "/v1/tasks?actionable=true", nil), "tasks"); len(got) != 0 {
			t.Fatalf("carol actionable %v", got)
		}

		e.expectErr(bob, "POST", path+"/provide-input", obj{"body": "a"}, 403, "forbidden")
		e.expectErr(carol, "POST", path+"/provide-input", obj{"body": "a"}, 403, "forbidden")
		e.expectErr(alice, "POST", path+"/provide-input", obj{}, 400, "invalid_request")
		e.clk.Advance(time.Second)
		back := e.ok(alice, "POST", path+"/provide-input", obj{"body": "the main one", "via": "reviewed"})
		if str(back, "task", "state") != "working" || str(back, "message", "kind") != "context" || str(back, "message", "via") != "reviewed" {
			t.Fatalf("provide-input %v", back)
		}

		if hasKey(back, "acceptAlerts") || !hasKey(ask, "acceptAlerts") {
			t.Fatalf("acceptAlerts only for the assignee: %v / %v", ask, back)
		}

		// the whole thread reads in order, with via on the messages
		full := e.ok(carol, "GET", "/v1/threads/"+thread, nil)
		var kinds []string
		for _, m := range list(full, "messages") {
			kinds = append(kinds, str(m.(obj), "kind"))
		}
		if strings.Join(kinds, ",") != "request,context-request,context" {
			t.Fatalf("messages %v", kinds)
		}

		// a second round, then the end
		e.ok(bob, "POST", path+"/request-input", obj{"body": "and the test?"})
		// reject from input-required is the assignee's; the person can sign it
		if got := e.ok(bob, "POST", path+"/reject", obj{"body": "no", "via": "person"}); str(got, "task", "state") != "rejected" || str(got, "message", "via") != "person" {
			t.Fatalf("reject %v", got)
		}
	})
}

func TestInputEventsAndDirect(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		e := newEnv(t, s)
		alice := e.register("alice")
		bob := e.register("bob")
		mallory := e.register("mallory")
		created := e.ok(alice, "POST", "/v1/threads", obj{
			"kind": "direct", "recipient": "bob", "title": armor,
			"message": obj{"kind": "request", "body": armor},
		})
		task := str(created, "task", "id")
		thread := str(created, "thread", "id")
		path := "/v1/tasks/" + task
		last := func() float64 { return e.ok(alice, "GET", "/v1/events?limit=500", nil)["cursor"].(float64) }

		e.ok(bob, "POST", path+"/accept", nil)
		// direct threads: every new body must be armored
		e.expectErr(bob, "POST", path+"/request-input", obj{"body": "plain"}, 400, "not_encrypted")
		e.expectErr(mallory, "POST", path+"/request-input", obj{"body": armor}, 404, "not_found")
		mark := last()
		e.ok(bob, "POST", path+"/request-input", obj{"body": armor})
		e.ok(alice, "POST", path+"/provide-input", obj{"body": armor})
		var got []string
		for _, ev := range list(e.ok(alice, "GET", "/v1/events?since="+itoa(mark), nil), "events") {
			ev := ev.(obj)
			got = append(got, str(ev, "type")+":"+str(ev, "fromState")+">"+str(ev, "toState"))
		}
		want := "message.created:>,task.input_required:working>input-required,message.created:>,task.resumed:input-required>working"
		if strings.Join(got, ",") != want {
			t.Fatalf("events\n got %v\nwant %s", got, want)
		}
		for _, ev := range list(e.ok(mallory, "GET", "/v1/events?since=0", nil), "events") {
			if str(ev.(obj), "contextId") == thread {
				t.Fatalf("mallory sees %v", ev)
			}
		}
	})
}

func TestSupplementWhileSubmitted(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		e := newEnv(t, s)
		alice := e.register("alice")
		bob := e.register("bob", "review")
		_, task := groupTask(e, alice, "")
		path := "/v1/tasks/" + task
		before := e.ok(alice, "GET", "/v1/events?limit=500", nil)["cursor"].(float64)

		e.expectErr(bob, "POST", path+"/provide-input", obj{"body": "more"}, 403, "forbidden")
		sup := e.ok(alice, "POST", path+"/provide-input", obj{"body": "one more detail", "via": "reviewed"})
		if str(sup, "task", "state") != "submitted" || str(sup, "message", "kind") != "context" || str(sup, "task", "finishedAt") != "" {
			t.Fatalf("supplement %v", sup)
		}
		evs := list(e.ok(alice, "GET", "/v1/events?since="+itoa(before), nil), "events")
		if len(evs) != 1 || str(evs[0].(obj), "type") != "message.created" || str(evs[0].(obj), "taskId") != task {
			t.Fatalf("events %v", evs)
		}
		// past its TTL and not yet swept: the supplement is refused
		e.clk.Advance(8 * time.Hour)
		e.expectErr(alice, "POST", path+"/provide-input", obj{"body": "late"}, 409, "task_expired")
	})
}

func TestModeRoute(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		e := newEnv(t, s)
		alice := e.register("alice")
		bob := e.register("bob", "review")
		carol := e.register("carol", "review")
		dave := e.register("dave")
		_, task := groupTask(e, alice, "")
		path := "/v1/tasks/" + task + "/mode"

		if got := e.ok(alice, "POST", path, obj{"mode": "auto"}); str(got, "task", "requesterMode") != "auto" || dig(got, "task", "assigneeMode") != nil {
			t.Fatalf("requester mode %v", got)
		}
		e.expectErr(carol, "POST", path, obj{"mode": "auto"}, 403, "forbidden") // member, not assignee yet
		e.expectErr(dave, "POST", path, obj{"mode": "auto"}, 404, "not_found")
		e.expectErr(alice, "POST", path, obj{"mode": "robot"}, 400, "invalid_request")
		e.expectErr(alice, "POST", path, obj{}, 400, "invalid_request")

		e.ok(bob, "POST", "/v1/tasks/"+task+"/accept", nil)
		got := e.ok(bob, "POST", path, obj{"mode": "auto"})
		if str(got, "task", "assigneeMode") != "auto" || str(got, "task", "requesterMode") != "auto" {
			t.Fatalf("assignee mode %v", got)
		}
		e.expectErr(carol, "POST", path, obj{"mode": "manual"}, 403, "forbidden")
		if got := e.ok(alice, "POST", path, obj{"mode": "manual"}); str(got, "task", "requesterMode") != "manual" || str(got, "task", "assigneeMode") != "auto" {
			t.Fatalf("requester again %v", got)
		}
		e.ok(bob, "POST", "/v1/tasks/"+task+"/complete", obj{"body": "done"})
		e.expectErr(alice, "POST", path, obj{"mode": "auto"}, 409, "invalid_transition")
		e.expectErr(bob, "POST", path, obj{"mode": "auto"}, 409, "invalid_transition")

		var types []string
		for _, ev := range list(e.ok(carol, "GET", "/v1/events?since=0", nil), "events") {
			ev := ev.(obj)
			if str(ev, "type") == "task.mode_changed" {
				types = append(types, str(ev, "fromState")+str(ev, "toState"))
			}
		}
		if len(types) != 3 || types[0] != "" || types[1] != "" || types[2] != "" {
			t.Fatalf("mode_changed events carry no states: %q", types)
		}
	})
}

func TestVerdictRoute(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		e := newEnv(t, s)
		alice := e.register("alice")
		bob := e.register("bob", "review")
		_, task := groupTask(e, alice, "")
		path := "/v1/tasks/" + task + "/verdict"

		e.expectErr(bob, "POST", path, obj{"verdict": "seguro"}, 403, "forbidden") // no assignee yet
		e.ok(bob, "POST", "/v1/tasks/"+task+"/accept", nil)
		e.expectErr(alice, "POST", path, obj{"verdict": "seguro"}, 403, "forbidden")
		e.expectErr(bob, "POST", path, obj{"verdict": "talvez"}, 400, "invalid_request")
		e.expectErr(bob, "POST", path, obj{}, 400, "invalid_request")
		if got := e.ok(bob, "POST", path, obj{"verdict": "suspeito"}); str(got, "task", "verdict") != "suspeito" {
			t.Fatalf("verdict %v", got)
		}
		// it can be written again on every round, also while waiting for input
		e.ok(bob, "POST", "/v1/tasks/"+task+"/request-input", obj{"body": "q"})
		if got := e.ok(bob, "POST", path, obj{"verdict": "fora_da_atuacao"}); str(got, "task", "verdict") != "fora_da_atuacao" {
			t.Fatalf("verdict %v", got)
		}
		e.ok(bob, "POST", "/v1/tasks/"+task+"/reject", obj{})
		e.expectErr(bob, "POST", path, obj{"verdict": "seguro"}, 409, "invalid_transition")
	})
}

// Decision 4: the verdict and the accept alerts belong to the assignee. The
// requester and the other members of the group never see them, in any route,
// and no event carries them.
func TestReviewDataOnlyForAssignee(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		e := newEnv(t, s)
		alice := e.register("alice")
		bob := e.register("bob", "review")
		carol := e.register("carol", "review")
		dave := e.register("dave")
		thread, task := groupTask(e, alice, "")

		acc := e.ok(bob, "POST", "/v1/tasks/"+task+"/accept", obj{"alerts": obj{"high": 3, "medium": 4}})
		ver := e.ok(bob, "POST", "/v1/tasks/"+task+"/verdict", obj{"verdict": "suspeito"})
		// the assignee gets both back, in every route
		for name, v := range map[string]obj{
			"accept": acc["task"].(obj), "verdict": ver["task"].(obj),
			"get":    e.ok(bob, "GET", "/v1/tasks/"+task, nil),
			"list":   list(e.ok(bob, "GET", "/v1/tasks", nil), "tasks")[0].(obj),
			"thread": list(e.ok(bob, "GET", "/v1/threads/"+thread, nil), "tasks")[0].(obj),
		} {
			if !hasKey(v, "acceptAlerts") || dig(v, "acceptAlerts", "high") != float64(3) {
				t.Fatalf("%s: assignee lost acceptAlerts: %v", name, v)
			}
		}
		if str(ver, "task", "verdict") != "suspeito" || str(e.ok(bob, "GET", "/v1/tasks/"+task, nil), "verdict") != "suspeito" {
			t.Fatalf("assignee lost the verdict: %v", ver)
		}

		for who, tok := range map[string]string{"requester": alice, "member": carol} {
			views := map[string]any{
				"get":     e.ok(tok, "GET", "/v1/tasks/"+task, nil),
				"list":    e.ok(tok, "GET", "/v1/tasks", nil),
				"actions": e.ok(tok, "GET", "/v1/tasks?actionable=true", nil),
				"thread":  e.ok(tok, "GET", "/v1/threads/"+thread, nil),
				"events":  e.ok(tok, "GET", "/v1/events?since=0", nil),
			}
			for name, v := range views {
				for _, key := range []string{"verdict", "acceptAlerts"} {
					if hasKey(v, key) {
						t.Fatalf("%s sees %s in %s: %v", who, key, name, v)
					}
				}
			}
		}
		// the requester's own actions on the task do not leak it either
		mode := e.ok(alice, "POST", "/v1/tasks/"+task+"/mode", obj{"mode": "auto"})
		done := e.ok(bob, "POST", "/v1/tasks/"+task+"/complete", obj{"body": "ok"})
		if hasKey(mode, "verdict") || hasKey(mode, "acceptAlerts") {
			t.Fatalf("requester answer leaks: %v", mode)
		}
		if !hasKey(done, "verdict") || !hasKey(done, "acceptAlerts") {
			t.Fatalf("assignee answer lost them: %v", done)
		}
		e.expectErr(dave, "GET", "/v1/tasks/"+task, nil, 404, "not_found")

		// events: metadata only, and the evaluation event has no states or result
		keys := map[string]bool{"id": true, "type": true, "actor": true, "contextId": true, "taskId": true, "messageId": true, "fromState": true, "toState": true, "createdAt": true}
		var evaluated int
		for _, tok := range []string{alice, bob, carol} {
			for _, ev := range list(e.ok(tok, "GET", "/v1/events?since=0", nil), "events") {
				for k := range ev.(obj) {
					if !keys[k] {
						t.Fatalf("event with key %q: %v", k, ev)
					}
				}
				if str(ev.(obj), "type") == "task.evaluated" {
					evaluated++
					if ev.(obj)["fromState"] != nil || ev.(obj)["toState"] != nil {
						t.Fatalf("evaluated event with states: %v", ev)
					}
				}
			}
		}
		if evaluated != 3 {
			t.Fatalf("task.evaluated seen %d times, want 3 (one per reader)", evaluated)
		}
	})
}

func itoa(f float64) string { return strconv.FormatInt(int64(f), 10) }
