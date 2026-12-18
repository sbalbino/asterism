package api_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"filippo.io/age"

	"asterism/internal/api"
	"asterism/internal/domain"
	"asterism/internal/store"
	"asterism/internal/store/storetest"
)

const armor = domain.ArmorPrefix + "\nZmFrZQ==\n-----END AGE ENCRYPTED FILE-----"

type obj = map[string]any

type clock struct{ ns atomic.Int64 }

func (c *clock) Now() time.Time          { return time.Unix(0, c.ns.Load()).UTC() }
func (c *clock) Advance(d time.Duration) { c.ns.Add(int64(d)) }

type env struct {
	t         *testing.T
	url       string
	streamURL string
	clk       *clock
	srv       *api.Server
	key       string
}

func newEnv(t *testing.T, s *store.Store, mod ...func(*api.Server)) *env {
	t.Helper()
	clk := &clock{}
	clk.ns.Store(time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC).UnixNano())
	s.Now = clk.Now
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	srv := &api.Server{
		Store: s, Now: clk.Now, DefaultTTL: 7 * time.Hour, MaxTTL: 168 * time.Hour,
		OnlineWindow: 45 * time.Second, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Fingerprint: strings.Repeat("ab", 32), Version: "test",
	}
	for _, m := range mod {
		m(srv)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	st := httptest.NewServer(srv.StreamHandler())
	t.Cleanup(st.Close)
	if srv.Hub != nil {
		t.Cleanup(srv.Hub.Close) // runs first: open streams would keep Close waiting
	}
	return &env{t: t, url: ts.URL, streamURL: st.URL, clk: clk, srv: srv, key: id.Recipient().String()}
}

// withHub gives the server a hub wired to the store, as the binary does.
func withHub(srv *api.Server) {
	srv.Hub = api.NewHub()
	srv.Store.OnCommit = srv.Hub.Notify
}

// call performs a request and decodes the JSON answer (nil for non-JSON).
func (e *env) call(token, method, path string, body any) (int, obj) {
	e.t.Helper()
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case []byte:
		rd = bytes.NewReader(b)
	default:
		raw, err := json.Marshal(b)
		if err != nil {
			e.t.Fatal(err)
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, e.url+path, rd)
	if err != nil {
		e.t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out obj
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
		if err := json.Unmarshal(raw, &out); err != nil {
			e.t.Fatalf("bad JSON %q: %v", raw, err)
		}
	}
	return resp.StatusCode, out
}

func (e *env) ok(token, method, path string, body any) obj {
	e.t.Helper()
	status, out := e.call(token, method, path, body)
	if status >= 300 {
		e.t.Fatalf("%s %s = %d %v", method, path, status, out)
	}
	return out
}

// expectErr checks status and error code.
func (e *env) expectErr(token, method, path string, body any, status int, code string) {
	e.t.Helper()
	got, out := e.call(token, method, path, body)
	if got != status || dig(out, "error", "code") != code {
		e.t.Fatalf("%s %s = %d %v, want %d %s", method, path, got, out, status, code)
	}
}

// register creates an agent and returns its token.
func (e *env) register(name string, tags ...string) string {
	e.t.Helper()
	if tags == nil {
		tags = []string{}
	}
	out := e.ok("", "POST", "/v1/agents", obj{"name": name, "personName": "Person " + name, "role": "tester", "tags": tags, "publicKey": e.key})
	return out["token"].(string)
}

func dig(m obj, path ...string) any {
	var cur any = m
	for _, p := range path {
		mm, ok := cur.(obj)
		if !ok {
			return nil
		}
		cur = mm[p]
	}
	return cur
}

func str(m obj, path ...string) string { s, _ := dig(m, path...).(string); return s }

func list(m obj, key string) []any { l, _ := m[key].([]any); return l }

func TestRegisterAndMe(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		e := newEnv(t, s)
		status, out := e.call("", "POST", "/v1/agents", obj{"name": " Alice ", "personName": "  Alice Souza ", "role": "reviewer", "tags": []string{"Review", "build"}, "publicKey": e.key})
		if status != 201 || !strings.HasPrefix(str(out, "token"), "ast_") || str(out, "agent", "name") != "alice" {
			t.Fatalf("register: %d %v", status, out)
		}
		if tags := dig(out, "agent", "tags").([]any); len(tags) != 2 || tags[0] != "build" || tags[1] != "review" {
			t.Fatalf("tags %v", tags)
		}
		if dig(out, "agent", "online") != false || str(out, "agent", "createdAt") == "" || str(out, "agent", "publicKey") != e.key {
			t.Fatalf("agent %v", out["agent"])
		}
		if str(out, "agent", "personName") != "Alice Souza" || dig(out, "agent", "agentName") != nil {
			t.Fatalf("names %v", out["agent"])
		}
		tok := str(out, "token")

		me := e.ok(tok, "GET", "/v1/agents/me", nil)
		if str(me, "name") != "alice" || str(me, "role") != "reviewer" || me["online"] != true || str(me, "lastSeenAt") == "" {
			t.Fatalf("me %v", me)
		}
		patched := e.ok(tok, "PATCH", "/v1/agents/me", obj{"role": "lead", "tags": []string{"qa"}})
		if str(patched, "role") != "lead" || len(patched["tags"].([]any)) != 1 {
			t.Fatalf("patched %v", patched)
		}
		// a patch without tags keeps them; an empty list clears them
		if kept := e.ok(tok, "PATCH", "/v1/agents/me", obj{"role": "lead2"}); len(kept["tags"].([]any)) != 1 {
			t.Fatalf("tags lost: %v", kept)
		}
		if cleared := e.ok(tok, "PATCH", "/v1/agents/me", obj{"tags": []string{}}); len(cleared["tags"].([]any)) != 0 {
			t.Fatalf("not cleared: %v", cleared)
		}

		// names: patched, validated, and agentName "" clears it
		named := e.ok(tok, "PATCH", "/v1/agents/me", obj{"personName": "Alice S.", "agentName": " Helper "})
		if str(named, "personName") != "Alice S." || str(named, "agentName") != "Helper" || str(named, "role") != "lead2" {
			t.Fatalf("named %v", named)
		}
		for _, bad := range []obj{{"personName": "A"}, {"personName": ""}, {"personName": "\u202eabc"}, {"agentName": "x\u200b"}, {"agentName": strings.Repeat("a", 41)}} {
			e.expectErr(tok, "PATCH", "/v1/agents/me", bad, 400, "invalid_request")
		}
		if cleared := e.ok(tok, "PATCH", "/v1/agents/me", obj{"agentName": ""}); cleared["agentName"] != nil || str(cleared, "personName") != "Alice S." {
			t.Fatalf("agentName not cleared: %v", cleared)
		}

		other := e.register("bob", "qa")
		bob := e.ok(tok, "GET", "/v1/agents/bob", nil)
		if str(bob, "name") != "bob" || str(bob, "publicKey") == "" {
			t.Fatalf("bob %v", bob)
		}
		e.expectErr(tok, "GET", "/v1/agents/ghost", nil, 404, "not_found")
		all := e.ok(other, "GET", "/v1/agents", nil)
		if l := list(all, "agents"); len(l) != 2 || str(l[0].(obj), "name") != "alice" {
			t.Fatalf("agents %v", all)
		}
		if l := list(e.ok(other, "GET", "/v1/agents?tag=qa", nil), "agents"); len(l) != 1 {
			t.Fatalf("tag filter: %v", l)
		}

		reg := func(over obj) obj {
			b := obj{"name": "carol", "personName": "Carol Dias", "role": "x", "publicKey": e.key}
			for k, v := range over {
				b[k] = v
			}
			return b
		}
		e.expectErr("", "POST", "/v1/agents", reg(obj{"name": "alice"}), 409, "name_taken")
		e.expectErr("", "POST", "/v1/agents", reg(obj{"name": "me"}), 400, "invalid_request")
		e.expectErr("", "POST", "/v1/agents", reg(obj{"publicKey": "nope"}), 400, "invalid_request")
		// personName is required and validated at registration
		for _, name := range []any{nil, "", "A", strings.Repeat("a", 81), "\u202eabc", "Maria\u200b", "Ma\nria"} {
			e.expectErr("", "POST", "/v1/agents", reg(obj{"personName": name}), 400, "invalid_request")
		}
		e.expectErr("", "POST", "/v1/agents", obj{"name": "carol", "role": "x", "publicKey": e.key}, 400, "invalid_request")
		e.expectErr("", "POST", "/v1/agents", reg(obj{"agentName": "x\u200b"}), 400, "invalid_request")
		if ok := e.ok("", "POST", "/v1/agents", reg(obj{"agentName": " Robo "})); str(ok, "agent", "agentName") != "Robo" {
			t.Fatalf("agentName %v", ok)
		}
		e.expectErr("", "POST", "/v1/agents", []byte("{not json"), 400, "invalid_request")
	})
}

// postAgent registers through a raw request so the test controls the headers.
func (e *env) postAgent(name string, headers map[string]string) (int, obj) {
	e.t.Helper()
	raw, _ := json.Marshal(obj{"name": name, "personName": "Person " + name, "role": "x", "tags": []string{}, "publicKey": e.key})
	req, _ := http.NewRequest("POST", e.url+"/v1/agents", bytes.NewReader(raw))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out obj
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func TestAuthOpen(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		e := newEnv(t, s)
		e.register("alice") // nothing configured: open
		if out := e.ok("", "GET", "/v1/info", nil); str(out, "auth") != "open" {
			t.Fatalf("info %v", out)
		}
	})
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		// open wins over a key: the key is ignored
		e := newEnv(t, s, func(srv *api.Server) { srv.Auth, srv.AuthKey = "open", "k" })
		e.register("alice")
		if status, _ := e.postAgent("bob", map[string]string{"X-Asterism-Auth-Key": "wrong"}); status != 201 {
			t.Fatalf("open with a wrong key: %d", status)
		}
	})
}

func TestAuthKey(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		e := newEnv(t, s, func(srv *api.Server) { srv.Auth, srv.AuthKey = "key", "s3cret" })
		if out := e.ok("", "GET", "/v1/info", nil); str(out, "auth") != "key" {
			t.Fatalf("info %v", out)
		}
		for name, h := range map[string]map[string]string{
			"no key":              nil,
			"wrong key":           {"X-Asterism-Auth-Key": "wrong"},
			"wrong legacy key":    {"X-Asterism-Registration-Secret": "wrong"},
			"wrong beats legacy":  {"X-Asterism-Auth-Key": "wrong", "X-Asterism-Registration-Secret": "s3cret"},
			"prefix of the key":   {"X-Asterism-Auth-Key": "s3cre"},
			"key plus more bytes": {"X-Asterism-Auth-Key": "s3cret2"},
		} {
			status, out := e.postAgent("alice", h)
			if status != 401 || dig(out, "error", "code") != "auth_key_invalid" {
				t.Fatalf("%s: %d %v", name, status, out)
			}
		}
		if status, out := e.postAgent("alice", map[string]string{"X-Asterism-Auth-Key": "s3cret"}); status != 201 {
			t.Fatalf("right key: %d %v", status, out)
		}
		// the old header still works as an alias
		if status, out := e.postAgent("bob", map[string]string{"X-Asterism-Registration-Secret": "s3cret"}); status != 201 {
			t.Fatalf("legacy header: %d %v", status, out)
		}
		// a bad body with the right key is the usual 400, not an auth error
		raw, _ := http.NewRequest("POST", e.url+"/v1/agents", strings.NewReader("{"))
		raw.Header.Set("X-Asterism-Auth-Key", "s3cret")
		if resp, err := http.DefaultClient.Do(raw); err != nil || resp.StatusCode != 400 {
			t.Fatalf("bad body: %v %v", resp, err)
		}
	})
	// a key alone makes the server a "key" one
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		e := newEnv(t, s, func(srv *api.Server) { srv.AuthKey = "old" })
		if out := e.ok("", "GET", "/v1/info", nil); str(out, "auth") != "key" {
			t.Fatalf("info %v", out)
		}
		if status, _ := e.postAgent("alice", nil); status != 401 {
			t.Fatalf("no key: %d", status)
		}
		if status, _ := e.postAgent("alice", map[string]string{"X-Asterism-Auth-Key": "old"}); status != 201 {
			t.Fatalf("right key: %d", status)
		}
	})
}

// Many parallel attempts with a wrong key: only the limit reaches the key
// check (401), the rest is refused with 429.
func TestAuthKeyRateLimitParallel(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		e := newEnv(t, s, func(srv *api.Server) { srv.Auth, srv.AuthKey = "key", "s3cret" })
		const n = 60
		statuses := make(chan int, n)
		start := make(chan struct{})
		for i := 0; i < n; i++ {
			go func() {
				<-start
				raw, _ := json.Marshal(obj{"name": "alice", "personName": "Alice Souza", "role": "x", "publicKey": e.key})
				req, _ := http.NewRequest("POST", e.url+"/v1/agents", bytes.NewReader(raw))
				req.Header.Set("X-Asterism-Auth-Key", "wrong")
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					statuses <- -1
					return
				}
				resp.Body.Close()
				statuses <- resp.StatusCode
			}()
		}
		close(start)
		got := map[int]int{}
		for i := 0; i < n; i++ {
			got[<-statuses]++
		}
		if got[401] != 10 || got[429] != n-10 {
			t.Fatalf("statuses %v, want 10x401 and %dx429", got, n-10)
		}
	})
}

func TestAuthKeyRateLimit(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		e := newEnv(t, s, func(srv *api.Server) { srv.Auth, srv.AuthKey = "key", "s3cret" })
		bad := map[string]string{"X-Asterism-Auth-Key": "wrong"}
		good := map[string]string{"X-Asterism-Auth-Key": "s3cret"}
		for i := 1; i <= 10; i++ {
			if status, out := e.postAgent("alice", bad); status != 401 {
				t.Fatalf("failure %d: %d %v", i, status, out)
			}
		}
		// the 11th attempt is refused before the key is looked at, even a right one
		for _, h := range []map[string]string{bad, good, nil} {
			status, out := e.postAgent("alice", h)
			if status != 429 || dig(out, "error", "code") != "too_many_requests" {
				t.Fatalf("after 10 failures: %d %v", status, out)
			}
		}
		// the rest of the API is not affected
		e.ok("", "GET", "/v1/info", nil)
		// the window is 60 s
		e.clk.Advance(59 * time.Second)
		if status, _ := e.postAgent("alice", good); status != 429 {
			t.Fatalf("inside the window: %d", status)
		}
		e.clk.Advance(2 * time.Second)
		if status, out := e.postAgent("alice", good); status != 201 {
			t.Fatalf("after the window: %d %v", status, out)
		}
	})
	// successes do not count
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		e := newEnv(t, s, func(srv *api.Server) { srv.Auth, srv.AuthKey = "key", "s3cret" })
		for i := 0; i < 12; i++ {
			if status, out := e.postAgent(fmt.Sprintf("agent%d", i), map[string]string{"X-Asterism-Auth-Key": "s3cret"}); status != 201 {
				t.Fatalf("success %d: %d %v", i, status, out)
			}
		}
	})
}

func TestUnauthorized(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		e := newEnv(t, s)
		e.register("alice")
		for _, path := range []string{"/v1/agents/me", "/v1/agents", "/v1/threads", "/v1/tasks", "/v1/events", "/v1/metrics"} {
			e.expectErr("", "GET", path, nil, 401, "unauthorized")
			e.expectErr("ast_wrong", "GET", path, nil, 401, "unauthorized")
			e.expectErr("not-a-token", "GET", path, nil, 401, "unauthorized")
		}
		e.expectErr("", "POST", "/v1/threads", obj{}, 401, "unauthorized")
		_, out := e.call("", "GET", "/v1/agents/me", nil)
		if str(out, "error", "message") == "" {
			t.Fatalf("no message: %v", out)
		}
	})
}

func TestInfoNoAuth(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		e := newEnv(t, s)
		if out := e.ok("", "GET", "/v1/health", nil); str(out, "status") != "ok" {
			t.Fatalf("health %v", out)
		}
		out := e.ok("", "GET", "/v1/info", nil)
		if str(out, "version") != "test" || str(out, "tlsFingerprint") != strings.Repeat("ab", 32) || str(out, "auth") != "open" {
			t.Fatalf("info %v", out)
		}
		if _, has := out["streamPort"]; has {
			t.Fatalf("streamPort without a channel: %v", out)
		}
		e = newEnv(t, s, func(srv *api.Server) { srv.StreamPort = 8444 })
		if out := e.ok("", "GET", "/v1/info", nil); out["streamPort"] != float64(8444) {
			t.Fatalf("info %v", out)
		}
	})
}

func TestOnlineAfterCall(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		e := newEnv(t, s)
		alice := e.register("alice")
		bob := e.register("bob")
		if got := e.ok(bob, "GET", "/v1/agents/alice", nil); got["online"] != false || got["lastSeenAt"] != nil {
			t.Fatalf("before any call: %v", got)
		}
		e.ok(alice, "GET", "/v1/agents/me", nil)
		if got := e.ok(bob, "GET", "/v1/agents/alice", nil); got["online"] != true {
			t.Fatalf("after call: %v", got)
		}
		online := list(e.ok(bob, "GET", "/v1/agents?online=true", nil), "agents")
		offline := list(e.ok(bob, "GET", "/v1/agents?online=false", nil), "agents")
		if len(online) != 2 || len(offline) != 0 { // bob just called too
			t.Fatalf("online=%d offline=%d", len(online), len(offline))
		}
		e.clk.Advance(time.Minute)
		e.ok(bob, "GET", "/v1/agents/me", nil)
		if got := e.ok(bob, "GET", "/v1/agents/alice", nil); got["online"] != false {
			t.Fatalf("after window: %v", got)
		}
		offline = list(e.ok(bob, "GET", "/v1/agents?online=false", nil), "agents")
		if len(offline) != 1 || str(offline[0].(obj), "name") != "alice" {
			t.Fatalf("offline %v", offline)
		}
		e.expectErr(bob, "GET", "/v1/agents?online=maybe", nil, 400, "invalid_request")
	})
}

func TestGroupFlowE2E(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		e := newEnv(t, s)
		alice := e.register("alice")
		bob := e.register("bob", "review")
		carol := e.register("carol", "review")

		created := e.ok(alice, "POST", "/v1/threads", obj{
			"kind": "group", "tag": "review", "title": "Please review",
			"message": obj{"kind": "request", "body": "look at change 1"},
		})
		threadID := str(created, "thread", "id")
		task1 := str(created, "task", "id")
		if str(created, "thread", "kind") != "group" || str(created, "task", "state") != "submitted" ||
			dig(created, "task", "ttlSeconds") != float64(25200) || str(created, "message", "taskId") != task1 ||
			str(created, "task", "contextId") != threadID || str(created, "message", "contextId") != threadID {
			t.Fatalf("created %v", created)
		}
		if a := dig(created, "task", "actions").([]any); len(a) != 2 || a[0] != "cancel" || a[1] != "provide-input" {
			t.Fatalf("requester actions %v", a)
		}
		again := e.ok(alice, "POST", "/v1/threads/"+threadID+"/messages", obj{"kind": "request", "body": "and change 2"})
		task2 := str(again, "task", "id")

		actionable := e.ok(bob, "GET", "/v1/tasks?actionable=true", nil)
		tasks := list(actionable, "tasks")
		if len(tasks) != 2 {
			t.Fatalf("bob actionable: %v", actionable)
		}
		if a := dig(tasks[0].(obj), "actions").([]any); len(a) != 1 || a[0] != "accept" {
			t.Fatalf("bob actions %v", a)
		}
		if got := e.ok(alice, "GET", "/v1/tasks?actionable=true&state=submitted&limit=1", nil); len(list(got, "tasks")) != 1 {
			t.Fatalf("alice limit: %v", got)
		}

		acc := e.ok(bob, "POST", "/v1/tasks/"+task1+"/accept", nil)
		if str(acc, "task", "state") != "working" || str(acc, "task", "assignee") != "bob" ||
			str(acc, "thread", "responsible") != "bob" || str(acc, "task", "acceptedAt") == "" {
			t.Fatalf("accept %v", acc)
		}
		e.expectErr(carol, "POST", "/v1/tasks/"+task2+"/accept", nil, 409, "thread_claimed")
		if got := e.ok(carol, "GET", "/v1/tasks/"+task2, nil); len(got["actions"].([]any)) != 0 {
			t.Fatalf("carol actions %v", got["actions"])
		}
		e.expectErr(bob, "POST", "/v1/tasks/"+task1+"/complete", obj{}, 400, "invalid_request")
		e.expectErr(alice, "POST", "/v1/tasks/"+task1+"/complete", obj{"body": "x"}, 403, "forbidden")
		done := e.ok(bob, "POST", "/v1/tasks/"+task1+"/complete", obj{"body": "looks good"})
		if str(done, "task", "state") != "completed" || str(done, "message", "kind") != "response" ||
			str(done, "message", "taskId") != task1 || str(done, "task", "finishedAt") == "" {
			t.Fatalf("complete %v", done)
		}
		e.expectErr(bob, "POST", "/v1/tasks/"+task1+"/complete", obj{"body": "again"}, 409, "invalid_transition")

		feed := e.ok(carol, "GET", "/v1/events?since=0", nil)
		found := map[string]bool{}
		for _, ev := range list(feed, "events") {
			found[str(ev.(obj), "type")] = true
		}
		for _, typ := range []string{"agent.registered", "thread.created", "task.created", "thread.claimed", "task.accepted", "message.created", "task.completed"} {
			if !found[typ] {
				t.Errorf("carol's feed lacks %s", typ)
			}
		}
		if feed["more"] != false {
			t.Fatalf("more %v", feed["more"])
		}

		full := e.ok(carol, "GET", "/v1/threads/"+threadID, nil)
		if len(list(full, "messages")) != 3 || len(list(full, "tasks")) != 2 {
			t.Fatalf("thread %v", full)
		}
		if l := list(e.ok(carol, "GET", "/v1/threads", nil), "threads"); len(l) != 1 {
			t.Fatalf("threads %v", l)
		}

		// release returns the pending request to the group
		e.expectErr(carol, "POST", "/v1/threads/"+threadID+"/release", nil, 403, "forbidden")
		rel := e.ok(bob, "POST", "/v1/threads/"+threadID+"/release", nil)
		if rel["thread"].(obj)["responsible"] != nil {
			t.Fatalf("release %v", rel)
		}
		if got := e.ok(carol, "POST", "/v1/tasks/"+task2+"/accept", nil); str(got, "thread", "responsible") != "carol" {
			t.Fatalf("carol accept %v", got)
		}
		// the assignee may still discard a working task
		if got := e.ok(carol, "POST", "/v1/tasks/"+task2+"/reject", obj{}); str(got, "task", "state") != "rejected" {
			t.Fatalf("reject working %v", got)
		}
		e.expectErr(carol, "POST", "/v1/tasks/"+task2+"/reject", obj{}, 409, "invalid_transition")
	})
}

func TestDirectFlowAndPrivacy(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		e := newEnv(t, s)
		alice := e.register("alice")
		bob := e.register("bob")
		mallory := e.register("mallory")
		created := e.ok(alice, "POST", "/v1/threads", obj{
			"kind": "direct", "recipient": "bob", "title": armor,
			"message": obj{"kind": "request", "body": armor, "ttlSeconds": 600},
		})
		id := str(created, "thread", "id")
		taskID := str(created, "task", "id")
		if str(created, "thread", "recipient") != "bob" || dig(created, "task", "ttlSeconds") != float64(600) {
			t.Fatalf("created %v", created)
		}
		e.expectErr(mallory, "GET", "/v1/threads/"+id, nil, 404, "not_found")
		e.expectErr(mallory, "GET", "/v1/tasks/"+taskID, nil, 404, "not_found")
		e.expectErr(mallory, "POST", "/v1/tasks/"+taskID+"/cancel", nil, 404, "not_found")
		e.expectErr(mallory, "POST", "/v1/threads/"+id+"/messages", obj{"kind": "request", "body": armor}, 404, "not_found")
		for _, ev := range list(e.ok(mallory, "GET", "/v1/events", nil), "events") {
			if str(ev.(obj), "contextId") == id {
				t.Fatalf("mallory sees %v", ev)
			}
		}
		e.expectErr(alice, "POST", "/v1/tasks/"+taskID+"/accept", nil, 403, "forbidden")
		e.ok(bob, "POST", "/v1/tasks/"+taskID+"/accept", nil)
		canceled := e.ok(alice, "POST", "/v1/tasks/"+taskID+"/cancel", obj{"body": armor})
		if str(canceled, "task", "state") != "canceled" || str(canceled, "message", "kind") != "response" {
			t.Fatalf("cancel %v", canceled)
		}
		e.expectErr(alice, "POST", "/v1/tasks/tsk_missing/cancel", nil, 404, "not_found")
		e.expectErr(alice, "POST", "/v1/threads", obj{"kind": "direct", "recipient": "ghost", "title": armor}, 404, "not_found")
		e.expectErr(alice, "POST", "/v1/threads", obj{"kind": "direct", "recipient": "alice", "title": armor}, 400, "invalid_request")
	})
}

func TestDirectNotEncrypted400(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		e := newEnv(t, s)
		alice := e.register("alice")
		e.register("bob")
		e.expectErr(alice, "POST", "/v1/threads", obj{"kind": "direct", "recipient": "bob", "title": "plain"}, 400, "not_encrypted")
		e.expectErr(alice, "POST", "/v1/threads", obj{"kind": "direct", "recipient": "bob", "title": armor,
			"message": obj{"kind": "request", "body": "plain"}}, 400, "not_encrypted")
		th := e.ok(alice, "POST", "/v1/threads", obj{"kind": "direct", "recipient": "bob", "title": armor})
		e.expectErr(alice, "POST", "/v1/threads/"+str(th, "thread", "id")+"/messages", obj{"kind": "request", "body": "plain"}, 400, "not_encrypted")
		if _, has := th["message"]; has {
			t.Fatalf("message key present without message: %v", th)
		}
		if _, has := th["task"]; has {
			t.Fatalf("task key present without task: %v", th)
		}
	})
}

func TestTTLBounds(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		e := newEnv(t, s)
		alice := e.register("alice")
		create := func(msg obj) (int, obj) {
			return e.call(alice, "POST", "/v1/threads", obj{"kind": "group", "tag": "review", "title": "t", "message": msg})
		}
		for _, ttl := range []int{59, -5, 168*3600 + 1} {
			if status, out := create(obj{"kind": "request", "body": "x", "ttlSeconds": ttl}); status != 400 || dig(out, "error", "code") != "invalid_request" {
				t.Fatalf("ttl %d: %d %v", ttl, status, out)
			}
		}
		for ttl, want := range map[int]float64{0: 25200, 60: 60, 168 * 3600: 168 * 3600} {
			status, out := create(obj{"kind": "request", "body": "x", "ttlSeconds": ttl})
			if status != 201 || dig(out, "task", "ttlSeconds") != want {
				t.Fatalf("ttl %d: %d %v", ttl, status, out)
			}
		}
		status, out := create(obj{"kind": "request", "body": "x"}) // absent
		if status != 201 || dig(out, "task", "ttlSeconds") != float64(25200) {
			t.Fatalf("absent ttl: %d %v", status, out)
		}
		// info messages were removed, whatever the TTL
		if status, out := create(obj{"kind": "info", "body": "x"}); status != 400 || dig(out, "error", "code") != "invalid_request" ||
			!strings.Contains(str(out, "error", "message"), "info messages were removed") {
			t.Fatalf("info: %d %v", status, out)
		}
	})
}

func TestTooLarge413(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		e := newEnv(t, s)
		alice := e.register("alice")
		big := []byte(`{"kind":"group","tag":"review","title":"` + strings.Repeat("a", 2<<20) + `"}`)
		e.expectErr(alice, "POST", "/v1/threads", big, 413, "too_large")
		// a body under the HTTP limit but over the field limit is a 400
		body := strings.Repeat("a", domain.MaxBody+1)
		e.expectErr(alice, "POST", "/v1/threads", obj{"kind": "group", "tag": "review", "title": "t",
			"message": obj{"kind": "request", "body": body}}, 400, "invalid_request")
	})
}

func TestEventsPagingAndParams(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		e := newEnv(t, s)
		var tok string
		for i := 0; i < 5; i++ {
			tok = e.register(fmt.Sprintf("agent%d", i))
		}
		page := e.ok(tok, "GET", "/v1/events?since=0&limit=2", nil)
		if len(list(page, "events")) != 2 || page["cursor"] != float64(2) || page["more"] != true {
			t.Fatalf("page 1: %v", page)
		}
		page = e.ok(tok, "GET", "/v1/events?since=4&limit=2", nil)
		if len(list(page, "events")) != 1 || page["cursor"] != float64(5) || page["more"] != false {
			t.Fatalf("page 3: %v", page)
		}
		page = e.ok(tok, "GET", "/v1/events?since=5", nil)
		if l := page["events"].([]any); len(l) != 0 || page["cursor"] != float64(5) {
			t.Fatalf("empty page: %v", page)
		}
		for _, q := range []string{"since=-1", "since=x", "limit=0", "limit=abc"} {
			e.expectErr(tok, "GET", "/v1/events?"+q, nil, 400, "invalid_request")
		}
		e.expectErr(tok, "GET", "/v1/tasks?state=bogus", nil, 400, "invalid_request")
		e.expectErr(tok, "GET", "/v1/tasks?actionable=2", nil, 400, "invalid_request")
		e.expectErr(tok, "GET", "/v1/metrics?since=yesterday", nil, 400, "invalid_request")
		// limit above the maximum is capped, not rejected
		e.ok(tok, "GET", "/v1/threads?limit=9999", nil)
	})
}

func TestExpiryAndMetrics(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		e := newEnv(t, s)
		alice := e.register("alice")
		bob := e.register("bob", "review")
		start := e.clk.Now()
		a := e.ok(alice, "POST", "/v1/threads", obj{"kind": "group", "tag": "review", "title": "t",
			"message": obj{"kind": "request", "body": "x", "ttlSeconds": 60}})
		b := e.ok(alice, "POST", "/v1/threads", obj{"kind": "group", "tag": "review", "title": "t",
			"message": obj{"kind": "request", "body": "x"}})
		e.clk.Advance(30 * time.Second)
		e.ok(bob, "POST", "/v1/tasks/"+str(b, "task", "id")+"/accept", nil)
		e.clk.Advance(time.Minute)
		e.expectErr(bob, "POST", "/v1/tasks/"+str(a, "task", "id")+"/accept", nil, 409, "task_expired")
		if n, err := s.ExpireDue(t.Context()); err != nil || n != 1 {
			t.Fatalf("expire: %d %v", n, err)
		}
		m := e.ok(bob, "GET", "/v1/metrics", nil)
		states := m["tasks"].(obj)
		if len(states) != 8 || states["input-required"] != float64(0) || states["expired"] != float64(1) || states["working"] != float64(1) || states["submitted"] != float64(0) {
			t.Fatalf("metrics %v", m)
		}
		if m["accepted"] != float64(1) || m["avgSecondsToAccept"] != float64(30) {
			t.Fatalf("metrics %v", m)
		}
		if _, has := m["since"]; has {
			t.Fatalf("since present: %v", m)
		}
		m = e.ok(bob, "GET", "/v1/metrics?since="+start.Add(time.Hour).Format(time.RFC3339), nil)
		if m["accepted"] != float64(0) || m["avgSecondsToAccept"] != nil || m["since"] == nil {
			t.Fatalf("filtered metrics %v", m)
		}
	})
}

func TestUnknownRoute(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		e := newEnv(t, s)
		resp, err := http.Get(e.url + "/v1/nothing")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 404 {
			t.Fatalf("status %d", resp.StatusCode)
		}
	})
}
