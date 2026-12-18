package api_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"asterism/internal/api"
	"asterism/internal/memory"
	"asterism/internal/store"
	"asterism/internal/store/storetest"
)

type fakeSearch struct {
	hits    []memory.Hit
	err     error
	limit   int
	lexOnly bool
	engine  string
}

func (f *fakeSearch) Search(_ context.Context, _ string, limit int, lexOnly bool) ([]memory.Hit, string, error) {
	f.limit, f.lexOnly = limit, lexOnly
	if f.engine == "" {
		return f.hits, "meilisearch", f.err
	}
	return f.hits, f.engine, f.err
}

func TestNotesRoutes(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		var mu sync.Mutex
		var changed []string
		e := newEnv(t, s, func(srv *api.Server) {
			srv.OnNoteChanged = func(id string) { mu.Lock(); changed = append(changed, id); mu.Unlock() }
		})
		alice, bob := e.register("alice"), e.register("bob")

		out := e.ok(alice, "POST", "/v1/notes", obj{"title": " Deploy ", "body": "rollback with kubectl", "tags": []string{"ops", "deploy"}})
		id := str(out, "note", "id")
		if !strings.HasPrefix(id, "mem_") || str(out, "note", "title") != "Deploy" || str(out, "note", "author") != "alice" ||
			str(out, "note", "body") != "rollback with kubectl" || dig(out, "note", "tags").([]any)[0] != "deploy" {
			t.Fatalf("create: %v", out)
		}
		if status, _ := e.call(alice, "POST", "/v1/notes", obj{"title": "", "body": "x"}); status != 400 {
			t.Fatalf("empty title = %d", status)
		}
		// no tags: never null
		out = e.ok(bob, "POST", "/v1/notes", obj{"title": "Other", "body": "plain"})
		if tags, ok := dig(out, "note", "tags").([]any); !ok || len(tags) != 0 {
			t.Fatalf("tags = %v", dig(out, "note", "tags"))
		}

		out = e.ok(bob, "GET", "/v1/notes?author=alice", nil)
		items := list(out, "notes")
		if len(items) != 1 {
			t.Fatalf("list = %v", out)
		}
		if _, has := items[0].(obj)["body"]; has {
			t.Fatalf("list carries body: %v", items[0])
		}
		if n := len(list(e.ok(bob, "GET", "/v1/notes?tag=ops", nil), "notes")); n != 1 {
			t.Fatalf("tag filter = %d", n)
		}
		e.expectErr(bob, "GET", "/v1/notes?limit=0", nil, 400, "invalid_request")

		out = e.ok(bob, "GET", "/v1/notes/"+id, nil)
		if str(out, "body") != "rollback with kubectl" || str(out, "id") != id {
			t.Fatalf("get: %v", out)
		}

		e.expectErr(bob, "PATCH", "/v1/notes/"+id, obj{"body": "hijack"}, 403, "forbidden")
		e.expectErr(alice, "PATCH", "/v1/notes/"+id, obj{}, 400, "invalid_request")
		out = e.ok(alice, "PATCH", "/v1/notes/"+id, obj{"body": "new body", "tags": []string{}})
		if str(out, "note", "body") != "new body" || len(dig(out, "note", "tags").([]any)) != 0 {
			t.Fatalf("patch: %v", out)
		}

		e.expectErr(bob, "POST", "/v1/notes/"+id+"/retire", nil, 403, "forbidden")
		out = e.ok(alice, "POST", "/v1/notes/"+id+"/retire", nil)
		if dig(out, "note", "retiredAt") == nil || dig(out, "note", "body") != nil {
			t.Fatalf("retire: %v", out)
		}
		e.expectErr(bob, "GET", "/v1/notes/"+id, nil, 404, "not_found")
		e.expectErr(alice, "POST", "/v1/notes/"+id+"/retire", nil, 404, "not_found")
		e.expectErr(alice, "PATCH", "/v1/notes/"+id, obj{"body": "x"}, 404, "not_found")
		e.expectErr("", "GET", "/v1/notes", nil, 401, "unauthorized")

		mu.Lock()
		defer mu.Unlock()
		if len(changed) != 4 || changed[0] != id || changed[2] != id || changed[3] != id {
			t.Fatalf("OnNoteChanged = %v (id %s)", changed, id)
		}

		ev := e.ok(bob, "GET", "/v1/events", nil)
		var types []string
		for _, x := range list(ev, "events") {
			m := x.(obj)
			if strings.HasPrefix(str(m, "type"), "note.") {
				types = append(types, str(m, "type"))
				if str(m, "noteId") == "" {
					t.Fatalf("event without noteId: %v", m)
				}
			} else if _, has := m["noteId"]; has {
				t.Fatalf("noteId on %v", m)
			}
		}
		if fmt.Sprint(types) != "[note.published note.published note.updated note.retired]" {
			t.Fatalf("event types = %v", types)
		}
	})
}

func TestNotesChangedOrder(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		var got []string
		e := newEnv(t, s, func(srv *api.Server) { srv.OnNoteChanged = func(id string) { got = append(got, id) } })
		tok := e.register("alice")
		id := str(e.ok(tok, "POST", "/v1/notes", obj{"title": "a", "body": "b"}), "note", "id")
		e.ok(tok, "PATCH", "/v1/notes/"+id, obj{"title": "c"})
		e.ok(tok, "POST", "/v1/notes/"+id+"/retire", nil)
		e.call(tok, "POST", "/v1/notes/"+id+"/retire", nil) // fails: no callback
		if len(got) != 3 || got[0] != id || got[1] != id || got[2] != id {
			t.Fatalf("got %v", got)
		}
	})
}

func TestNotesSearch(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		e := newEnv(t, s)
		tok := e.register("alice")
		a := str(e.ok(tok, "POST", "/v1/notes", obj{"title": "Deploy guide", "body": "rollback the deploy with kubectl"}), "note", "id")
		b := str(e.ok(tok, "POST", "/v1/notes", obj{"title": "Cooking", "body": "salt and deploy"}), "note", "id")

		// default searcher: basic, and "search" is not taken as an id
		out := e.ok(tok, "GET", "/v1/notes/search?q=rollback", nil)
		res := list(out, "results")
		if str(out, "engine") != "basic" || len(res) != 1 {
			t.Fatalf("basic: %v", out)
		}
		r := res[0].(obj)
		if str(r, "id") != a || str(r, "title") != "Deploy guide" || str(r, "author") != "alice" || str(r, "snippet") == "" || r["score"] == nil || r["tags"] == nil || r["updatedAt"] == nil {
			t.Fatalf("result: %v", r)
		}

		for _, q := range []string{"", "%20%20", "a%0Ab", "a%0Db", strings.Repeat("a", 501)} {
			e.expectErr(tok, "GET", "/v1/notes/search?q="+q, nil, 400, "invalid_request")
		}
		e.expectErr(tok, "GET", "/v1/notes/search?q=deploy&limit=0", nil, 400, "invalid_request")
		e.expectErr(tok, "GET", "/v1/notes/search?q=deploy&limit=x", nil, 400, "invalid_request")
		e.expectErr(tok, "GET", "/v1/notes/search?q=deploy&lex=maybe", nil, 400, "invalid_request")
		if status, _ := e.call(tok, "GET", "/v1/notes/search?q="+strings.Repeat("a", 500), nil); status != 200 {
			t.Fatalf("500 bytes = %d", status)
		}
		if n := len(list(e.ok(tok, "GET", "/v1/notes/search?q=deploy&limit=1000", nil), "results")); n != 2 {
			t.Fatalf("limit cap: %d", n)
		}
		if n := len(list(e.ok(tok, "GET", "/v1/notes/search?q=deploy&limit=1", nil), "results")); n != 1 {
			t.Fatalf("limit 1: %d", n)
		}

		// a searcher that answers: engine meilisearch, order kept, unknown id dropped
		e2 := newEnv(t, s, func(srv *api.Server) {
			srv.Search = &fakeSearch{hits: []memory.Hit{{ID: b, Score: .9, Snippet: "x"}, {ID: "mem_gone", Score: .8}, {ID: a, Score: .5, Snippet: "y"}}}
		})
		out = e2.ok(tok, "GET", "/v1/notes/search?q=anything", nil)
		res = list(out, "results")
		if str(out, "engine") != "meilisearch" || len(res) != 2 || str(res[0].(obj), "id") != b || str(res[1].(obj), "id") != a {
			t.Fatalf("meili: %v", out)
		}

		// the engine the searcher reports is passed on as is
		e4 := newEnv(t, s, func(srv *api.Server) {
			srv.Search = &fakeSearch{engine: "basic", hits: []memory.Hit{{ID: a, Score: .5, Snippet: "y"}}}
		})
		out = e4.ok(tok, "GET", "/v1/notes/search?q=anything", nil)
		if str(out, "engine") != "basic" || len(list(out, "results")) != 1 {
			t.Fatalf("searcher basic: %v", out)
		}

		// a retired note is dropped too
		e2.ok(tok, "POST", "/v1/notes/"+b+"/retire", nil)
		if n := len(list(e2.ok(tok, "GET", "/v1/notes/search?q=anything", nil), "results")); n != 1 {
			t.Fatalf("retired kept: %d", n)
		}

		// failing searchers fall back to basic
		for _, err := range []error{errors.New("boom"), memory.ErrNotReady} {
			e3 := newEnv(t, s, func(srv *api.Server) { srv.Search = &fakeSearch{err: err} })
			out = e3.ok(tok, "GET", "/v1/notes/search?q=rollback", nil)
			if str(out, "engine") != "basic" || len(list(out, "results")) != 1 {
				t.Fatalf("fallback %v: %v", err, out)
			}
		}
	})
}

func TestNotesSearchParamsPassedOn(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		fs := &fakeSearch{}
		e := newEnv(t, s, func(srv *api.Server) { srv.Search = fs })
		tok := e.register("alice")
		for _, c := range []struct {
			query   string
			limit   int
			lexOnly bool
		}{
			{"q=x", 5, false},
			{"q=x&limit=1000", 20, false},
			{"q=x&limit=7&lex=true", 7, true},
			{"q=x&lex=false", 5, false},
		} {
			e.ok(tok, "GET", "/v1/notes/search?"+c.query, nil)
			if fs.limit != c.limit || fs.lexOnly != c.lexOnly {
				t.Fatalf("%s: searcher got limit=%d lexOnly=%v, want %d %v", c.query, fs.limit, fs.lexOnly, c.limit, c.lexOnly)
			}
		}
	})
}

func TestNotesNeverLogged(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		var buf bytes.Buffer
		fs := &fakeSearch{}
		e := newEnv(t, s, func(srv *api.Server) {
			srv.Log = slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
			srv.Search = fs
		})
		tok := e.register("alice")
		const title, body, q = "TITLEMARK", "BODYMARK", "QUERYMARK"
		id := str(e.ok(tok, "POST", "/v1/notes", obj{"title": title, "body": body}), "note", "id")
		e.ok(tok, "PATCH", "/v1/notes/"+id, obj{"title": title + "2", "body": body + "2"})
		e.ok(tok, "GET", "/v1/notes?tag=x", nil)
		e.ok(tok, "GET", "/v1/notes/"+id, nil)
		e.ok(tok, "GET", "/v1/notes/search?q="+q, nil) // answered
		fs.err = errors.New("boom")                    // generic error: Warn
		e.ok(tok, "GET", "/v1/notes/search?q="+q, nil)
		fs.err = memory.ErrNotReady // Debug
		e.ok(tok, "GET", "/v1/notes/search?q="+q, nil)
		e.ok(tok, "POST", "/v1/notes/"+id+"/retire", nil)

		logged := buf.String()
		if !strings.Contains(logged, "note search failed") || !strings.Contains(logged, "index not ready") {
			t.Fatalf("fallback not logged:\n%s", logged)
		}
		for _, secret := range []string{title, body, q} {
			if strings.Contains(logged, secret) {
				t.Fatalf("log contains %q:\n%s", secret, logged)
			}
		}
	})
}
