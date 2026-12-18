package memory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"asterism/internal/domain"
)

const (
	EngineMeili   = "meilisearch"
	EngineBasic   = "basic"
	DefaultIndex  = "notes"
	embedderName  = "notes"
	EmbedModel    = "sentence-transformers/paraphrase-multilingual-MiniLM-L12-v2"
	EmbedRevision = "e8f8c211226b894fcb81acc59f3b34ba3efd5f42"
	semanticRatio = 0.5
	cropWords     = 50
	maxSnippet    = 400
	docBatch      = 100

	pageSize      = 1000
	syncTimeout   = 10 * time.Minute
	noteTimeout   = 30 * time.Second
	searchTimeout = 10 * time.Second
	taskTimeout   = 5 * time.Minute
	maxErrBody    = 4 << 10
	maxRespBody   = 16 << 20
)

var (
	// errIndexNotFound is a 404 with code index_not_found.
	errIndexNotFound = errors.New("index not found")
	hitID            = regexp.MustCompile(`^mem_[a-z2-7]{24}$`)
	errCode          = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
)

// Meili keeps a Meilisearch index of the active notes and searches it. The
// database stays the source of truth: the index can be dropped and rebuilt.
type Meili struct {
	URL, Key, Index string // Index "" = DefaultIndex
	Notes           Notes
	Log             *slog.Logger
	HTTP            *http.Client // nil = &http.Client{}; timeouts come from each call's ctx

	changed        chan string
	dirty          atomic.Bool
	ready          atomic.Bool
	semanticWarned atomic.Bool
	skipEmbedder   bool // tests only: leave the embedder (and its model download) alone
	minBackoff     time.Duration
	maxBackoff     time.Duration
	poll           time.Duration
}

// NewMeili returns a Meili for the server at url.
func NewMeili(url, key string, notes Notes, log *slog.Logger) *Meili {
	return &Meili{
		URL: strings.TrimRight(url, "/"), Key: key, Index: DefaultIndex, Notes: notes, Log: log,
		HTTP:       &http.Client{},
		changed:    make(chan string, 256),
		minBackoff: time.Second, maxBackoff: time.Minute, poll: 500 * time.Millisecond,
	}
}

// httpError is a non-2xx answer. It carries no message, body, query or key.
type httpError struct {
	method, path string
	status       int
	code         string
}

func (e *httpError) Error() string {
	return fmt.Sprintf("meilisearch %s %s: status %d (%s)", e.method, e.path, e.status, e.code)
}

// safeCode keeps only a snake_case error code, so nothing else the server
// sends can reach an error message.
func safeCode(s string) string {
	if errCode.MatchString(s) {
		return s
	}
	return "unknown"
}

func (m *Meili) log() *slog.Logger {
	if m.Log != nil {
		return m.Log
	}
	return slog.New(slog.DiscardHandler)
}

func (m *Meili) idx() string {
	i := m.Index
	if i == "" {
		i = DefaultIndex
	}
	return "/indexes/" + url.PathEscape(i)
}

// do sends one JSON request. in and out may be nil. Errors never include the
// body, the query string or the URL.
func (m *Meili) do(ctx context.Context, method, path string, in, out any) error {
	route := method + " " + strings.SplitN(path, "?", 2)[0]
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("meilisearch %s: encode request", route)
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, m.URL+path, body)
	if err != nil {
		return fmt.Errorf("meilisearch %s: invalid request", route)
	}
	if m.Key != "" {
		req.Header.Set("Authorization", "Bearer "+m.Key)
	}
	req.Header.Set("Content-Type", "application/json")
	client := m.HTTP
	if client == nil {
		client = &http.Client{}
	}
	resp, err := client.Do(req)
	if err != nil {
		// The transport error names the URL and address, so it is dropped.
		if ctx.Err() != nil {
			return fmt.Errorf("meilisearch %s: request failed: %w", route, ctx.Err())
		}
		return fmt.Errorf("meilisearch %s: request failed", route)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrBody))
		var e struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(raw, &e)
		he := &httpError{method: method, path: route[len(method)+1:], status: resp.StatusCode, code: safeCode(e.Code)}
		if he.status == http.StatusNotFound && he.code == "index_not_found" {
			return fmt.Errorf("%w: %w", errIndexNotFound, he)
		}
		return he
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxRespBody))
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxRespBody)).Decode(out); err != nil {
		return fmt.Errorf("meilisearch %s: invalid response", route)
	}
	return nil
}

type taskRef struct {
	TaskUID int64 `json:"taskUid"`
}

// document is what the index holds for a note.
type document struct {
	ID        string   `json:"id"`
	Title     string   `json:"title"`
	Tags      []string `json:"tags"`
	Body      string   `json:"body"`
	UpdatedAt int64    `json:"updatedAt"`
}

func newDocument(n domain.Note) document {
	tags := n.Tags
	if tags == nil {
		tags = []string{}
	}
	return document{ID: n.ID, Title: n.Title, Tags: tags, Body: n.Body, UpdatedAt: n.UpdatedAt.UnixMilli()}
}

func batches[T any](s []T, n int, f func([]T) error) error {
	for i := 0; i < len(s); i += n {
		if err := f(s[i:min(i+n, len(s))]); err != nil {
			return err
		}
	}
	return nil
}

// waitTask waits for a task to finish, for at most taskTimeout.
func (m *Meili) waitTask(ctx context.Context, uid int64) error {
	ctx, cancel := context.WithTimeout(ctx, taskTimeout)
	defer cancel()
	path := "/tasks/" + strconv.FormatInt(uid, 10)
	for {
		var t struct {
			Status string `json:"status"`
			Error  *struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if err := m.do(ctx, http.MethodGet, path, nil, &t); err != nil {
			return err
		}
		switch t.Status {
		case "succeeded":
			return nil
		case "failed", "canceled":
			code := "none"
			if t.Error != nil {
				code = safeCode(t.Error.Code)
			}
			return fmt.Errorf("meilisearch task %d: %s (%s)", uid, t.Status, code)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("meilisearch task %d: waiting: %w", uid, ctx.Err())
		case <-time.After(m.poll):
		}
	}
}

// indexed returns id -> updatedAt for every document in the index.
func (m *Meili) indexed(ctx context.Context) (map[string]int64, error) {
	out := map[string]int64{}
	for offset := 0; ; {
		var page struct {
			Results []struct {
				ID        string `json:"id"`
				UpdatedAt int64  `json:"updatedAt"`
			} `json:"results"`
			Total int `json:"total"`
		}
		path := fmt.Sprintf("%s/documents?fields=id,updatedAt&limit=%d&offset=%d", m.idx(), pageSize, offset)
		err := m.do(ctx, http.MethodGet, path, nil, &page)
		if errors.Is(err, errIndexNotFound) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		for _, r := range page.Results {
			out[r.ID] = r.UpdatedAt
		}
		offset += len(page.Results)
		if len(page.Results) == 0 || offset >= page.Total {
			return out, nil
		}
	}
}

// Sync brings the index in line with the active notes: it sends the notes that
// are new or changed, deletes the ones that are gone, waits for the last task,
// marks the index ready and then configures the embedder (without waiting;
// if Meilisearch rejects it, that is logged and Sync still succeeds).
func (m *Meili) Sync(ctx context.Context) error {
	if err := m.do(ctx, http.MethodGet, "/health", nil, nil); err != nil {
		return err
	}
	var last taskRef
	settings := map[string]any{"searchableAttributes": []string{"title", "tags", "body"}}
	if err := m.do(ctx, http.MethodPatch, m.idx()+"/settings", settings, &last); err != nil {
		return err
	}
	have, err := m.indexed(ctx)
	if err != nil {
		return err
	}
	notes, err := m.Notes.ActiveNotes(ctx)
	if err != nil {
		return fmt.Errorf("memory index: list notes: %w", err)
	}
	active := make(map[string]bool, len(notes))
	var docs []document
	for _, n := range notes {
		active[n.ID] = true
		if at, ok := have[n.ID]; !ok || at != n.UpdatedAt.UnixMilli() {
			docs = append(docs, newDocument(n))
		}
	}
	var stale []string
	for id := range have {
		if !active[id] {
			stale = append(stale, id)
		}
	}
	sort.Strings(stale)
	err = batches(docs, docBatch, func(b []document) error {
		return m.do(ctx, http.MethodPost, m.idx()+"/documents?primaryKey=id", b, &last)
	})
	if err != nil {
		return err
	}
	err = batches(stale, pageSize, func(b []string) error {
		return m.do(ctx, http.MethodPost, m.idx()+"/documents/delete-batch", b, &last)
	})
	if err != nil {
		return err
	}
	if err := m.waitTask(ctx, last.TaskUID); err != nil {
		return err
	}
	m.ready.Store(true)
	m.log().Info("memory index ready", "notes", len(notes))
	if m.skipEmbedder {
		return nil
	}
	embedder := map[string]any{"embedders": map[string]any{embedderName: map[string]any{
		"source": "huggingFace", "model": EmbedModel, "revision": EmbedRevision, "pooling": "useModel",
		"documentTemplate": "{{doc.title}}\n\n{{doc.body}}", "documentTemplateMaxBytes": 600,
	}}}
	// Keyword search works without the embedder, so a rejection is not a failed
	// sync. It is not retried until the next start.
	if err := m.do(ctx, http.MethodPatch, m.idx()+"/settings", embedder, nil); err != nil {
		m.log().Warn("memory embedder not configured, keyword only", "err", err)
	}
	return nil
}

// syncOne copies one note to the index, or deletes it when the note is gone or
// retired. It does not wait for the task.
func (m *Meili) syncOne(ctx context.Context, id string) error {
	n, err := m.Notes.GetNote(ctx, id)
	var de *domain.Error
	if errors.As(err, &de) && de.Code == domain.CodeNotFound {
		return m.do(ctx, http.MethodDelete, m.idx()+"/documents/"+url.PathEscape(id), nil, nil)
	}
	if err != nil {
		return fmt.Errorf("memory index: read note %s: %w", id, err)
	}
	return m.do(ctx, http.MethodPost, m.idx()+"/documents?primaryKey=id", []document{newDocument(n)}, nil)
}

// Changed tells the worker that a note was published, edited or retired. It
// never blocks; with a full queue it asks for a full reconciliation instead.
func (m *Meili) Changed(id string) {
	select {
	case m.changed <- id:
	default:
		m.dirty.Store(true)
	}
}

// Run reconciles the index (retrying with backoff), then applies Changed ids
// until ctx ends. A failed write or a full queue triggers a new reconciliation.
func (m *Meili) Run(ctx context.Context) {
	backoff := m.minBackoff
	synced := false
	for ctx.Err() == nil {
		if !synced || m.dirty.Load() {
			m.dirty.Store(false)
			sctx, cancel := context.WithTimeout(ctx, syncTimeout)
			err := m.Sync(sctx)
			cancel()
			if err != nil {
				m.dirty.Store(true)
				m.log().Warn("memory index sync failed", "err", err)
				select {
				case <-ctx.Done():
					return
				case <-time.After(backoff):
				}
				backoff = min(backoff*2, m.maxBackoff)
				continue
			}
			backoff, synced = m.minBackoff, true
		}
		select {
		case <-ctx.Done():
			return
		case id := <-m.changed:
			if m.dirty.Load() {
				continue // the reconciliation covers this id
			}
			nctx, cancel := context.WithTimeout(ctx, noteTimeout)
			err := m.syncOne(nctx, id)
			cancel()
			if err != nil {
				m.log().Warn("memory index update failed", "id", id, "err", err)
				m.dirty.Store(true)
			}
		}
	}
}

type searchRequest struct {
	Q                    string        `json:"q"`
	Limit                int           `json:"limit"`
	AttributesToRetrieve []string      `json:"attributesToRetrieve"`
	AttributesToCrop     []string      `json:"attributesToCrop"`
	CropLength           int           `json:"cropLength"`
	ShowRankingScore     bool          `json:"showRankingScore"`
	Hybrid               *searchHybrid `json:"hybrid,omitempty"`
}

type searchHybrid struct {
	Embedder      string  `json:"embedder"`
	SemanticRatio float64 `json:"semanticRatio"`
}

type searchResponse struct {
	Hits []struct {
		ID        string  `json:"id"`
		Score     float64 `json:"_rankingScore"`
		Formatted struct {
			Body string `json:"body"`
		} `json:"_formatted"`
	} `json:"hits"`
}

// Search queries the index: by keyword and meaning, or by keyword only when
// lexOnly is set or the embedder is not usable. It returns ErrNotReady until
// the first Sync has finished. The engine it returns is "meilisearch", or
// "basic" when the keyword search found nothing and Basic answered instead:
// Meilisearch's default matching drops the last words of a question first, so
// a natural-language question can come back empty.
func (m *Meili) Search(ctx context.Context, q string, limit int, lexOnly bool) ([]Hit, string, error) {
	if !m.ready.Load() {
		return nil, "", ErrNotReady
	}
	if strings.TrimSpace(q) == "" {
		return nil, EngineMeili, nil
	}
	ctx, cancel := context.WithTimeout(ctx, searchTimeout)
	defer cancel()
	req := searchRequest{
		Q: q, Limit: limit, AttributesToRetrieve: []string{"id"}, AttributesToCrop: []string{"body"},
		CropLength: cropWords, ShowRankingScore: true,
	}
	if !lexOnly {
		req.Hybrid = &searchHybrid{Embedder: embedderName, SemanticRatio: semanticRatio}
	}
	path := m.idx() + "/search"
	var resp searchResponse
	err := m.do(ctx, http.MethodPost, path, req, &resp)
	var he *httpError
	switch {
	case err == nil && req.Hybrid != nil:
		m.semanticWarned.Store(false)
	case err != nil && req.Hybrid != nil && errors.As(err, &he):
		if m.semanticWarned.CompareAndSwap(false, true) {
			m.log().Warn("memory semantic search unavailable, keyword only", "err", err)
		}
		req.Hybrid = nil
		resp = searchResponse{}
		err = m.do(ctx, http.MethodPost, path, req, &resp)
	}
	if err != nil {
		return nil, "", err
	}
	hits := make([]Hit, 0, len(resp.Hits))
	for _, h := range resp.Hits {
		if !hitID.MatchString(h.ID) {
			continue
		}
		hits = append(hits, Hit{ID: h.ID, Score: min(max(h.Score, 0), 1), Snippet: cut(strings.TrimSpace(h.Formatted.Body), maxSnippet)})
	}
	if len(hits) == 0 && req.Hybrid == nil {
		// Keyword-only and empty (asked for, or the embedder failed).
		basic, err := Basic{Notes: m.Notes}.Search(ctx, q, limit, true)
		if err != nil {
			return nil, "", err
		}
		return basic, EngineBasic, nil
	}
	return hits, EngineMeili, nil
}
