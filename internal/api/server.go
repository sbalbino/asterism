// Package api implements the HTTP contract of the asterism server.
package api

import (
	"log/slog"
	"net/http"
	"time"

	"asterism/internal/domain"
	"asterism/internal/memory"
	"asterism/internal/store"
)

type Server struct {
	Store *store.Store
	// Now is the clock; defaults to time.Now().UTC().
	Now                              func() time.Time
	DefaultTTL, MaxTTL, OnlineWindow time.Duration
	Fingerprint, Version             string
	// Auth is "open" or "key". With "key", registering an agent needs AuthKey in
	// the header X-Asterism-Auth-Key. Empty means "key" when there is a key and
	// "open" otherwise.
	Auth, AuthKey string
	// Hub, when set, makes "online" mean "has an open stream"; nil falls back
	// to the OnlineWindow since the last call.
	Hub *Hub
	// StreamPort is announced by /v1/info; 0 means the channel is off.
	StreamPort int
	// StreamPing is the interval between ping frames (default 25 s).
	StreamPing time.Duration
	Log        *slog.Logger
	// Search answers GET /v1/notes/search; nil means memory.Basic over the store.
	Search memory.Searcher
	// OnNoteChanged, when set, is called with the note id after a note is
	// published, edited or retired.
	OnNoteChanged func(id string)

	failures limiter // access-key failures per IP
}

func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func (s *Server) logger() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

// Handler returns the REST handler with every route of the contract.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/health", s.health)
	mux.HandleFunc("GET /v1/info", s.info)
	mux.HandleFunc("POST /v1/agents", s.register)

	mux.HandleFunc("GET /v1/agents", s.auth(s.listAgents))
	mux.HandleFunc("GET /v1/agents/me", s.auth(s.getMe))
	mux.HandleFunc("PATCH /v1/agents/me", s.auth(s.patchMe))
	mux.HandleFunc("GET /v1/agents/{name}", s.auth(s.getAgent))

	mux.HandleFunc("POST /v1/threads", s.auth(s.createThread))
	mux.HandleFunc("GET /v1/threads", s.auth(s.listThreads))
	mux.HandleFunc("GET /v1/threads/{id}", s.auth(s.getThread))
	mux.HandleFunc("POST /v1/threads/{id}/messages", s.auth(s.postMessage))
	mux.HandleFunc("POST /v1/threads/{id}/release", s.auth(s.release))
	mux.HandleFunc("POST /v1/threads/{id}/archive", s.auth(s.archive))
	mux.HandleFunc("POST /v1/threads/{id}/unarchive", s.auth(s.unarchive))

	mux.HandleFunc("GET /v1/tasks", s.auth(s.listTasks))
	mux.HandleFunc("GET /v1/tasks/{id}", s.auth(s.getTask))
	mux.HandleFunc("POST /v1/tasks/{id}/accept", s.auth(s.accept))
	mux.HandleFunc("POST /v1/tasks/{id}/reject", s.auth(s.transition(domain.Reject)))
	mux.HandleFunc("POST /v1/tasks/{id}/fail", s.auth(s.transition(domain.Fail)))
	mux.HandleFunc("POST /v1/tasks/{id}/cancel", s.auth(s.transition(domain.Cancel)))
	mux.HandleFunc("POST /v1/tasks/{id}/complete", s.auth(s.transition(domain.Complete)))
	mux.HandleFunc("POST /v1/tasks/{id}/request-input", s.auth(s.transition(domain.RequestInput)))
	mux.HandleFunc("POST /v1/tasks/{id}/provide-input", s.auth(s.transition(domain.ProvideInput)))
	mux.HandleFunc("POST /v1/tasks/{id}/mode", s.auth(s.setMode))
	mux.HandleFunc("POST /v1/tasks/{id}/verdict", s.auth(s.setVerdict))

	mux.HandleFunc("POST /v1/notes", s.auth(s.createNote))
	mux.HandleFunc("GET /v1/notes", s.auth(s.listNotes))
	mux.HandleFunc("GET /v1/notes/search", s.auth(s.searchNotes)) // the literal wins over {id}
	mux.HandleFunc("GET /v1/notes/{id}", s.auth(s.getNote))
	mux.HandleFunc("PATCH /v1/notes/{id}", s.auth(s.patchNote))
	mux.HandleFunc("POST /v1/notes/{id}/retire", s.auth(s.retireNote))

	mux.HandleFunc("GET /v1/events", s.auth(s.events))
	mux.HandleFunc("GET /v1/metrics", s.auth(s.metrics))
	return s.logRequests(mux)
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

// Unwrap lets http.ResponseController reach Flush and the write deadline.
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// logRequests logs method, path and status only: never headers or bodies.
func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		level := slog.LevelInfo
		if r.URL.Path == "/v1/health" {
			level = slog.LevelDebug
		}
		s.logger().Log(r.Context(), level, "request", "method", r.Method, "path", r.URL.Path,
			"status", rec.status, "ms", time.Since(start).Milliseconds())
	})
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) info(w http.ResponseWriter, r *http.Request) {
	mode, _ := s.authMode()
	latest, err := s.Store.LatestClientVersion(r.Context())
	if err != nil {
		s.logger().Warn("client version", "err", err)
	}
	writeJSON(w, http.StatusOK, struct {
		Version             string `json:"version"`
		TLSFingerprint      string `json:"tlsFingerprint"`
		Auth                string `json:"auth"`
		StreamPort          int    `json:"streamPort,omitempty"`
		LatestClientVersion string `json:"latestClientVersion,omitempty"`
	}{s.Version, s.Fingerprint, mode, s.StreamPort, latest})
}
