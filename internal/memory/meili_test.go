package memory

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"asterism/internal/domain"
)

const testKey = "test-key-0123456789"

type recorded struct {
	Method, URI, Auth string
	Body              []byte
}

// fakeMeili is an httptest server that records every request, then lets h answer.
type fakeMeili struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []recorded
}

func newFakeMeili(t *testing.T, h func(w http.ResponseWriter, r *http.Request, body []byte)) *fakeMeili {
	t.Helper()
	f := &fakeMeili{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.reqs = append(f.reqs, recorded{r.Method, r.URL.RequestURI(), r.Header.Get("Authorization"), body})
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		h(w, r, body)
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeMeili) all() []recorded {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]recorded(nil), f.reqs...)
}

// find returns the requests with this method whose URI starts with prefix.
func (f *fakeMeili) find(method, prefix string) []recorded {
	var out []recorded
	for _, r := range f.all() {
		if r.Method == method && strings.HasPrefix(r.URI, prefix) {
			out = append(out, r)
		}
	}
	return out
}

func (f *fakeMeili) meili(notes Notes, log *slog.Logger) *Meili {
	m := NewMeili(f.URL+"/", testKey, notes, log)
	m.minBackoff, m.maxBackoff, m.poll = time.Millisecond, 5*time.Millisecond, time.Millisecond
	return m
}

func memID(c byte) string { return "mem_" + strings.Repeat(string(c), 24) }

func decode(t *testing.T, b []byte, v any) {
	t.Helper()
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatalf("bad JSON %q: %v", b, err)
	}
}

func checkAuth(t *testing.T, f *fakeMeili) {
	t.Helper()
	if len(f.all()) == 0 {
		t.Fatal("no requests recorded")
	}
	for _, r := range f.all() {
		if r.Auth != "Bearer "+testKey {
			t.Errorf("%s %s: Authorization = %q", r.Method, r.URI, r.Auth)
		}
	}
}

func searchHandler(status int, reply string) func(http.ResponseWriter, *http.Request, []byte) {
	return func(w http.ResponseWriter, r *http.Request, _ []byte) {
		w.WriteHeader(status)
		io.WriteString(w, reply)
	}
}

func readyMeili(f *fakeMeili, log *slog.Logger) *Meili {
	m := f.meili(newFakeNotes(), log)
	m.ready.Store(true)
	return m
}

func TestSearchHybridRequest(t *testing.T) {
	a, b := memID('a'), memID('b')
	f := newFakeMeili(t, searchHandler(200, fmt.Sprintf(`{"hits":[
		{"id":%q,"_rankingScore":0.83,"_formatted":{"body":"  …trecho um  "}},
		{"id":%q,"_rankingScore":1.7,"_formatted":{"body":"dois"}}]}`, a, b)))
	m := readyMeili(f, nil)
	hits, _, err := m.Search(context.Background(), `"deploy" -rollback`, 7, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 2 || hits[0] != (Hit{ID: a, Score: 0.83, Snippet: "…trecho um"}) || hits[1].Score != 1 {
		t.Fatalf("hits = %+v", hits)
	}
	reqs := f.all()
	if len(reqs) != 1 || reqs[0].Method != "POST" || reqs[0].URI != "/indexes/notes/search" {
		t.Fatalf("requests = %+v", reqs)
	}
	var body map[string]any
	decode(t, reqs[0].Body, &body)
	hy, _ := body["hybrid"].(map[string]any)
	if body["q"] != `"deploy" -rollback` || body["limit"] != float64(7) || body["showRankingScore"] != true ||
		body["cropLength"] != float64(50) || fmt.Sprint(body["attributesToCrop"]) != "[body]" ||
		fmt.Sprint(body["attributesToRetrieve"]) != "[id]" ||
		hy["embedder"] != "notes" || hy["semanticRatio"] != 0.5 {
		t.Fatalf("request body = %s", reqs[0].Body)
	}
	checkAuth(t, f)
}

func TestSearchLexOnlyHasNoHybrid(t *testing.T) {
	f := newFakeMeili(t, searchHandler(200, `{"hits":[]}`))
	hits, _, err := readyMeili(f, nil).Search(context.Background(), "deploy", 5, true)
	if err != nil || len(hits) != 0 {
		t.Fatalf("hits=%v err=%v", hits, err)
	}
	var body map[string]any
	decode(t, f.all()[0].Body, &body)
	if _, ok := body["hybrid"]; ok {
		t.Fatalf("lexOnly sent hybrid: %s", f.all()[0].Body)
	}
}

func TestSearchRetriesWithoutHybrid(t *testing.T) {
	a := memID('a')
	f := newFakeMeili(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		if bytes.Contains(body, []byte(`"hybrid"`)) {
			w.WriteHeader(400)
			io.WriteString(w, `{"message":"embedder not found","code":"invalid_search_embedder"}`)
			return
		}
		io.WriteString(w, fmt.Sprintf(`{"hits":[{"id":%q,"_rankingScore":0.5,"_formatted":{"body":"x"}}]}`, a))
	})
	var logs bytes.Buffer
	m := readyMeili(f, slog.New(slog.NewTextHandler(&logs, nil)))
	for range 2 {
		hits, _, err := m.Search(context.Background(), "secretquery", 5, false)
		if err != nil || len(hits) != 1 || hits[0].ID != a {
			t.Fatalf("hits=%v err=%v", hits, err)
		}
	}
	reqs := f.all()
	if len(reqs) != 4 || bytes.Contains(reqs[1].Body, []byte(`"hybrid"`)) || !bytes.Contains(reqs[2].Body, []byte(`"hybrid"`)) {
		t.Fatalf("expected hybrid then keyword, twice: %+v", reqs)
	}
	if n := strings.Count(logs.String(), "semantic search unavailable"); n != 1 {
		t.Fatalf("warned %d times, want 1:\n%s", n, logs.String())
	}
	if strings.Contains(logs.String(), "secretquery") || strings.Contains(logs.String(), f.URL) {
		t.Fatalf("log leaks query or URL:\n%s", logs.String())
	}
}

func TestSearchRearmsWarning(t *testing.T) {
	var fail bool
	var mu sync.Mutex
	f := newFakeMeili(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		mu.Lock()
		defer mu.Unlock()
		if fail && bytes.Contains(body, []byte(`"hybrid"`)) {
			w.WriteHeader(400)
			io.WriteString(w, `{"code":"invalid_search_embedder"}`)
			return
		}
		io.WriteString(w, `{"hits":[]}`)
	})
	var logs bytes.Buffer
	m := readyMeili(f, slog.New(slog.NewTextHandler(&logs, nil)))
	for _, failing := range []bool{true, true, false, true} {
		mu.Lock()
		fail = failing
		mu.Unlock()
		if _, _, err := m.Search(context.Background(), "query", 5, false); err != nil {
			t.Fatal(err)
		}
	}
	if n := strings.Count(logs.String(), "semantic search unavailable"); n != 2 {
		t.Fatalf("warned %d times, want 2:\n%s", n, logs.String())
	}
}

func TestSearchDropsBadIDsAndCutsSnippet(t *testing.T) {
	good := memID('c')
	long := strings.Repeat("ç", 500) // 1000 bytes
	reply, _ := json.Marshal(map[string]any{"hits": []map[string]any{
		{"id": "mem_short", "_rankingScore": 0.9, "_formatted": map[string]string{"body": "x"}},
		{"id": strings.ToUpper(good), "_rankingScore": 0.9, "_formatted": map[string]string{"body": "x"}},
		{"id": "other_" + good[4:], "_rankingScore": 0.9, "_formatted": map[string]string{"body": "x"}},
		{"id": good, "_rankingScore": -0.2, "_formatted": map[string]string{"body": long}},
	}})
	f := newFakeMeili(t, searchHandler(200, string(reply)))
	hits, _, err := readyMeili(f, nil).Search(context.Background(), "q1", 5, true)
	if err != nil || len(hits) != 1 || hits[0].ID != good {
		t.Fatalf("hits=%v err=%v", hits, err)
	}
	if len(hits[0].Snippet) > 400 || !utf8.ValidString(hits[0].Snippet) || hits[0].Score != 0 {
		t.Fatalf("snippet %d bytes, valid=%v, score %v", len(hits[0].Snippet), utf8.ValidString(hits[0].Snippet), hits[0].Score)
	}
}

func TestSearchNotReady(t *testing.T) {
	f := newFakeMeili(t, searchHandler(200, `{"hits":[]}`))
	m := f.meili(newFakeNotes(), nil)
	if _, _, err := m.Search(context.Background(), "query", 5, false); !errors.Is(err, ErrNotReady) {
		t.Fatalf("err = %v, want ErrNotReady", err)
	}
	if n := len(f.all()); n != 0 {
		t.Fatalf("%d requests while not ready", n)
	}
}

func TestSearchErrorDoesNotEchoQuery(t *testing.T) {
	const q = "zq-secret-needle"
	f := newFakeMeili(t, searchHandler(400, `{"message":"Invalid syntax near `+q+` for key `+testKey+`","code":"invalid_search_q","type":"invalid_request"}`))
	m := readyMeili(f, nil)
	for _, lex := range []bool{false, true} {
		_, _, err := m.Search(context.Background(), q, 5, lex)
		if err == nil {
			t.Fatal("want an error")
		}
		for _, secret := range []string{q, testKey, f.URL, strings.TrimPrefix(f.URL, "http://")} {
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("error %q contains %q", err, secret)
			}
		}
		if want := "meilisearch POST /indexes/notes/search: status 400 (invalid_search_q)"; err.Error() != want {
			t.Fatalf("error = %q, want %q", err, want)
		}
	}
	checkAuth(t, f)
}

func TestNetworkErrorDoesNotLeakURL(t *testing.T) {
	f := newFakeMeili(t, searchHandler(200, `{}`))
	m := readyMeili(f, nil)
	f.Close()
	_, _, err := m.Search(context.Background(), "zq-secret-needle", 5, false)
	if err == nil {
		t.Fatal("want an error")
	}
	for _, secret := range []string{"zq-secret-needle", testKey, strings.TrimPrefix(f.URL, "http://"), "127.0.0.1"} {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("error %q contains %q", err, secret)
		}
	}
}

// syncServer answers like a Meilisearch whose index holds `indexed`.
type syncServer struct {
	mu           sync.Mutex
	uid          int64
	indexed      string // JSON array for the documents listing
	indexMissing bool
	failTasks    bool
	badEmbedder  bool // answer 400 to the embedder settings
	healthFails  int
}

func (s *syncServer) handle(w http.ResponseWriter, r *http.Request, body []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case r.Method == "GET" && r.URL.Path == "/health":
		if s.healthFails > 0 {
			s.healthFails--
			w.WriteHeader(503)
			io.WriteString(w, `{"message":"unavailable"}`)
			return
		}
		io.WriteString(w, `{"status":"available"}`)
	case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/documents"):
		if s.indexMissing {
			w.WriteHeader(404)
			io.WriteString(w, `{"message":"Index `+"`notes`"+` not found.","code":"index_not_found"}`)
			return
		}
		indexed := cmp.Or(s.indexed, "[]")
		var rows []json.RawMessage
		_ = json.Unmarshal([]byte(indexed), &rows)
		fmt.Fprintf(w, `{"results":%s,"total":%d}`, indexed, len(rows))
	case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/tasks/"):
		if s.failTasks {
			io.WriteString(w, `{"status":"failed","error":{"message":"my title","code":"internal"}}`)
			return
		}
		io.WriteString(w, `{"status":"succeeded"}`)
	case s.badEmbedder && r.Method == "PATCH" && bytes.Contains(body, []byte(`"embedders"`)):
		w.WriteHeader(400)
		io.WriteString(w, `{"message":"my title","code":"invalid_settings_embedders"}`)
	default:
		s.uid++
		w.WriteHeader(202)
		fmt.Fprintf(w, `{"taskUid":%d}`, s.uid)
	}
}

func syncNotes() *fakeNotes {
	return newFakeNotes(
		domain.Note{ID: "A", Title: "ta", Body: "ba", Tags: []string{"x"}, UpdatedAt: time.UnixMilli(1000)},
		domain.Note{ID: "B", Title: "tb", Body: "bb", UpdatedAt: time.UnixMilli(2000)},
		domain.Note{ID: "C", Title: "tc", Body: "bc", UpdatedAt: time.UnixMilli(3000)},
	)
}

func TestSyncReconciles(t *testing.T) {
	s := &syncServer{indexed: `[{"id":"A","updatedAt":1000},{"id":"B","updatedAt":1},{"id":"X","updatedAt":5}]`}
	f := newFakeMeili(t, s.handle)
	m := f.meili(syncNotes(), nil)
	if err := m.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !m.ready.Load() {
		t.Fatal("not ready after Sync")
	}
	checkAuth(t, f)

	posts := f.find("POST", "/indexes/notes/documents?primaryKey=id")
	if len(posts) != 1 {
		t.Fatalf("%d document posts, want 1", len(posts))
	}
	var docs []document
	decode(t, posts[0].Body, &docs)
	if len(docs) != 2 || docs[0].ID != "B" || docs[1].ID != "C" || docs[0].UpdatedAt != 2000 || docs[1].Body != "bc" || docs[1].Tags == nil {
		t.Fatalf("documents sent = %+v", docs)
	}
	dels := f.find("POST", "/indexes/notes/documents/delete-batch")
	var ids []string
	if len(dels) != 1 {
		t.Fatalf("%d delete-batch calls, want 1", len(dels))
	}
	decode(t, dels[0].Body, &ids)
	if len(ids) != 1 || ids[0] != "X" {
		t.Fatalf("delete-batch = %v", ids)
	}

	// Settings task 1, documents 2, delete-batch 3 (the last), embedder 4 (not awaited).
	reqs := f.all()
	waited, embedderAt := -1, -1
	for i, r := range reqs {
		if r.Method == "GET" && r.URI == "/tasks/3" {
			waited = i
		}
		if r.Method == "GET" && r.URI == "/tasks/4" {
			t.Error("the embedder task was awaited")
		}
		if r.Method == "PATCH" {
			embedderAt = i
		}
	}
	if waited < 0 || embedderAt < waited {
		t.Fatalf("last task awaited at %d, embedder patched at %d", waited, embedderAt)
	}
	var settings struct {
		Embedders map[string]struct {
			Source, Model, Revision string
		} `json:"embedders"`
	}
	decode(t, reqs[embedderAt].Body, &settings)
	e := settings.Embedders["notes"]
	if e.Source != "huggingFace" || e.Model != EmbedModel || e.Revision != EmbedRevision {
		t.Fatalf("embedder settings = %s", reqs[embedderAt].Body)
	}
}

func TestSyncIndexNotFoundIsEmpty(t *testing.T) {
	s := &syncServer{indexMissing: true}
	f := newFakeMeili(t, s.handle)
	if err := f.meili(syncNotes(), nil).Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	var docs []document
	decode(t, f.find("POST", "/indexes/notes/documents?primaryKey=id")[0].Body, &docs)
	if len(docs) != 3 || len(f.find("POST", "/indexes/notes/documents/delete-batch")) != 0 {
		t.Fatalf("docs = %+v", docs)
	}
}

func TestSyncFailedTask(t *testing.T) {
	s := &syncServer{failTasks: true}
	f := newFakeMeili(t, s.handle)
	m := f.meili(syncNotes(), nil)
	err := m.Sync(context.Background())
	if err == nil || m.ready.Load() {
		t.Fatalf("err=%v ready=%v, want an error and not ready", err, m.ready.Load())
	}
	if strings.Contains(err.Error(), "my title") || !strings.Contains(err.Error(), "internal") {
		t.Fatalf("error = %q", err)
	}
}

func TestSyncEmbedderRejectedIsNotAFailure(t *testing.T) {
	s := &syncServer{badEmbedder: true}
	f := newFakeMeili(t, s.handle)
	var logs bytes.Buffer
	m := f.meili(syncNotes(), slog.New(slog.NewTextHandler(&logs, nil)))
	if err := m.Sync(context.Background()); err != nil {
		t.Fatalf("Sync = %v, want nil", err)
	}
	if !m.ready.Load() {
		t.Fatal("not ready")
	}
	if n := strings.Count(logs.String(), "embedder not configured"); n != 1 {
		t.Fatalf("warned %d times:\n%s", n, logs.String())
	}
	if strings.Contains(logs.String(), "my title") || strings.Contains(logs.String(), f.URL) {
		t.Fatalf("log leaks content or URL:\n%s", logs.String())
	}
}

func TestRunWithRejectedEmbedderStillAppliesChanges(t *testing.T) {
	s := &syncServer{badEmbedder: true}
	f := newFakeMeili(t, s.handle)
	notes := newFakeNotes()
	m := f.meili(notes, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go m.Run(ctx)
	waitFor(t, func() bool { return m.ready.Load() })
	id := memID('g')
	notes.notes[id] = domain.Note{ID: id, Title: "t", Body: "b", UpdatedAt: time.UnixMilli(7)}
	m.Changed(id)
	waitFor(t, func() bool { return len(f.find("POST", "/indexes/notes/documents?primaryKey=id")) == 1 })
	time.Sleep(20 * time.Millisecond) // a wrong resync would have repeated /health by now (backoff is 1 ms)
	if n := len(f.find("GET", "/health")); n != 1 {
		t.Fatalf("%d health calls: the index was reconciled again", n)
	}
}

func TestSyncOne(t *testing.T) {
	s := &syncServer{}
	f := newFakeMeili(t, s.handle)
	id := memID('d')
	notes := newFakeNotes(domain.Note{ID: id, Title: "t", Body: "b", UpdatedAt: time.UnixMilli(42)})
	m := f.meili(notes, nil)
	ctx := context.Background()

	if err := m.syncOne(ctx, id); err != nil {
		t.Fatal(err)
	}
	post := f.find("POST", "/indexes/notes/documents?primaryKey=id")
	var docs []map[string]any
	decode(t, post[0].Body, &docs)
	if len(post) != 1 || len(docs) != 1 || docs[0]["id"] != id || docs[0]["title"] != "t" || docs[0]["body"] != "b" ||
		docs[0]["updatedAt"] != float64(42) || fmt.Sprint(docs[0]["tags"]) != "[]" {
		t.Fatalf("post = %s", post[0].Body)
	}

	delete(notes.notes, id) // retired
	if err := m.syncOne(ctx, id); err != nil {
		t.Fatal(err)
	}
	if got := f.find("DELETE", "/indexes/notes/documents/"+id); len(got) != 1 {
		t.Fatalf("DELETE calls = %d", len(got))
	}
	checkAuth(t, f)
}

type brokenNotes struct{ *fakeNotes }

func (brokenNotes) GetNote(context.Context, string) (domain.Note, error) {
	return domain.Note{}, errors.New("disk on fire")
}

func TestSyncOneStoreErrorIsNotADelete(t *testing.T) {
	f := newFakeMeili(t, (&syncServer{}).handle)
	m := f.meili(brokenNotes{newFakeNotes()}, nil)
	if err := m.syncOne(context.Background(), memID('d')); err == nil {
		t.Fatal("want an error")
	}
	if n := len(f.all()); n != 0 {
		t.Fatalf("%d requests after a store error", n)
	}
}

func TestRunRetriesThenReadyAndAppliesChanges(t *testing.T) {
	s := &syncServer{healthFails: 2}
	f := newFakeMeili(t, s.handle)
	id := memID('e')
	m := f.meili(newFakeNotes(), nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { m.Run(ctx); close(done) }()

	waitFor(t, func() bool { return m.ready.Load() })
	if n := len(f.find("GET", "/health")); n != 3 {
		t.Fatalf("%d health calls, want 3", n)
	}
	m.Changed(id) // unknown to the notes: must be deleted from the index
	waitFor(t, func() bool { return len(f.find("DELETE", "/indexes/notes/documents/"+id)) == 1 })
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not stop with its context")
	}
}

func TestRunResyncsWhenDirty(t *testing.T) {
	s := &syncServer{}
	f := newFakeMeili(t, s.handle)
	m := f.meili(newFakeNotes(), nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go m.Run(ctx)
	waitFor(t, func() bool { return m.ready.Load() })
	before := len(f.find("GET", "/health"))
	m.dirty.Store(true)
	m.Changed(memID('f')) // wakes the worker, which sees dirty and reconciles
	waitFor(t, func() bool { return len(f.find("GET", "/health")) > before })
	if n := len(f.find("DELETE", "/indexes/notes/documents/")); n != 0 {
		t.Fatalf("%d single deletes; the full sync should have covered the id", n)
	}
}

func TestChangedFullQueueMarksDirty(t *testing.T) {
	m := NewMeili("http://localhost:1", "k", newFakeNotes(), nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range cap(m.changed) {
			m.Changed(fmt.Sprint(i))
		}
		if m.dirty.Load() {
			t.Error("dirty before the queue is full")
		}
		m.Changed("overflow")
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Changed blocked")
	}
	if !m.dirty.Load() || len(m.changed) != cap(m.changed) {
		t.Fatalf("dirty=%v queued=%d", m.dirty.Load(), len(m.changed))
	}
}

func TestNewMeiliDefaults(t *testing.T) {
	m := NewMeili("http://example.invalid:7700///", "k", nil, nil)
	if m.URL != "http://example.invalid:7700" || m.Index != DefaultIndex || cap(m.changed) != 256 ||
		m.minBackoff != time.Second || m.maxBackoff != time.Minute || m.poll != 500*time.Millisecond {
		t.Fatalf("defaults = %+v", m)
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for condition")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestSearchEmptyKeywordFallsBackToBasic(t *testing.T) {
	id := memID('a')
	notes := newFakeNotes(domain.Note{ID: id, Title: "Backup", Body: "rotina de backup diario", UpdatedAt: time.Now()})
	run := func(reply string, lex bool) ([]Hit, string) {
		f := newFakeMeili(t, searchHandler(200, reply))
		m := f.meili(notes, nil)
		m.ready.Store(true)
		hits, eng, err := m.Search(context.Background(), "backup", 5, lex)
		if err != nil {
			t.Fatal(err)
		}
		return hits, eng
	}
	if hits, eng := run(`{"hits":[]}`, true); eng != EngineBasic || len(hits) != 1 || hits[0].ID != id {
		t.Fatalf("lex empty: engine=%s hits=%+v", eng, hits)
	}
	other := memID('b')
	if hits, eng := run(fmt.Sprintf(`{"hits":[{"id":%q,"_rankingScore":0.5,"_formatted":{"body":"x"}}]}`, other), true); eng != EngineMeili || len(hits) != 1 || hits[0].ID != other {
		t.Fatalf("lex with hits: engine=%s hits=%+v", eng, hits)
	}
	if hits, eng := run(`{"hits":[]}`, false); eng != EngineMeili || len(hits) != 0 {
		t.Fatalf("hybrid empty: engine=%s hits=%+v", eng, hits)
	}
}
