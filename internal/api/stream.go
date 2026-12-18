package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"asterism/internal/domain"
)

const (
	maxStreamsPerAgent = 16
	streamBatch        = 500
	streamWriteTimeout = 10 * time.Second
	defaultStreamPing  = 25 * time.Second
)

// Hub wakes the open streams when something is committed. It carries no
// events: each stream asks the store from its own cursor, so what it sends is
// what GET /v1/events would return and nothing is lost if a wake-up is.
type Hub struct {
	mu   sync.Mutex
	subs map[*subscriber]struct{}
	open map[string]int // streams per agent
	done chan struct{}
	once sync.Once
}

type subscriber struct {
	agent string
	wake  chan struct{} // capacity 1: a pending wake-up is enough
}

func NewHub() *Hub {
	return &Hub{subs: map[*subscriber]struct{}{}, open: map[string]int{}, done: make(chan struct{})}
}

// Notify wakes every stream. It never blocks.
func (h *Hub) Notify() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for s := range h.subs {
		select {
		case s.wake <- struct{}{}:
		default:
		}
	}
}

// Online reports whether the agent has at least one open stream.
func (h *Hub) Online(name string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.open[name] > 0
}

// Close ends every stream handler; call it before http.Server.Shutdown, which
// would otherwise wait for them.
func (h *Hub) Close() { h.once.Do(func() { close(h.done) }) }

// subscribe registers a stream of agent, or returns nil at the limit.
func (h *Hub) subscribe(agent string) *subscriber {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.open[agent] >= maxStreamsPerAgent {
		return nil
	}
	s := &subscriber{agent: agent, wake: make(chan struct{}, 1)}
	h.subs[s] = struct{}{}
	h.open[agent]++
	return s
}

func (h *Hub) unsubscribe(s *subscriber) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.subs, s)
	if h.open[s.agent]--; h.open[s.agent] <= 0 {
		delete(h.open, s.agent)
	}
}

// StreamHandler returns the handler of the real-time port: GET /v1/stream and
// GET /v1/health. It needs Server.Hub.
func (s *Server) StreamHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/health", s.health)
	mux.HandleFunc("GET /v1/stream", s.auth(s.stream))
	return s.logRequests(mux)
}

// stream serves Server-Sent Events. The cursor is the source of truth: it
// first sends what is after it (Store.Events, the same visibility as
// /v1/events), then "ready", then follows the hub.
func (s *Server) stream(w http.ResponseWriter, r *http.Request, me domain.Agent) {
	if s.Hub == nil {
		s.writeError(w, r, domain.E(domain.CodeNotFound, "real-time channel is off"))
		return
	}
	var since int64 = -1
	if v := r.URL.Query().Get("since"); v != "" {
		var err error
		if since, err = strconv.ParseInt(v, 10, 64); err != nil || since < 0 {
			s.writeError(w, r, badParam("since"))
			return
		}
	}
	// Subscribe before reading the cursor, so a commit in between wakes us.
	sub := s.Hub.subscribe(me.Name)
	if sub == nil {
		s.writeError(w, r, domain.E(domain.CodeTooManyRequests, "too many open streams"))
		return
	}
	defer s.Hub.unsubscribe(sub)
	cursor := since
	if since < 0 {
		var err error
		if cursor, err = s.Store.LastEventID(r.Context()); err != nil {
			s.writeError(w, r, err)
			return
		}
	}

	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	rc := http.NewResponseController(w)
	send := func(frame string) error {
		if err := rc.SetWriteDeadline(time.Now().Add(streamWriteTimeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return err
		}
		if _, err := fmt.Fprint(w, frame); err != nil {
			return err
		}
		return rc.Flush()
	}
	if err := rc.Flush(); err != nil {
		return
	}

	ping := s.StreamPing
	if ping <= 0 {
		ping = defaultStreamPing
	}
	tick := time.NewTicker(ping)
	defer tick.Stop()
	ready := false
	for {
		for more := true; more; {
			var evs []domain.Event
			var err error
			if evs, more, err = s.Store.Events(r.Context(), me.Name, cursor, streamBatch); err != nil {
				if r.Context().Err() == nil {
					s.logger().Error("stream events", "agent", me.Name, "err", err)
				}
				return
			}
			for _, e := range evs {
				data, err := json.Marshal(eventViewOf(e)) // one line: newlines in strings are escaped
				if err != nil || send(fmt.Sprintf("event: event\nid: %d\ndata: %s\n\n", e.ID, data)) != nil {
					return
				}
				cursor = e.ID
			}
		}
		if !ready {
			ready = true
			if send(fmt.Sprintf("event: ready\ndata: {\"cursor\":%d}\n\n", cursor)) != nil {
				return
			}
		}
		select {
		case <-sub.wake:
		case <-tick.C:
			if send(fmt.Sprintf("event: ping\ndata: {\"cursor\":%d}\n\n", cursor)) != nil {
				return
			}
		case <-r.Context().Done():
			return
		case <-s.Hub.done:
			return
		}
	}
}
