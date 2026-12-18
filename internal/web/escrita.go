package web

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"asterism/internal/client"
	"asterism/internal/core"
	"asterism/internal/domain"
	"asterism/internal/home"
	"asterism/internal/inbox"
	"asterism/internal/secrets"
)

// The actions of whoever asks and the writes of the person: a new request, a
// continuation of a thread, "Responder eu mesmo", the context the other side
// asked for, the outbox, cancel, the mode and release. The rules are in inbox and
// core; here are the checks and the core calls.
//
// A text the person wrote that goes to someone else passes through
// secrets.Scan here, whatever the page showed. The app asks before sending it
// (it is the person's own act): the answer is 409 with "confirmar" (how many
// findings) and the page sends it again with confirmar=true. A body that the
// person was reviewing (the outbox) with a finding is refused (422), as in the
// draft: the page lists each one and swaps it for [REDACTED].

// confirmarSegredo asks for the confirmation when one of the texts of the
// person has a possible secret and the page did not confirm yet. It answers 409
// and returns true when the action must stop.
func confirmarSegredo(rw http.ResponseWriter, confirmou bool, textos ...string) bool {
	n := inbox.ContaSegredos(textos...)
	if n == 0 || confirmou {
		return false
	}
	writeJSON(rw, http.StatusConflict, map[string]any{"confirmar": n, "texto": fmt.Sprintf(inbox.RespSegredoFmt, n)})
	return true
}

// modoDe is the mode that a page asks for: empty is the default of the profile
// (manual when there is none); anything but manual and auto is refused.
func (w *Server) modoDe(rw http.ResponseWriter, pedido string) (domain.Mode, bool) {
	if pedido == "" {
		prof, err := w.h.LoadProfile()
		if err != nil {
			w.falhaJSON(rw, err)
			return "", false
		}
		pedido = prof.DefaultMode
	}
	m := domain.Mode(pedido)
	if pedido != "" && !m.Valid() {
		recusa(rw, http.StatusBadRequest, msgModoInvalido)
		return "", false
	}
	if m == "" {
		m = domain.Manual
	}
	return m, true
}

// textoValido checks a text of the person that leaves: not empty (the message of
// the app) and inside the limits of the protocol.
func textoValido(rw http.ResponseWriter, vazio, texto string) bool {
	if strings.TrimSpace(texto) == "" {
		recusa(rw, http.StatusUnprocessableEntity, vazio)
		return false
	}
	if err := domain.Body(texto); err != nil {
		recusa(rw, http.StatusUnprocessableEntity, inbox.OneLine(err.Error()))
		return false
	}
	return true
}

// ---- new request ----

// alvosDe are the destinations that the person may choose (the rule is of the
// inbox). The value of each one is "@agent" or "#tag"; the page sends back the
// value and the server finds it here, so it never takes a recipient on trust.
func (w *Server) alvosDe(r *http.Request) ([]inbox.Alvo, error) {
	ags, err := w.m.agentes(r.Context())
	if err != nil {
		return nil, err
	}
	return inbox.Contexto{Eu: w.s.ID.Name, Agentes: ags}.Alvos(), nil
}

func valorAlvo(a inbox.Alvo) string {
	if a.Tag != "" {
		return "#" + a.Tag
	}
	return "@" + a.To
}

// novoPedido is POST /api/pedidos: the person opens a thread with a request
// they wrote (via person), to an agent or to a tag. The answer has the id of the
// new thread, which the page opens.
func (w *Server) novoPedido(rw http.ResponseWriter, r *http.Request) {
	var in struct {
		Para, Titulo, Texto, Modo string
		Confirmar                 bool
	}
	if !lerJSON(rw, r, &in) {
		return
	}
	alvos, err := w.alvosDe(r)
	if err != nil {
		w.falhaJSON(rw, err)
		return
	}
	i := slices.IndexFunc(alvos, func(a inbox.Alvo) bool { return in.Para != "" && valorAlvo(a) == in.Para })
	titulo := strings.TrimSpace(in.Titulo)
	switch {
	case i < 0:
		recusa(rw, http.StatusUnprocessableEntity, inbox.NovoErroPara)
		return
	case titulo == "":
		recusa(rw, http.StatusUnprocessableEntity, inbox.NovoErroTitulo)
		return
	}
	if err := domain.Title(titulo); err != nil {
		recusa(rw, http.StatusUnprocessableEntity, inbox.OneLine(err.Error()))
		return
	}
	if !textoValido(rw, inbox.NovoErroTexto, in.Texto) {
		return
	}
	modo, ok := w.modoDe(rw, in.Modo)
	if !ok {
		return
	}
	if confirmarSegredo(rw, in.Confirmar, titulo, in.Texto) {
		return
	}
	a := alvos[i]
	th, _, k, err := w.s.NewThread(r.Context(), core.NewThread{To: a.To, Tag: a.Tag, Title: titulo, Body: in.Texto, Mode: modo, Via: domain.Person})
	if err != nil {
		w.falhaJSON(rw, err)
		return
	}
	id := ""
	if k != nil {
		id = k.ID
	}
	w.m.mudou(th.ID, id)
	writeJSON(rw, http.StatusOK, map[string]any{"ok": true, "thread": th.ID})
}

// continuar is POST /api/threads/{id}/continuar: a new request in a thread that
// already exists, which starts a new task there.
func (w *Server) continuar(rw http.ResponseWriter, r *http.Request) {
	var in struct {
		Texto, Modo string
		Confirmar   bool
	}
	if !lerJSON(rw, r, &in) {
		return
	}
	id := r.PathValue("id")
	if !idRe.MatchString(id) {
		recusa(rw, http.StatusBadRequest, msgThreadInvalida)
		return
	}
	if !textoValido(rw, inbox.NovoErroTexto, in.Texto) {
		return
	}
	modo, ok := w.modoDe(rw, in.Modo)
	if !ok {
		return
	}
	if confirmarSegredo(rw, in.Confirmar, in.Texto) {
		return
	}
	_, _, k, err := w.s.Continue(r.Context(), id, core.NewThread{Body: in.Texto, Mode: modo, Via: domain.Person})
	if err != nil {
		w.falhaJSON(rw, err)
		return
	}
	task := ""
	if k != nil {
		task = k.ID
	}
	w.m.mudou(id, task)
	writeJSON(rw, http.StatusOK, map[string]any{"ok": true})
}

// ---- answer myself ----

// responder is POST /api/tasks/{id}/responder: "Responder eu mesmo". The person
// answers the request with their own text, via person, without running the
// agent. A request still submitted is accepted first, with the alerts that the
// server finds now (the page may send the digest of what it showed: if it
// differs the page is out of date, 409 "mudou"). It is never held.
func (w *Server) responder(rw http.ResponseWriter, r *http.Request) {
	var in struct {
		Texto, Digest string
		Confirmar     bool
	}
	if !lerJSON(rw, r, &in) {
		return
	}
	k, ok := w.tarefa(rw, r)
	if !ok {
		return
	}
	me := w.s.ID.Name
	hi, med := 0, 0
	switch {
	case k.State == domain.Submitted && k.Requester != me && slices.Contains(k.Actions, domain.Accept):
		pre, err := w.preavaliar(r.Context(), k)
		if err != nil {
			w.falhaJSON(rw, err)
			return
		}
		if in.Digest != "" && in.Digest != pre.digest {
			mudou(rw)
			return
		}
		hi, med = pre.alto, pre.medio
	case k.State == domain.Working && k.Assignee == me:
	default:
		recusa(rw, http.StatusConflict, msgNaoResponde)
		return
	}
	if w.m.rodando(k.ID) {
		recusa(rw, http.StatusConflict, msgEmExecucao)
		return
	}
	if !textoValido(rw, inbox.RespVazio, in.Texto) {
		return
	}
	if confirmarSegredo(rw, in.Confirmar, in.Texto) {
		return
	}
	if err := w.s.RespondMyself(r.Context(), k.ID, in.Texto, hi, med); err != nil {
		w.falhaJSON(rw, err)
		return
	}
	w.m.mudou(k.ContextID, k.ID)
	writeJSON(rw, http.StatusOK, map[string]any{"ok": true})
}

// contexto is POST /api/tasks/{id}/contexto: the person who asked answers, with
// their own text, the context that the other side asked for (or complements a
// request that was not accepted yet).
func (w *Server) contexto(rw http.ResponseWriter, r *http.Request) {
	var in struct {
		Texto     string
		Confirmar bool
	}
	if !lerJSON(rw, r, &in) {
		return
	}
	k, ok := w.tarefa(rw, r)
	if !ok {
		return
	}
	if k.Requester != w.s.ID.Name || !slices.Contains(k.Actions, domain.ProvideInput) {
		recusa(rw, http.StatusConflict, msgNaoContexto)
		return
	}
	if !textoValido(rw, inbox.RespVazio, in.Texto) {
		return
	}
	if confirmarSegredo(rw, in.Confirmar, in.Texto) {
		return
	}
	if err := w.s.ProvideMyself(r.Context(), k.ID, in.Texto); err != nil {
		w.falhaJSON(rw, err)
		return
	}
	w.m.mudou(k.ContextID, k.ID)
	writeJSON(rw, http.StatusOK, map[string]any{"ok": true})
}

// ---- outbox ----

// minhaCaixa is a task I asked, with a message of my agent waiting in the outbox.
func (w *Server) minhaCaixa(rw http.ResponseWriter, r *http.Request) (client.Task, home.Outbox, bool) {
	k, ok := w.tarefa(rw, r)
	if !ok {
		return k, home.Outbox{}, false
	}
	if k.Requester != w.s.ID.Name {
		recusa(rw, http.StatusConflict, msgSemCaixa)
		return k, home.Outbox{}, false
	}
	o, err := w.h.LoadOutbox(k.ID)
	if err != nil {
		recusa(rw, http.StatusConflict, msgSemCaixa)
		return k, o, false
	}
	return k, o, true
}

// aprovar is POST /api/tasks/{id}/aprovar: it sends the message of my agent
// that waits in the outbox, as the person left it. A body with a possible
// secret is refused; the note (the person's own text) with one asks for the
// confirmation. If the server refuses but the task lives, the text is kept and
// the answer has "mantido": the page then offers to discard it.
func (w *Server) aprovar(rw http.ResponseWriter, r *http.Request) {
	var in struct {
		Corpo, Nota string
		Confirmar   bool
	}
	if !lerJSON(rw, r, &in) {
		return
	}
	k, _, ok := w.minhaCaixa(rw, r)
	if !ok {
		return
	}
	if strings.TrimSpace(in.Corpo) == "" {
		recusa(rw, http.StatusUnprocessableEntity, inbox.RevCorpoVazio)
		return
	}
	if n := len(secrets.Scan(in.Corpo)); n > 0 {
		writeJSON(rw, http.StatusUnprocessableEntity, map[string]any{"erro": msgSegredoCorpo, "achados": n})
		return
	}
	if confirmarSegredo(rw, in.Confirmar, in.Nota) {
		return
	}
	if err := w.s.ApproveOutbox(r.Context(), k.ID, in.Corpo, in.Nota); err != nil {
		w.falhaJSON(rw, err)
		return
	}
	w.m.mudou(k.ContextID, k.ID)
	writeJSON(rw, http.StatusOK, map[string]any{"ok": true})
}

// descartarCaixa is POST /api/tasks/{id}/descartar-caixa: it drops the message
// of the outbox without sending it.
func (w *Server) descartarCaixa(rw http.ResponseWriter, r *http.Request) {
	k, _, ok := w.minhaCaixa(rw, r)
	if !ok {
		return
	}
	if err := w.s.DiscardOutbox(k.ID); err != nil {
		w.falhaJSON(rw, err)
		return
	}
	w.m.mudou(k.ContextID, k.ID)
	writeJSON(rw, http.StatusOK, map[string]any{"ok": true})
}

// ---- cancel, mode, release ----

// cancelar is POST /api/tasks/{id}/cancelar: it withdraws a request I made.
func (w *Server) cancelar(rw http.ResponseWriter, r *http.Request) {
	k, ok := w.tarefa(rw, r)
	if !ok {
		return
	}
	if k.Requester != w.s.ID.Name || !slices.Contains(k.Actions, domain.Cancel) {
		recusa(rw, http.StatusConflict, msgNaoCancela)
		return
	}
	if err := w.s.Cancel(r.Context(), k.ID, ""); err != nil {
		w.falhaJSON(rw, err)
		return
	}
	w.m.mudou(k.ContextID, k.ID)
	writeJSON(rw, http.StatusOK, map[string]any{"ok": true})
}

// modo is POST /api/tasks/{id}/modo: my mode on the task. Turning auto on sends
// what was waiting for me, if the hold allows.
func (w *Server) modo(rw http.ResponseWriter, r *http.Request) {
	var in struct{ Modo string }
	if !lerJSON(rw, r, &in) {
		return
	}
	m := domain.Mode(in.Modo)
	if in.Modo == "" || !m.Valid() {
		recusa(rw, http.StatusBadRequest, msgModoInvalido)
		return
	}
	k, ok := w.tarefa(rw, r)
	if !ok {
		return
	}
	if me := w.s.ID.Name; k.Requester != me && k.Assignee != me {
		recusa(rw, http.StatusConflict, msgNaoSeuModo)
		return
	}
	_, enviou, err := w.s.SetMode(r.Context(), k.ID, m)
	if err != nil {
		w.falhaJSON(rw, err)
		return
	}
	w.m.mudou(k.ContextID, k.ID)
	out := map[string]any{"ok": true}
	if enviou {
		out["aviso"] = inbox.AvisoAuto
	}
	writeJSON(rw, http.StatusOK, out)
}

// soltar is POST /api/threads/{id}/soltar: it gives up the responsibility for a
// group thread.
func (w *Server) soltar(rw http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !idRe.MatchString(id) {
		recusa(rw, http.StatusBadRequest, msgThreadInvalida)
		return
	}
	th, _, _, err := w.s.API.Thread(r.Context(), id)
	if err != nil {
		w.falhaJSON(rw, err)
		return
	}
	if th.Kind != domain.Group || th.Responsible != w.s.ID.Name {
		recusa(rw, http.StatusConflict, msgNaoSolta)
		return
	}
	if err := w.s.Release(r.Context(), id); err != nil {
		w.falhaJSON(rw, err)
		return
	}
	w.m.mudou(id, "")
	writeJSON(rw, http.StatusOK, map[string]any{"ok": true})
}

// arquivar is POST /api/threads/{id}/arquivar (on) and /desarquivar (off): it
// archives a thread that ended, for me only, or brings it back to the list. The
// page opens the thread again, with the other button.
func (w *Server) arquivar(on bool) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if !idRe.MatchString(id) {
			recusa(rw, http.StatusBadRequest, msgThreadInvalida)
			return
		}
		var err error
		if on {
			err = w.s.Archive(r.Context(), id)
		} else {
			err = w.s.Unarchive(r.Context(), id)
		}
		var ae *client.APIError
		switch {
		case errors.As(err, &ae) && ae.Status == http.StatusConflict && ae.Code == domain.CodeInvalidTransition:
			recusa(rw, http.StatusConflict, msgNaoArquiva)
			return
		case errors.As(err, &ae) && ae.Status == http.StatusNotFound && ae.Code == "":
			// An older server: the route does not exist there.
			recusa(rw, http.StatusConflict, msgSemArquivo)
			return
		case err != nil:
			w.falhaJSON(rw, err)
			return
		}
		w.m.mudou(id, "")
		writeJSON(rw, http.StatusOK, map[string]any{"ok": true, "ir": "/t/" + id})
	}
}
