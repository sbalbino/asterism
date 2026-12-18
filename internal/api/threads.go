package api

import (
	"net/http"
	"time"

	"asterism/internal/domain"
	"asterism/internal/store"
)

const minTTL = 60 * time.Second

type messageReq struct {
	Kind       domain.MessageKind `json:"kind"`
	Body       string             `json:"body"`
	TTLSeconds int64              `json:"ttlSeconds"`
	Mode       domain.Mode        `json:"mode"`
	Via        domain.Via         `json:"via"`
}

// toStore resolves the TTL of requests (absent or 0 = DefaultTTL; below 60 s or
// above MaxTTL is a 400). The store rejects every other kind (info included)
// and an invalid mode.
func (s *Server) toStore(m messageReq) (store.NewMessage, error) {
	out := store.NewMessage{Kind: m.Kind, Body: m.Body, Mode: m.Mode, Via: m.Via}
	if m.Kind != domain.Request {
		return out, nil
	}
	switch {
	case m.TTLSeconds == 0:
		out.TTLSeconds = int64(s.DefaultTTL / time.Second)
	case m.TTLSeconds < int64(minTTL/time.Second) || m.TTLSeconds > int64(s.MaxTTL/time.Second):
		return out, domain.E(domain.CodeInvalidRequest, "ttlSeconds must be between %d and %d",
			int64(minTTL/time.Second), int64(s.MaxTTL/time.Second))
	default:
		out.TTLSeconds = m.TTLSeconds
	}
	return out, nil
}

func (s *Server) createThread(w http.ResponseWriter, r *http.Request, me domain.Agent) {
	var req struct {
		Kind      domain.ThreadKind `json:"kind"`
		Recipient string            `json:"recipient"`
		Tag       string            `json:"tag"`
		Title     string            `json:"title"`
		Message   *messageReq       `json:"message"`
	}
	if err := decode(w, r, &req); err != nil {
		s.writeError(w, r, err)
		return
	}
	in := store.NewThread{Kind: req.Kind, Title: req.Title, Recipient: req.Recipient, Tag: req.Tag}
	if req.Message != nil {
		m, err := s.toStore(*req.Message)
		if err != nil {
			s.writeError(w, r, err)
			return
		}
		in.Message = &m
	}
	th, msg, task, err := s.Store.CreateThread(r.Context(), me.Name, in)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, struct {
		Thread  threadView   `json:"thread"`
		Message *messageView `json:"message,omitempty"`
		Task    *taskView    `json:"task,omitempty"`
	}{threadViewOf(th), messageViewPtr(msg), taskViewPtr(task)})
}

func (s *Server) listThreads(w http.ResponseWriter, r *http.Request, me domain.Agent) {
	limit, err := limitParam(r)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	threads, err := s.Store.ListThreads(r.Context(), me.Name, limit)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	views := make([]threadView, len(threads))
	for i, t := range threads {
		views[i] = threadViewOf(t)
	}
	writeJSON(w, http.StatusOK, map[string]any{"threads": views})
}

func (s *Server) getThread(w http.ResponseWriter, r *http.Request, me domain.Agent) {
	th, msgs, tasks, err := s.Store.GetThread(r.Context(), me.Name, r.PathValue("id"))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	mv := make([]messageView, len(msgs))
	for i, m := range msgs {
		mv[i] = messageViewOf(m)
	}
	tv := make([]taskView, len(tasks))
	for i, t := range tasks {
		tv[i] = taskViewOf(t)
	}
	writeJSON(w, http.StatusOK, map[string]any{"thread": threadViewOf(th), "messages": mv, "tasks": tv})
}

func (s *Server) postMessage(w http.ResponseWriter, r *http.Request, me domain.Agent) {
	var req messageReq
	if err := decode(w, r, &req); err != nil {
		s.writeError(w, r, err)
		return
	}
	in, err := s.toStore(req)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	msg, task, err := s.Store.PostMessage(r.Context(), me.Name, r.PathValue("id"), in)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, struct {
		Message messageView `json:"message"`
		Task    *taskView   `json:"task,omitempty"`
	}{messageViewOf(msg), taskViewPtr(task)})
}

func (s *Server) release(w http.ResponseWriter, r *http.Request, me domain.Agent) {
	th, err := s.Store.ReleaseThread(r.Context(), me.Name, r.PathValue("id"))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"thread": threadViewOf(th)})
}

// archive archives the thread for the caller only.
func (s *Server) archive(w http.ResponseWriter, r *http.Request, me domain.Agent) {
	th, err := s.Store.ArchiveThread(r.Context(), me.Name, r.PathValue("id"))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"thread": threadViewOf(th)})
}

// unarchive brings the thread back to the caller's list.
func (s *Server) unarchive(w http.ResponseWriter, r *http.Request, me domain.Agent) {
	th, err := s.Store.UnarchiveThread(r.Context(), me.Name, r.PathValue("id"))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"thread": threadViewOf(th)})
}
