package web

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"
)

// keepAlive is how often a comment goes down an idle stream, so that a dead
// connection is found and a proxy does not close it.
var keepAlive = 20 * time.Second

// stream is GET /api/stream (server-sent events), with the guards of every
// route: cookie, Host, Sec-Fetch-Site and Origin. The events are:
//
//	conn    the state of the connection (and the last failure)
//	mudou   something changed: ids of threads and tasks, never titles
//	aviso   a notice (the title only for a group thread)
//	versao  a newer client exists
//
// ?aba=ID names the tab (a random id of its own) and ?visivel=0 says it is
// hidden; POST /api/aba brings the changes of visibility.
func (w *Server) stream(rw http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	aba := q.Get("aba")
	if !abaRe.MatchString(aba) {
		w.erro(rw, http.StatusBadRequest, "Pedido inválido.", "")
		return
	}
	rc := http.NewResponseController(rw)
	h := rw.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("X-Accel-Buffering", "no")
	rw.WriteHeader(http.StatusOK)
	sub := w.m.assinar(aba, q.Get("visivel") != "0")
	defer w.m.cancelar(sub)

	// What the page may have missed: the state of the connection and of the version.
	w.m.mu.Lock()
	versao := w.m.versaoTexto
	nova := w.m.versaoAvisada
	w.m.mu.Unlock()
	out := []byte("retry: 3000\n\n")
	out = append(out, frame("conn", w.m.estadoConn())...)
	if versao != "" {
		out = append(out, frame("versao", struct {
			Nova  string `json:"nova"`
			Texto string `json:"texto"`
		}{nova, versao})...)
	}
	if _, err := rw.Write(out); err != nil || rc.Flush() != nil {
		return
	}
	tick := time.NewTicker(keepAlive)
	defer tick.Stop()
	var done <-chan struct{}
	if w.m.ctx != nil {
		done = w.m.ctx.Done()
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case <-done:
			return
		case f, ok := <-sub.ch:
			if !ok { // it did not keep up: the page reconnects and reads again
				return
			}
			if _, err := rw.Write(f); err != nil || rc.Flush() != nil {
				return
			}
		case <-tick.C:
			if _, err := io.WriteString(rw, ": ka\n\n"); err != nil || rc.Flush() != nil {
				return
			}
		}
	}
}

// aba is POST /api/aba: a tab says whether it is on screen (visibilitychange).
// It changes nothing of the home, only what this process knows about its own tabs.
// It takes what every action will take: the exact Origin, the header X-Asterism
// and JSON (the guard checks them before this).
func (w *Server) aba(rw http.ResponseWriter, r *http.Request) {
	var in struct {
		Aba     string `json:"aba"`
		Visivel bool   `json:"visivel"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(rw, r.Body, 4<<10)).Decode(&in); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(rw, http.StatusBadRequest, map[string]string{"erro": "corpo inválido"})
		return
	}
	if !abaRe.MatchString(in.Aba) || !w.m.definirVisivel(in.Aba, in.Visivel) {
		writeJSON(rw, http.StatusNotFound, map[string]string{"erro": "aba desconhecida"})
		return
	}
	rw.WriteHeader(http.StatusNoContent)
}
