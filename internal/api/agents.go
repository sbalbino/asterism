package api

import (
	"net/http"
	"strings"

	"asterism/internal/domain"
	"asterism/internal/store"
)

func (s *Server) register(w http.ResponseWriter, r *http.Request) {
	if err := s.checkAuthKey(r); err != nil {
		s.writeError(w, r, err)
		return
	}
	var req struct {
		Name       string   `json:"name"`
		PersonName string   `json:"personName"`
		AgentName  string   `json:"agentName"`
		Role       string   `json:"role"`
		Tags       []string `json:"tags"`
		PublicKey  string   `json:"publicKey"`
	}
	if err := decode(w, r, &req); err != nil {
		s.writeError(w, r, err)
		return
	}
	// The store accepts an empty personName (agents from before the field);
	// a new registration must have one.
	if _, err := domain.PersonName(req.PersonName); err != nil {
		s.writeError(w, r, err)
		return
	}
	tok, err := domain.NewToken()
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	a, err := s.Store.RegisterAgent(r.Context(), store.NewAgent{Name: req.Name, PersonName: req.PersonName, AgentName: req.AgentName, Role: req.Role, PublicKey: req.PublicKey, Tags: req.Tags}, domain.HashToken(tok))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"agent": s.agentView(a), "token": tok})
}

func (s *Server) getMe(w http.ResponseWriter, r *http.Request, me domain.Agent) {
	a, err := s.Store.GetAgent(r.Context(), me.Name) // reload: auth just touched lastSeenAt
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.agentView(a))
}

func (s *Server) patchMe(w http.ResponseWriter, r *http.Request, me domain.Agent) {
	var req struct {
		Role       *string   `json:"role"`
		Tags       *[]string `json:"tags"`
		PersonName *string   `json:"personName"`
		AgentName  *string   `json:"agentName"`
	}
	if err := decode(w, r, &req); err != nil {
		s.writeError(w, r, err)
		return
	}
	a, err := s.Store.UpdateAgent(r.Context(), me.Name, store.AgentPatch{Role: req.Role, Tags: req.Tags, PersonName: req.PersonName, AgentName: req.AgentName})
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.agentView(a))
}

func (s *Server) getAgent(w http.ResponseWriter, r *http.Request, _ domain.Agent) {
	a, err := s.Store.GetAgent(r.Context(), r.PathValue("name"))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.agentView(a))
}

func (s *Server) listAgents(w http.ResponseWriter, r *http.Request, _ domain.Agent) {
	online, err := boolParam(r, "online")
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	f := store.AgentFilter{
		Tag:          strings.ToLower(strings.TrimSpace(r.URL.Query().Get("tag"))),
		Online:       online,
		OnlineCutoff: s.now().Add(-s.OnlineWindow),
	}
	if s.Hub != nil {
		f.Online = nil // presence is "has a stream", which only the hub knows
	}
	agents, err := s.Store.ListAgents(r.Context(), f)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	views := make([]agentView, 0, len(agents))
	for _, a := range agents {
		v := s.agentView(a)
		if s.Hub == nil || online == nil || v.Online == *online {
			views = append(views, v)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"agents": views})
}
