package api

import (
	"net/http"
	"strconv"
	"time"

	"asterism/internal/domain"
)

func (s *Server) events(w http.ResponseWriter, r *http.Request, me domain.Agent) {
	limit, err := limitParam(r)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	var since int64
	if v := r.URL.Query().Get("since"); v != "" {
		if since, err = strconv.ParseInt(v, 10, 64); err != nil || since < 0 {
			s.writeError(w, r, badParam("since"))
			return
		}
	}
	evs, more, err := s.Store.Events(r.Context(), me.Name, since, limit)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	cursor := since
	views := make([]eventView, len(evs))
	for i, e := range evs {
		views[i] = eventViewOf(e)
		cursor = e.ID
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": views, "cursor": cursor, "more": more})
}

func (s *Server) metrics(w http.ResponseWriter, r *http.Request, _ domain.Agent) {
	var since *time.Time
	if v := r.URL.Query().Get("since"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			s.writeError(w, r, badParam("since"))
			return
		}
		t = t.UTC()
		since = &t
	}
	m, err := s.Store.Metrics(r.Context(), since)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Since              *time.Time       `json:"since,omitempty"`
		Tasks              map[string]int64 `json:"tasks"`
		Accepted           int64            `json:"accepted"`
		AvgSecondsToAccept *float64         `json:"avgSecondsToAccept"`
	}{m.Since, tasksByName(m.Tasks), m.Accepted, m.AvgSecondsToAccept})
}

func tasksByName(in map[domain.State]int64) map[string]int64 {
	out := make(map[string]int64, len(in))
	for k, v := range in {
		out[string(k)] = v
	}
	return out
}
