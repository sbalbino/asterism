package web

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"

	"asterism/internal/client"
	"asterism/internal/core"
	"asterism/internal/domain"
	"asterism/internal/inbox"
	"asterism/internal/precheck"
	"asterism/internal/secrets"
)

// The actions of the person who runs a request. All of them are POST with a
// JSON body and a JSON answer, behind the guard of acaoValida (session, exact
// Origin, X-Asterism, JSON, at most 1 MiB). The answer carries "erro" (a
// sentence for the person) on a failure; the page shows it and, when "mudou"
// is true, reads the thread again. Nothing here puts a title or a body in a log.

// lerJSON reads the body into v. On a failure it has answered.
func lerJSON(rw http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(r.Body).Decode(v); err != nil && !errors.Is(err, io.EOF) {
		var mb *http.MaxBytesError
		if errors.As(err, &mb) {
			writeJSON(rw, http.StatusRequestEntityTooLarge, map[string]any{"erro": msgCorpoGrande})
		} else {
			writeJSON(rw, http.StatusBadRequest, map[string]any{"erro": msgCorpoInvalido})
		}
		return false
	}
	return true
}

func recusa(rw http.ResponseWriter, status int, texto string) {
	writeJSON(rw, status, map[string]any{"erro": texto})
}

// falhaJSON answers a failure of the core or of the server: the text of the
// API for a refusal, the sentence of the network for a connection that failed.
func (w *Server) falhaJSON(rw http.ResponseWriter, err error) {
	var ae *client.APIError
	switch {
	case errors.As(err, &ae):
		status := http.StatusUnprocessableEntity
		switch ae.Status {
		case http.StatusNotFound, http.StatusForbidden, http.StatusConflict:
			status = ae.Status
		}
		out := map[string]any{"erro": inbox.OneLine(err.Error())}
		if inbox.Mantido(err) {
			out["mantido"] = true
		}
		writeJSON(rw, status, out)
	case errors.Is(err, errEmAndamento):
		recusa(rw, http.StatusConflict, err.Error())
	case errors.Is(err, errSemDiretorio):
		recusa(rw, http.StatusUnprocessableEntity, err.Error())
	default:
		if frase, _, ok := inbox.ErroRede(err, w.s.ID.Server); ok {
			recusa(rw, http.StatusBadGateway, frase)
			return
		}
		w.log.Warn("action failed", "err", err.Error())
		recusa(rw, http.StatusInternalServerError, inbox.OneLine(err.Error()))
	}
}

// tarefa reads the id of the path and the task of that id.
func (w *Server) tarefa(rw http.ResponseWriter, r *http.Request) (client.Task, bool) {
	id := r.PathValue("id")
	if !idRe.MatchString(id) {
		recusa(rw, http.StatusBadRequest, msgTarefaInvalida)
		return client.Task{}, false
	}
	k, err := w.s.API.Task(r.Context(), id)
	if err != nil {
		w.falhaJSON(rw, err)
		return client.Task{}, false
	}
	return k, true
}

// minha is a task that my agent works on, to run, send or fail.
func (w *Server) minha(rw http.ResponseWriter, r *http.Request) (client.Task, bool) {
	k, ok := w.tarefa(rw, r)
	if !ok {
		return k, false
	}
	if k.Assignee != w.s.ID.Name || k.State != domain.Working {
		recusa(rw, http.StatusConflict, msgNaoSeu)
		return k, false
	}
	return k, true
}

// preCheck is the pre-check of a request redone now, with what identifies the
// texts it read.
type preCheck struct {
	task     client.Task
	findings []precheck.Finding
	alto     int
	medio    int
	digest   string
}

// preavaliar reads the thread of the task again and redoes the pre-check. It
// is what the accept and the report of the evaluator compare with what the
// page showed: the server never trusts the count that came from the page.
func (w *Server) preavaliar(ctx context.Context, k client.Task) (preCheck, error) {
	v, err := w.s.Thread(ctx, k.ContextID)
	if err != nil {
		return preCheck{}, err
	}
	me, err := w.s.Me(ctx)
	if err != nil {
		return preCheck{}, err
	}
	fs := core.PrecheckRequest(v, k, w.s.ID.Name, me.Tags)
	hi, med := precheck.Alerts(fs)
	return preCheck{task: k, findings: fs, alto: hi, medio: med, digest: digestHex(core.RequestDigest(v, k, w.s.ID.Name))}, nil
}

func digestHex(raw string) string { return hex.EncodeToString([]byte(raw)) }

// mudou answers a page whose view of the request is out of date.
func mudou(rw http.ResponseWriter) {
	writeJSON(rw, http.StatusConflict, map[string]any{"erro": inbox.PreMudou, "mudou": true})
}

// aceitar is POST /api/tasks/{id}/aceitar: the person read the alerts and
// accepts. The server redoes the pre-check and answers 409 if the count or the
// digest of the texts differ from the ones the page showed. With alerts the
// "ciente" is required. Then it accepts and runs, in the background.
func (w *Server) aceitar(rw http.ResponseWriter, r *http.Request) {
	var in struct {
		Alto, Medio int
		Digest      string
		Ciente      bool
		Modo        string
	}
	if !lerJSON(rw, r, &in) {
		return
	}
	k, ok := w.tarefa(rw, r)
	if !ok {
		return
	}
	if k.Requester == w.s.ID.Name || k.State != domain.Submitted || !slices.Contains(k.Actions, domain.Accept) {
		recusa(rw, http.StatusConflict, msgNaoAceita)
		return
	}
	pre, err := w.preavaliar(r.Context(), k)
	if err != nil {
		w.falhaJSON(rw, err)
		return
	}
	if pre.alto != in.Alto || pre.medio != in.Medio || pre.digest != in.Digest {
		mudou(rw)
		return
	}
	if pre.alto+pre.medio > 0 && !in.Ciente {
		recusa(rw, http.StatusUnprocessableEntity, msgSemCiente)
		return
	}
	modo := domain.Mode(in.Modo)
	if modo == "" {
		prof, err := w.h.LoadProfile()
		if err != nil {
			w.falhaJSON(rw, err)
			return
		}
		modo = domain.Mode(prof.DefaultMode)
	}
	if modo != "" && !modo.Valid() {
		recusa(rw, http.StatusBadRequest, msgModoInvalido)
		return
	}
	if err := w.m.rodar(k, &core.AcceptIn{Mode: modo, High: pre.alto, Medium: pre.medio}, false); err != nil {
		w.falhaJSON(rw, err)
		return
	}
	writeJSON(rw, http.StatusAccepted, map[string]any{"ok": true})
}

// maxPorque is the longest note of the evaluator that the page shows.
const maxPorque = 1000

// parecer is POST /api/tasks/{id}/parecer: it asks the evaluator to comment on
// each alert of the request (as the CLI does before refusing an accept with
// alerts) and answers its assessment of each one. It costs a run of the
// evaluator, so only the person's click starts it. The note of the evaluator
// is text made from the request: the page shows it as data.
func (w *Server) parecer(rw http.ResponseWriter, r *http.Request) {
	var in struct{ Digest string }
	if !lerJSON(rw, r, &in) {
		return
	}
	k, ok := w.tarefa(rw, r)
	if !ok {
		return
	}
	if k.Requester == w.s.ID.Name || k.State != domain.Submitted || !slices.Contains(k.Actions, domain.Accept) {
		recusa(rw, http.StatusConflict, msgNaoAceita)
		return
	}
	pre, err := w.preavaliar(r.Context(), k)
	if err != nil {
		w.falhaJSON(rw, err)
		return
	}
	if in.Digest != "" && in.Digest != pre.digest {
		mudou(rw)
		return
	}
	alertas := inbox.AlertasDe(pre.findings)
	out := []map[string]string{}
	if len(alertas) > 0 {
		w.m.mu.Lock()
		busy := w.m.parecer[k.ID]
		w.m.parecer[k.ID] = true
		w.m.mu.Unlock()
		if busy {
			recusa(rw, http.StatusConflict, msgParecerBusy)
			return
		}
		defer func() {
			w.m.mu.Lock()
			delete(w.m.parecer, k.ID)
			w.m.mu.Unlock()
		}()
		_, v, err := w.s.EvaluateTask(r.Context(), k.ID, core.AlertIns(pre.findings))
		var ef *core.EvalFailedError
		switch {
		case errors.As(err, &ef):
			recusa(rw, http.StatusBadGateway, msgAvaliadorFalhou+" "+ef.Hint())
			return
		case err != nil:
			w.falhaJSON(rw, err)
			return
		case v.Invalid: // output outside the format is no assessment at all
			recusa(rw, http.StatusBadGateway, msgAvaliadorFalhou)
			return
		}
		for _, a := range alertas {
			p := map[string]string{"codigo": a.Codigo, "parecer": inbox.AlertaSemParecer}
			for _, as := range v.Alerts {
				if as.Code == a.Codigo {
					p["parecer"] = umaLinha(as.Assessment)
					p["porque"] = cortar(umaLinha(as.Why), maxPorque)
					break
				}
			}
			out = append(out, p)
		}
	}
	writeJSON(rw, http.StatusOK, map[string]any{"pareceres": out})
}

// cortar cuts s to n runes.
func cortar(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// rodar is POST /api/tasks/{id}/rodar: "Executar de novo" (pular=false) or
// "Executar mesmo assim" (pular=true: no evaluator, the person's decision).
func (w *Server) rodar(rw http.ResponseWriter, r *http.Request) {
	var in struct{ Pular bool }
	if !lerJSON(rw, r, &in) {
		return
	}
	k, ok := w.minha(rw, r)
	if !ok {
		return
	}
	if err := w.m.rodar(k, nil, in.Pular); err != nil {
		w.falhaJSON(rw, err)
		return
	}
	writeJSON(rw, http.StatusAccepted, map[string]any{"ok": true})
}

// interromper is POST /api/tasks/{id}/interromper: it cancels the run.
func (w *Server) interromper(rw http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !idRe.MatchString(id) {
		recusa(rw, http.StatusBadRequest, msgTarefaInvalida)
		return
	}
	if !w.m.interromper(id) {
		recusa(rw, http.StatusConflict, msgNadaRodando)
		return
	}
	writeJSON(rw, http.StatusOK, map[string]any{"ok": true})
}

// enviar is POST /api/tasks/{id}/enviar: it sends the draft as the person
// left it (response, question or refusal, by the kind of the draft). A body
// with a possible secret is refused here, whatever the page says; the note (the
// person's own text) with one asks for a confirmation (409 with "confirmar"),
// and goes only when the page sends it again with confirmar=true.
func (w *Server) enviar(rw http.ResponseWriter, r *http.Request) {
	var in struct {
		Corpo, Nota string
		Confirmar   bool
	}
	if !lerJSON(rw, r, &in) {
		return
	}
	k, ok := w.minha(rw, r)
	if !ok {
		return
	}
	if w.m.rodando(k.ID) {
		recusa(rw, http.StatusConflict, msgEmExecucao)
		return
	}
	if _, err := w.h.LoadDraft(k.ID); errors.Is(err, os.ErrNotExist) {
		recusa(rw, http.StatusConflict, msgSemRascunho)
		return
	} else if err != nil {
		w.falhaJSON(rw, err)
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
	if err := w.s.SendDraft(r.Context(), k.ID, in.Corpo, in.Nota); err != nil {
		w.falhaJSON(rw, err)
		return
	}
	w.m.mudou(k.ContextID, k.ID)
	writeJSON(rw, http.StatusOK, map[string]any{"ok": true})
}

// recusar is POST /api/tasks/{id}/recusar: it refuses the request with no
// message. In a group with no one responsible the refusal stays on this computer.
func (w *Server) recusar(rw http.ResponseWriter, r *http.Request) {
	k, ok := w.tarefa(rw, r)
	if !ok {
		return
	}
	if w.m.rodando(k.ID) {
		recusa(rw, http.StatusConflict, msgEmExecucao)
		return
	}
	local, err := w.s.Reject(r.Context(), k.ID, "")
	if err != nil {
		w.falhaJSON(rw, err)
		return
	}
	w.m.mudou(k.ContextID, k.ID)
	out := map[string]any{"ok": true}
	if local {
		out["aviso"] = inbox.RecusaLocal
	}
	writeJSON(rw, http.StatusOK, out)
}

// falhar is POST /api/tasks/{id}/falhar: it marks the task as failed.
func (w *Server) falhar(rw http.ResponseWriter, r *http.Request) {
	k, ok := w.minha(rw, r)
	if !ok {
		return
	}
	if w.m.rodando(k.ID) {
		recusa(rw, http.StatusConflict, msgEmExecucao)
		return
	}
	if err := w.s.Fail(r.Context(), k.ID, ""); err != nil {
		w.falhaJSON(rw, err)
		return
	}
	w.m.mudou(k.ContextID, k.ID)
	writeJSON(rw, http.StatusOK, map[string]any{"ok": true})
}

// descartar is POST /api/tasks/{id}/descartar: it drops the draft that the
// server did not accept ("was kept"), when only the person can decide it.
func (w *Server) descartar(rw http.ResponseWriter, r *http.Request) {
	k, ok := w.tarefa(rw, r)
	if !ok {
		return
	}
	if w.m.rodando(k.ID) {
		recusa(rw, http.StatusConflict, msgEmExecucao)
		return
	}
	if err := w.h.DeleteDraft(k.ID); err != nil {
		w.falhaJSON(rw, err)
		return
	}
	w.m.mudou(k.ContextID, k.ID)
	writeJSON(rw, http.StatusOK, map[string]any{"ok": true})
}

// achadoSegredo is a possible secret as the page lists it: never the whole
// text, only the ends (secrets.Mask) and where it is.
type achadoSegredo struct {
	Rotulo string `json:"rotulo"`
}

func rotuloSegredo(f secrets.Finding) string {
	return fmt.Sprintf("%s · %s", secrets.Mask(f.Match), fmt.Sprintf(inbox.RevSegredoLinhaFmt, f.Line, inbox.NomeRegra(f.Rule)))
}

func achadosSegredo(fs []secrets.Finding) []achadoSegredo {
	out := make([]achadoSegredo, len(fs))
	for i, f := range fs {
		out[i] = achadoSegredo{rotuloSegredo(f)}
	}
	return out
}

// segredos is POST /api/segredos: the possible secrets of a text, found here
// (the rules are the server's). With "trocar" (the position of one finding) it
// also answers the text with only that one replaced by [REDACTED].
func (w *Server) segredos(rw http.ResponseWriter, r *http.Request) {
	var in struct {
		Texto  string
		Trocar *int
	}
	if !lerJSON(rw, r, &in) {
		return
	}
	fs := secrets.Scan(in.Texto)
	out := map[string]any{}
	if in.Trocar != nil && *in.Trocar >= 0 && *in.Trocar < len(fs) {
		in.Texto = secrets.Redact(in.Texto, []secrets.Finding{fs[*in.Trocar]})
		fs = secrets.Scan(in.Texto)
		out["texto"] = in.Texto
	}
	out["achados"] = achadosSegredo(fs)
	writeJSON(rw, http.StatusOK, out)
}
