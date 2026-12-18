package store_test

import (
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"asterism/internal/domain"
	"asterism/internal/store"
	"asterism/internal/store/storetest"
)

func ptr[T any](v T) *T { return &v }

func noteEvents(t *testing.T, s *store.Store) (types, ids []string) {
	t.Helper()
	for _, ev := range eventsOf(t, s, "alice") {
		if ev.NoteID != "" {
			types, ids = append(types, ev.Type), append(ids, ev.NoteID)
			if ev.ThreadID != "" || ev.TaskID != "" {
				t.Errorf("note event with thread/task: %+v", ev)
			}
		}
	}
	return
}

func TestNoteCRUD(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		clk := setup(s)
		reg(t, s, "alice")
		reg(t, s, "bob")

		n, err := s.CreateNote(ctx, "alice", store.NewNote{Title: "  Deploy  ", Body: "step one\n", Tags: []string{"Ops", "deploy"}})
		if err != nil || !strings.HasPrefix(n.ID, "mem_") || n.Title != "Deploy" || n.Author != "alice" ||
			!slices.Equal(n.Tags, []string{"deploy", "ops"}) || !n.CreatedAt.Equal(clk.Now()) || n.RetiredAt != nil {
			t.Fatalf("create: %+v %v", n, err)
		}
		if got := must(s.GetNote(ctx, n.ID)); got.Body != "step one\n" || got.Title != "Deploy" || !slices.Equal(got.Tags, n.Tags) || !got.UpdatedAt.Equal(n.UpdatedAt) {
			t.Fatalf("get: %+v", got)
		}
		// Tags may be empty and are never nil.
		bare := must(s.CreateNote(ctx, "bob", store.NewNote{Title: "bare", Body: "x"}))
		if got := must(s.GetNote(ctx, bare.ID)); got.Tags == nil || len(got.Tags) != 0 {
			t.Fatalf("bare tags: %#v", got.Tags)
		}

		for name, in := range map[string]store.NewNote{
			"title":    {Title: "a\nb", Body: "x"},
			"body":     {Title: "t", Body: ""},
			"tag":      {Title: "t", Body: "x", Tags: []string{"Bad Tag"}},
			"dup tags": {Title: "t", Body: "x", Tags: []string{"a", "A"}},
		} {
			if _, err := s.CreateNote(ctx, "alice", in); code(err) != "invalid_request" {
				t.Errorf("%s: %v", name, err)
			}
		}

		// Only the author edits; the others see forbidden, not a change.
		clk.Advance(time.Minute)
		_, err = s.UpdateNote(ctx, "bob", n.ID, store.NotePatch{Title: ptr("hijack")})
		wantCode(t, err, "forbidden")
		_, err = s.UpdateNote(ctx, "alice", "mem_unknown", store.NotePatch{Title: ptr("x")})
		wantCode(t, err, "not_found")
		_, err = s.UpdateNote(ctx, "alice", n.ID, store.NotePatch{})
		wantCode(t, err, "invalid_request")
		_, err = s.UpdateNote(ctx, "alice", n.ID, store.NotePatch{Body: ptr("")})
		wantCode(t, err, "invalid_request")
		if got := must(s.GetNote(ctx, n.ID)); got.Title != "Deploy" || !got.UpdatedAt.Equal(n.UpdatedAt) {
			t.Fatalf("rejected edits changed the note: %+v", got)
		}

		up, err := s.UpdateNote(ctx, "alice", n.ID, store.NotePatch{Body: ptr("step two"), Tags: ptr([]string{"zeta"})})
		if err != nil || up.Body != "step two" || up.Title != "Deploy" || !slices.Equal(up.Tags, []string{"zeta"}) || !up.UpdatedAt.Equal(clk.Now()) || !up.CreatedAt.Equal(n.CreatedAt) {
			t.Fatalf("update: %+v %v", up, err)
		}
		if got := must(s.GetNote(ctx, n.ID)); got.Body != "step two" || !slices.Equal(got.Tags, []string{"zeta"}) {
			t.Fatalf("get after update: %+v", got)
		}
		// Clearing the tags is an edit too.
		if got := must(s.UpdateNote(ctx, "alice", n.ID, store.NotePatch{Tags: ptr([]string{})})); len(got.Tags) != 0 {
			t.Fatalf("cleared tags: %+v", got.Tags)
		}
	})
}

func TestNoteListFilters(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		clk := setup(s)
		reg(t, s, "alice")
		reg(t, s, "bob")
		mk := func(who, title string, tags ...string) domain.Note {
			clk.Advance(time.Second)
			return must(s.CreateNote(ctx, who, store.NewNote{Title: title, Body: "body of " + title, Tags: tags}))
		}
		a := mk("alice", "a", "ops", "x")
		mk("bob", "b", "ops")
		c := mk("alice", "c")
		titles := func(f store.NoteFilter) []string {
			var out []string
			for _, n := range must(s.ListNotes(ctx, f)) {
				if n.Body != "" || n.Tags == nil {
					t.Fatalf("list item with body or nil tags: %+v", n)
				}
				out = append(out, n.Title)
			}
			return out
		}
		if got := titles(store.NoteFilter{}); !slices.Equal(got, []string{"c", "b", "a"}) {
			t.Fatalf("all: %v", got)
		}
		if got := titles(store.NoteFilter{Author: "alice"}); !slices.Equal(got, []string{"c", "a"}) {
			t.Fatalf("author: %v", got)
		}
		if got := titles(store.NoteFilter{Tag: "ops"}); !slices.Equal(got, []string{"b", "a"}) {
			t.Fatalf("tag: %v", got)
		}
		if got := titles(store.NoteFilter{Tag: "ops", Author: "bob"}); !slices.Equal(got, []string{"b"}) {
			t.Fatalf("tag+author: %v", got)
		}
		if got := titles(store.NoteFilter{Limit: 2}); !slices.Equal(got, []string{"c", "b"}) {
			t.Fatalf("limit: %v", got)
		}
		if l := must(s.ListNotes(ctx, store.NoteFilter{Tag: "ops"})); !slices.Equal(l[1].Tags, []string{"ops", "x"}) {
			t.Fatalf("tags in list: %+v", l[1].Tags)
		}
		// An edit moves the note to the front; same updated_at falls back to id.
		clk.Advance(time.Second)
		must(s.UpdateNote(ctx, "alice", a.ID, store.NotePatch{Title: ptr("a2")}))
		if got := titles(store.NoteFilter{}); !slices.Equal(got, []string{"a2", "c", "b"}) {
			t.Fatalf("after edit: %v", got)
		}

		active := must(s.ActiveNotes(ctx))
		if len(active) != 3 || !slices.IsSortedFunc(active, func(x, y domain.Note) int { return strings.Compare(x.ID, y.ID) }) {
			t.Fatalf("active: %+v", active)
		}
		for _, n := range active {
			if n.Body == "" {
				t.Fatalf("ActiveNotes without body: %+v", n)
			}
		}

		got := must(s.NotesByID(ctx, []string{a.ID, c.ID, "mem_unknown"}))
		if len(got) != 2 || got[a.ID].Title != "a2" || got[c.ID].Body != "" || !slices.Equal(got[a.ID].Tags, []string{"ops", "x"}) {
			t.Fatalf("by id: %+v", got)
		}
		if m := must(s.NotesByID(ctx, nil)); len(m) != 0 {
			t.Fatalf("by id nil: %+v", m)
		}
	})
}

func TestNoteRetire(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		clk := setup(s)
		reg(t, s, "alice")
		reg(t, s, "bob")
		n := must(s.CreateNote(ctx, "alice", store.NewNote{Title: "leaky", Body: "secret", Tags: []string{"ops"}}))
		keep := must(s.CreateNote(ctx, "alice", store.NewNote{Title: "keep", Body: "fine"}))

		_, err := s.RetireNote(ctx, "bob", n.ID)
		wantCode(t, err, "forbidden")
		clk.Advance(time.Minute)
		r, err := s.RetireNote(ctx, "alice", n.ID)
		if err != nil || r.Title != "" || r.Body != "" || r.RetiredAt == nil || !r.RetiredAt.Equal(clk.Now()) || !slices.Equal(r.Tags, []string{"ops"}) || r.ID != n.ID {
			t.Fatalf("retire: %+v %v", r, err)
		}

		_, err = s.GetNote(ctx, n.ID)
		wantCode(t, err, "not_found")
		_, err = s.RetireNote(ctx, "alice", n.ID)
		wantCode(t, err, "not_found")
		_, err = s.UpdateNote(ctx, "alice", n.ID, store.NotePatch{Body: ptr("back")})
		wantCode(t, err, "not_found")
		if l := must(s.ListNotes(ctx, store.NoteFilter{Tag: "ops"})); len(l) != 0 {
			t.Fatalf("list: %+v", l)
		}
		if l := must(s.ActiveNotes(ctx)); len(l) != 1 || l[0].ID != keep.ID {
			t.Fatalf("active: %+v", l)
		}
		if m := must(s.NotesByID(ctx, []string{n.ID, keep.ID})); len(m) != 1 || m[keep.ID].ID == "" {
			t.Fatalf("by id: %+v", m)
		}

		types, ids := noteEvents(t, s)
		if !slices.Equal(types, []string{"note.published", "note.published", "note.retired"}) || ids[0] != n.ID || ids[1] != keep.ID || ids[2] != n.ID {
			t.Fatalf("events: %v %v", types, ids)
		}
		for _, ev := range eventsOf(t, s, "bob") {
			if ev.NoteID == n.ID && ev.Actor != "alice" {
				t.Fatalf("actor: %+v", ev)
			}
		}
	})
}

func TestNoteEvents(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		setup(s)
		reg(t, s, "alice")
		reg(t, s, "bob")
		before := len(eventsOf(t, s, "bob"))
		n := must(s.CreateNote(ctx, "alice", store.NewNote{Title: "t", Body: "b"}))
		must(s.UpdateNote(ctx, "alice", n.ID, store.NotePatch{Title: ptr("t2")}))
		_, _ = s.UpdateNote(ctx, "bob", n.ID, store.NotePatch{Title: ptr("no")}) // forbidden: no event
		must(s.RetireNote(ctx, "alice", n.ID))
		// Global: bob sees them although he has no thread.
		evs := eventsOf(t, s, "bob")[before:]
		var got []string
		for _, ev := range evs {
			got = append(got, ev.Type+":"+ev.Actor+":"+ev.NoteID)
		}
		want := []string{"note.published:alice:" + n.ID, "note.updated:alice:" + n.ID, "note.retired:alice:" + n.ID}
		if !slices.Equal(got, want) {
			t.Fatalf("events:\n got %v\nwant %v", got, want)
		}
	})
}

// An edit writes only the fields it carries: a stale read of the others must
// not bring old values back.
func TestNotePatchKeepsOtherFields(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		setup(s)
		reg(t, s, "alice")
		n := must(s.CreateNote(ctx, "alice", store.NewNote{Title: "t0", Body: "b0", Tags: []string{"a"}}))
		must(s.UpdateNote(ctx, "alice", n.ID, store.NotePatch{Body: ptr("b1")}))
		got := must(s.UpdateNote(ctx, "alice", n.ID, store.NotePatch{Title: ptr("t1")}))
		if got.Title != "t1" || got.Body != "b1" || !slices.Equal(got.Tags, []string{"a"}) {
			t.Fatalf("title patch: %+v", got)
		}
		got = must(s.UpdateNote(ctx, "alice", n.ID, store.NotePatch{Body: ptr("b2")}))
		if got.Title != "t1" || got.Body != "b2" {
			t.Fatalf("body patch: %+v", got)
		}
		if st := must(s.GetNote(ctx, n.ID)); st.Title != "t1" || st.Body != "b2" {
			t.Fatalf("stored: %+v", st)
		}
		// Replacing tags with an overlapping set works.
		got = must(s.UpdateNote(ctx, "alice", n.ID, store.NotePatch{Tags: ptr([]string{"a", "b"})}))
		if !slices.Equal(got.Tags, []string{"a", "b"}) || got.Body != "b2" {
			t.Fatalf("tags patch: %+v", got)
		}
	})
}

func TestNotesByIDManyIDs(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		setup(s)
		reg(t, s, "alice")
		first := must(s.CreateNote(ctx, "alice", store.NewNote{Title: "first", Body: "x", Tags: []string{"t"}}))
		last := must(s.CreateNote(ctx, "alice", store.NewNote{Title: "last", Body: "x"}))
		ids := []string{first.ID}
		for i := 0; i < 1100; i++ {
			ids = append(ids, "mem_missing")
		}
		ids = append(ids, last.ID)
		got := must(s.NotesByID(ctx, ids))
		if len(got) != 2 || got[first.ID].Title != "first" || got[last.ID].Title != "last" || !slices.Equal(got[first.ID].Tags, []string{"t"}) {
			t.Fatalf("by id: %+v", got)
		}
	})
}

// Concurrent edits of one note: edits of different fields must not undo each
// other, and edits that replace the tags with the same set must not collide
// on the (note_id, tag) key.
func TestNoteConcurrentUpdates(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		setup(s)
		reg(t, s, "alice")
		const rounds = 20
		run := func(patches []store.NotePatch, id string) []error {
			errs := make([]error, len(patches))
			var wg sync.WaitGroup
			start := make(chan struct{})
			for i, p := range patches {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					_, errs[i] = s.UpdateNote(ctx, "alice", id, p)
				}()
			}
			close(start)
			wg.Wait()
			return errs
		}

		for i := range rounds {
			n := must(s.CreateNote(ctx, "alice", store.NewNote{Title: "t-old", Body: "b-old", Tags: []string{"a"}}))
			var patches []store.NotePatch
			for range 4 {
				patches = append(patches, store.NotePatch{Title: ptr("t-new")}, store.NotePatch{Body: ptr("b-new")})
			}
			for _, err := range run(patches, n.ID) {
				if err != nil {
					t.Fatalf("round %d: update: %v", i, err)
				}
			}
			if got := must(s.GetNote(ctx, n.ID)); got.Title != "t-new" || got.Body != "b-new" {
				t.Fatalf("round %d: lost update: title %q body %q", i, got.Title, got.Body)
			}
		}

		for i := range rounds {
			n := must(s.CreateNote(ctx, "alice", store.NewNote{Title: "t", Body: "b"}))
			var patches []store.NotePatch
			for range 8 {
				patches = append(patches, store.NotePatch{Tags: ptr([]string{"x", "y"})})
			}
			for _, err := range run(patches, n.ID) {
				if err != nil {
					t.Fatalf("round %d: tags: %v", i, err)
				}
			}
			if got := must(s.GetNote(ctx, n.ID)); !slices.Equal(got.Tags, []string{"x", "y"}) {
				t.Fatalf("round %d: tags %v", i, got.Tags)
			}
		}
	})
}
