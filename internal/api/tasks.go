package api

import (
	"net/http"

	"asterism/internal/domain"
	"asterism/internal/store"
)

func (s *Server) listTasks(w http.ResponseWriter, r *http.Request, me domain.Agent) {
	limit, err := limitParam(r)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	actionable, err := boolParam(r, "actionable")
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	state := domain.State(r.URL.Query().Get("state"))
	if state != "" && !state.Valid() {
		s.writeError(w, r, badParam("state"))
		return
	}
	tasks, err := s.Store.ListTasks(r.Context(), me.Name, state, actionable != nil && *actionable, limit)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	views := make([]taskView, len(tasks))
	for i, t := range tasks {
		views[i] = taskViewOf(t)
	}
	writeJSON(w, http.StatusOK, map[string]any{"tasks": views})
}

func (s *Server) getTask(w http.ResponseWriter, r *http.Request, me domain.Agent) {
	t, err := s.Store.GetTask(r.Context(), me.Name, r.PathValue("id"))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, taskViewOf(t))
}

// accept takes an optional body: the assignee's mode and the alerts counted
// when accepting.
func (s *Server) accept(w http.ResponseWriter, r *http.Request, me domain.Agent) {
	var req struct {
		Mode   domain.Mode `json:"mode"`
		Alerts struct {
			High   int64 `json:"high"`
			Medium int64 `json:"medium"`
		} `json:"alerts"`
	}
	if err := decode(w, r, &req); err != nil {
		s.writeError(w, r, err)
		return
	}
	t, _, err := s.Store.TransitionWith(r.Context(), me.Name, r.PathValue("id"), domain.Accept,
		store.TransitionIn{Mode: req.Mode, AlertsHigh: req.Alerts.High, AlertsMedium: req.Alerts.Medium})
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	th, err := s.Store.ThreadByID(r.Context(), me.Name, t.ThreadID)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"task": taskViewOf(t), "thread": threadViewOf(th)})
}

// transition serves reject, fail, cancel, complete, request-input and
// provide-input. The optional body becomes a message of the thread (required
// for complete, request-input and provide-input); via says how it was released.
func (s *Server) transition(action domain.Action) authedHandler {
	return func(w http.ResponseWriter, r *http.Request, me domain.Agent) {
		var req struct {
			Body string     `json:"body"`
			Via  domain.Via `json:"via"`
		}
		if err := decode(w, r, &req); err != nil {
			s.writeError(w, r, err)
			return
		}
		t, msg, err := s.Store.TransitionWith(r.Context(), me.Name, r.PathValue("id"), action,
			store.TransitionIn{Body: req.Body, Via: req.Via})
		if err != nil {
			s.writeError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, struct {
			Task    taskView     `json:"task"`
			Message *messageView `json:"message,omitempty"`
		}{taskViewOf(t), messageViewPtr(msg)})
	}
}

func (s *Server) setMode(w http.ResponseWriter, r *http.Request, me domain.Agent) {
	var req struct {
		Mode domain.Mode `json:"mode"`
	}
	if err := decode(w, r, &req); err != nil {
		s.writeError(w, r, err)
		return
	}
	t, err := s.Store.SetMode(r.Context(), me.Name, r.PathValue("id"), req.Mode)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"task": taskViewOf(t)})
}

func (s *Server) setVerdict(w http.ResponseWriter, r *http.Request, me domain.Agent) {
	var req struct {
		Verdict domain.Verdict `json:"verdict"`
	}
	if err := decode(w, r, &req); err != nil {
		s.writeError(w, r, err)
		return
	}
	t, err := s.Store.SetVerdict(r.Context(), me.Name, r.PathValue("id"), req.Verdict)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"task": taskViewOf(t)})
}
