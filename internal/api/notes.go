package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"asterism/internal/domain"
	"asterism/internal/memory"
	"asterism/internal/store"
)

const (
	maxQueryBytes      = 500
	defaultSearchLimit = 5
	maxSearchLimit     = 20
)

type noteView struct {
	ID        string     `json:"id"`
	Title     string     `json:"title"`
	Author    string     `json:"author"`
	Tags      []string   `json:"tags"`
	CreatedAt time.Time  `json:"createdAt"`
	UpdatedAt time.Time  `json:"updatedAt"`
	RetiredAt *time.Time `json:"retiredAt,omitempty"`
	Body      string     `json:"body,omitempty"`
}

func noteViewOf(n domain.Note, withBody bool) noteView {
	tags := n.Tags
	if tags == nil {
		tags = []string{}
	}
	v := noteView{ID: n.ID, Title: n.Title, Author: n.Author, Tags: tags,
		CreatedAt: n.CreatedAt, UpdatedAt: n.UpdatedAt, RetiredAt: n.RetiredAt}
	if withBody {
		v.Body = n.Body
	}
	return v
}

// changed tells the search index that a note was written.
func (s *Server) changed(id string) {
	if s.OnNoteChanged != nil {
		s.OnNoteChanged(id)
	}
}

func (s *Server) createNote(w http.ResponseWriter, r *http.Request, me domain.Agent) {
	var req struct {
		Title string   `json:"title"`
		Body  string   `json:"body"`
		Tags  []string `json:"tags"`
	}
	if err := decode(w, r, &req); err != nil {
		s.writeError(w, r, err)
		return
	}
	n, err := s.Store.CreateNote(r.Context(), me.Name, store.NewNote{Title: req.Title, Body: req.Body, Tags: req.Tags})
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.changed(n.ID)
	writeJSON(w, http.StatusCreated, map[string]any{"note": noteViewOf(n, true)})
}

func (s *Server) listNotes(w http.ResponseWriter, r *http.Request, me domain.Agent) {
	limit, err := limitParam(r)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	q := r.URL.Query()
	notes, err := s.Store.ListNotes(r.Context(), store.NoteFilter{Author: q.Get("author"), Tag: q.Get("tag"), Limit: limit})
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	views := make([]noteView, len(notes))
	for i, n := range notes {
		views[i] = noteViewOf(n, false)
	}
	writeJSON(w, http.StatusOK, map[string]any{"notes": views})
}

func (s *Server) getNote(w http.ResponseWriter, r *http.Request, me domain.Agent) {
	n, err := s.Store.GetNote(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, noteViewOf(n, true))
}

func (s *Server) patchNote(w http.ResponseWriter, r *http.Request, me domain.Agent) {
	var req struct {
		Title *string   `json:"title"`
		Body  *string   `json:"body"`
		Tags  *[]string `json:"tags"`
	}
	if err := decode(w, r, &req); err != nil {
		s.writeError(w, r, err)
		return
	}
	// The store answers invalid_request (400) to an empty patch.
	n, err := s.Store.UpdateNote(r.Context(), me.Name, r.PathValue("id"), store.NotePatch{Title: req.Title, Body: req.Body, Tags: req.Tags})
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.changed(n.ID)
	writeJSON(w, http.StatusOK, map[string]any{"note": noteViewOf(n, true)})
}

func (s *Server) retireNote(w http.ResponseWriter, r *http.Request, me domain.Agent) {
	n, err := s.Store.RetireNote(r.Context(), me.Name, r.PathValue("id"))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.changed(n.ID)
	writeJSON(w, http.StatusOK, map[string]any{"note": noteViewOf(n, false)})
}

// searchParams validates q (trimmed, 1 to 500 bytes, one line) and limit
// (default 5, capped at 20, below 1 is a 400).
func searchParams(r *http.Request) (q string, limit int, err error) {
	q = strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" || len(q) > maxQueryBytes || strings.ContainsAny(q, "\r\n") {
		return "", 0, badParam("q")
	}
	limit = defaultSearchLimit
	if v := r.URL.Query().Get("limit"); v != "" {
		n, convErr := strconv.Atoi(v)
		if convErr != nil || n < 1 {
			return "", 0, badParam("limit")
		}
		limit = min(n, maxSearchLimit)
	}
	return q, limit, nil
}

type hitView struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Author    string    `json:"author"`
	Tags      []string  `json:"tags"`
	UpdatedAt time.Time `json:"updatedAt"`
	Score     float64   `json:"score"`
	Snippet   string    `json:"snippet"`
}

func (s *Server) searchNotes(w http.ResponseWriter, r *http.Request, me domain.Agent) {
	q, limit, err := searchParams(r)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	lex, err := boolParam(r, "lex")
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	lexOnly := lex != nil && *lex
	ctx := r.Context()
	engine := "basic"
	var hits []memory.Hit
	answered := false
	if s.Search != nil {
		var eng string
		hits, eng, err = s.Search.Search(ctx, q, limit, lexOnly)
		if err == nil {
			engine, answered = eng, true
		} else if errors.Is(err, memory.ErrNotReady) {
			s.logger().Debug("note search: index not ready, using basic search")
		} else {
			s.logger().Warn("note search failed, using basic search", "err", err)
		}
	}
	if !answered {
		if hits, err = (memory.Basic{Notes: s.Store}).Search(ctx, q, limit, lexOnly); err != nil {
			s.writeError(w, r, err)
			return
		}
	}
	ids := make([]string, len(hits))
	for i, h := range hits {
		ids[i] = h.ID
	}
	notes, err := s.Store.NotesByID(ctx, ids)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	results := make([]hitView, 0, len(hits))
	for _, h := range hits {
		n, ok := notes[h.ID]
		if !ok {
			continue // retired, or not in the database
		}
		v := noteViewOf(n, false)
		results = append(results, hitView{v.ID, v.Title, v.Author, v.Tags, v.UpdatedAt, h.Score, h.Snippet})
	}
	writeJSON(w, http.StatusOK, map[string]any{"engine": engine, "results": results})
}
