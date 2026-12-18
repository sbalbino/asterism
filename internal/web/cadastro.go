package web

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"asterism/internal/client"
	"asterism/internal/core"
	"asterism/internal/domain"
	"asterism/internal/home"
	"asterism/internal/inbox"
)

// The wizard of registration and the gate of the name. The rules (steps,
// texts, checks) are in inbox, the calls in core. The
// access key never goes to a log or to an answer, and is not kept: it comes in
// the body of the last call and goes to core.Register, which sends it in a
// header and does not store it. The workspace is a text field, checked here
// (inbox.CheckWorkspace): a browser has no folder picker.
//
// Every answer may carry what the page applies without logic of its own:
// "erros" (a sentence per field), "saidas" (texts by name), "campos" (values of
// fields) and "visivel" (what shows), and "ir" (the page to go to).

// cadastro is the state of the wizard: what the last probe of the server saw.
// The fingerprint that the person confirms is the one stored here, never one
// that the page claims.
type cadastro struct {
	mu          sync.Mutex // guards the fields; never held while the network works
	sonda       *sonda
	registrando bool // a Register is under way: only one at a time
}

type sonda struct {
	addr, fp string
	info     client.Info
}

func (s *sonda) pedeChave() bool { return s.info.Auth == "key" }

// passosVisiveis is what "visivel" says for the step n (1 to 3).
func passosVisiveis(n int) map[string]bool {
	return map[string]bool{"passo-1": n == 1, "passo-2": n == 2, "passo-3": n == 3}
}

// cadastroView is what the page of the wizard shows.
type cadastroView struct {
	T                   cadastroTextos
	Passo               int
	Servidor, Porta, FP string
	FPTexto             string
	PedeChave           bool
	Workspace           string
	Passos              [3]string
}

type cadastroTextos struct {
	Cabecalho, Sub, Servidor, ServidorPh, Porta, Continuar, Confira, Chave, ChaveDica, Aberto string
	Confere, Voltar, SeDiferente, Pessoa, Agente, AgenteDica, Id, IdDica, Funcao, Tags        string
	TagsDica, Workspace, WorkspaceDica, Cadastrar                                             string
}

var textosCadastro = cadastroTextos{
	inbox.CadCabecalho, inbox.CadSub, inbox.CadServidor, inbox.CadServidorPh, inbox.CadPorta, inbox.CadContinuar,
	inbox.CadConfira, inbox.CadChave, inbox.CadChaveDica, inbox.CadAberto,
	inbox.CadConfere, inbox.CadVoltar, inbox.CadSeDiferente, inbox.CadPessoa, inbox.CadAgente, inbox.CadAgenteDica,
	inbox.CadId, inbox.CadIdDica, inbox.CadFuncao, inbox.CadTags,
	inbox.CadTagsDica, inbox.CadWorkspace, inbox.CadWorkspaceDica, inbox.CadCadastrar,
}

// cadastroPagina is "/cadastro".
func (w *Server) cadastroPagina(rw http.ResponseWriter, r *http.Request) {
	if w.pronto.Load() {
		http.Redirect(rw, r, "/", http.StatusSeeOther)
		return
	}
	v := cadastroView{T: textosCadastro, Passo: 1, Porta: "8443", Passos: inbox.CadPassos}
	if h, err := os.UserHomeDir(); err == nil {
		v.Workspace = h
	}
	w.cad.mu.Lock()
	if s := w.cad.sonda; s != nil {
		host, port, _ := net.SplitHostPort(s.addr)
		v.Passo, v.Servidor, v.Porta, v.FP, v.FPTexto, v.PedeChave = 2, host, port, s.fp, inbox.Grupos8(s.fp), s.pedeChave()
	}
	w.cad.mu.Unlock()
	w.render(rw, http.StatusOK, "cadastro", topoView{}, v)
}

// jaCadastrado answers a call of the wizard on a home that is registered.
func jaCadastrado(rw http.ResponseWriter) {
	recusa(rw, http.StatusConflict, msgJaCadastrado)
}

// erros answers a validation: a sentence per field, nothing done.
func erros(rw http.ResponseWriter, e map[string]string, extra map[string]any) {
	out := map[string]any{"erros": e}
	for k, v := range extra {
		out[k] = v
	}
	writeJSON(rw, http.StatusUnprocessableEntity, out)
}

// cadastroSondar is POST /api/cadastro/sondar: step 1. It reads the fingerprint
// that the server presents and what it asks for; the person confirms it in step 2.
func (w *Server) cadastroSondar(rw http.ResponseWriter, r *http.Request) {
	var in struct{ Servidor, Porta string }
	if !lerJSON(rw, r, &in) {
		return
	}
	if w.pronto.Load() {
		jaCadastrado(rw)
		return
	}
	host := strings.TrimSpace(in.Servidor)
	p, perr := strconv.Atoi(strings.TrimSpace(in.Porta))
	e := map[string]string{}
	if host == "" {
		e["servidor"] = inbox.CadErroServidor
	}
	if perr != nil || p < 1 || p > 65535 {
		e["porta"] = inbox.CadErroPorta
	}
	if len(e) > 0 {
		erros(rw, e, nil)
		return
	}
	addr := net.JoinHostPort(host, strconv.Itoa(p))
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	fp, info, err := client.Probe(ctx, addr)
	if err != nil {
		w.log.Warn("probe failed", "err", err.Error())
		frase, det, ok := inbox.ErroRede(err, addr)
		if !ok {
			frase = inbox.OneLine(err.Error())
		}
		extra := map[string]any{}
		if det != "" {
			extra["saidas"] = map[string]string{"detalhe-servidor": inbox.OneLine(det)}
		}
		erros(rw, map[string]string{"servidor": frase}, extra)
		return
	}
	novo := &sonda{addr, fp, info}
	w.cad.mu.Lock()
	w.cad.sonda = novo
	w.cad.mu.Unlock()
	vis := passosVisiveis(2)
	vis["chave"], vis["aberto"] = novo.pedeChave(), !novo.pedeChave()
	writeJSON(rw, http.StatusOK, map[string]any{
		"ok":      true,
		"visivel": vis,
		"saidas":  map[string]string{"fingerprint": inbox.Grupos8(fp)},
		"campos":  map[string]any{"fingerprint": fp},
	})
}

// confirmada is the probe of the wizard when the page still shows the
// fingerprint of it; otherwise it has answered.
func (w *Server) confirmada(rw http.ResponseWriter, fp string) (*sonda, bool) {
	s := w.cad.sonda
	if s == nil {
		writeJSON(rw, http.StatusConflict, map[string]any{"erro": msgSemSonda, "visivel": passosVisiveis(1)})
		return nil, false
	}
	if fp != s.fp {
		writeJSON(rw, http.StatusConflict, map[string]any{"erro": msgSondaMudou, "visivel": passosVisiveis(1)})
		return nil, false
	}
	return s, true
}

// cadastroConfirmar is POST /api/cadastro/confirmar: step 2. The person
// confirmed the fingerprint; with a key, it must be filled.
func (w *Server) cadastroConfirmar(rw http.ResponseWriter, r *http.Request) {
	var in struct{ Fingerprint, Chave string }
	if !lerJSON(rw, r, &in) {
		return
	}
	if w.pronto.Load() {
		jaCadastrado(rw)
		return
	}
	w.cad.mu.Lock()
	defer w.cad.mu.Unlock()
	s, ok := w.confirmada(rw, in.Fingerprint)
	if !ok {
		return
	}
	if s.pedeChave() && in.Chave == "" {
		erros(rw, map[string]string{"chave": inbox.CadErroChave}, nil)
		return
	}
	writeJSON(rw, http.StatusOK, map[string]any{"ok": true, "visivel": passosVisiveis(3)})
}

// cadastroCadastrar is POST /api/cadastro/cadastrar: step 3. It checks the
// data of the person and registers; only then it saves the default workspace
// (so that the person can accept requests right away) and wakes the pages.
func (w *Server) cadastroCadastrar(rw http.ResponseWriter, r *http.Request) {
	var in struct {
		Fingerprint, Chave                          string
		Pessoa, Agente, Id, Funcao, Tags, Workspace string
	}
	if !lerJSON(rw, r, &in) {
		return
	}
	if w.pronto.Load() {
		jaCadastrado(rw)
		return
	}
	w.cad.mu.Lock()
	s, ok := w.confirmada(rw, in.Fingerprint)
	w.cad.mu.Unlock()
	if !ok {
		return
	}
	if s.pedeChave() && in.Chave == "" {
		erros(rw, map[string]string{"chave": inbox.CadErroChave}, map[string]any{"visivel": passosVisiveis(2)})
		return
	}
	e := map[string]string{}
	pessoa, err := domain.PersonName(in.Pessoa)
	if err != nil {
		e["pessoa"] = inbox.CadErroPessoa
	}
	agente, err := domain.AgentName(in.Agente)
	if err != nil {
		e["agente"] = inbox.ErroAgente
	}
	nome, err := domain.Name(in.Id)
	if err != nil {
		e["id"] = inbox.CadErroId
	}
	funcao := strings.TrimSpace(in.Funcao)
	if domain.Role(funcao) != nil {
		e["funcao"] = inbox.CadErroFuncao
	}
	tags, err := domain.Tags(inbox.SplitTags(in.Tags))
	if err != nil {
		e["tags"] = inbox.CadErroTags
	}
	wd, err := inbox.CheckWorkspace(in.Workspace)
	if err != nil {
		e["workspace"] = inbox.CadWorkspaceInvalido
		if strings.TrimSpace(in.Workspace) == "" {
			e["workspace"] = inbox.CadErroWorkspace
		}
	}
	if len(e) > 0 {
		erros(rw, e, nil)
		return
	}
	if !w.entrar() { // the process is leaving: nothing starts now
		recusa(rw, http.StatusServiceUnavailable, msgEncerrando)
		return
	}
	defer w.regs.Done()
	w.cad.mu.Lock()
	if w.cad.registrando {
		w.cad.mu.Unlock()
		recusa(rw, http.StatusConflict, msgCadastrando)
		return
	}
	if w.pronto.Load() { // another tab finished while this one was validating
		w.cad.mu.Unlock()
		recusa(rw, http.StatusConflict, msgJaCadastrado)
		return
	}
	w.cad.registrando = true
	w.cad.mu.Unlock()
	defer func() {
		w.cad.mu.Lock()
		w.cad.registrando = false
		w.cad.mu.Unlock()
	}()
	// Not tied to the request: a tab closed in the middle must not leave an agent
	// on the server whose token was never saved.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), time.Minute)
	defer cancel()
	sess, err := core.Register(ctx, w.h, core.RegisterInput{
		Server: s.addr, Name: nome, PersonName: pessoa, AgentName: agente, Role: funcao, Tags: tags,
		Fingerprint: s.fp, AuthKey: in.Chave,
	})
	in.Chave = ""
	var ae *client.APIError
	switch {
	case err == nil:
	case errors.As(err, &ae) && ae.Code == domain.CodeAuthKeyInvalid:
		erros(rw, map[string]string{"chave": inbox.CadErroChaveInvalida}, map[string]any{"visivel": passosVisiveis(2), "apagar": []string{"chave"}})
		return
	case errors.As(err, &ae) && ae.Code == domain.CodeNameTaken:
		erros(rw, map[string]string{"id": inbox.CadErroIdExiste}, nil)
		return
	default:
		if frase, _, ok := inbox.ErroRede(err, s.addr); ok {
			recusa(rw, http.StatusBadGateway, frase)
			return
		}
		w.log.Warn("register failed", "err", err.Error())
		recusa(rw, http.StatusInternalServerError, inbox.OneLine(err.Error()))
		return
	}
	out := map[string]any{"ok": true, "ir": "/", "apagar": []string{"chave"}}
	if err := w.h.SaveProfile(home.Profile{Workdir: wd}); err != nil {
		w.log.Error("save profile", "err", err.Error())
		out["aviso"], out["ir"] = inbox.CadPerfilErro, "/perfil"
	}
	w.cad.mu.Lock()
	w.cad.sonda = nil
	w.cad.mu.Unlock()
	w.ativar(sess)
	writeJSON(rw, http.StatusOK, out)
}

// ativar is what makes the home a registered one: the session, the poller and
// the pages of a registered person start here.
func (w *Server) ativar(s *core.Session) {
	s.API.Version = w.version
	w.s, w.m.s = s, s
	w.fim.Lock()
	if w.ctx != nil && !w.encerrando { // after the shutdown began nothing joins the wait group
		w.m.iniciar(w.ctx, w.semPoller)
	}
	w.fim.Unlock()
	w.pronto.Store(true)
}

// entrar marks a registration under way, so that the shutdown waits for the
// identity to be saved; false when the shutdown already began.
func (w *Server) entrar() bool {
	w.fim.Lock()
	defer w.fim.Unlock()
	if w.encerrando {
		return false
	}
	w.regs.Add(1)
	return true
}

// encerrar closes the door of entrar and waits for the registrations in flight
// (they end by themselves, with the limit of their own timeout).
func (w *Server) encerrar() {
	w.fim.Lock()
	w.encerrando = true
	w.fim.Unlock()
	w.regs.Wait()
}

// ---- the gate of the name ----

// exigeNome sends to the gate of the name whoever registered before the server
// kept that data (PersonName empty): nothing else shows until it is filled. A
// server that does not answer lets the page go on, and say so.
func (w *Server) exigeNome(next http.HandlerFunc) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		if !w.nomeOk.Load() {
			if me, err := w.s.Me(r.Context()); err == nil {
				if me.PersonName == "" {
					http.Redirect(rw, r, "/nome", http.StatusSeeOther)
					return
				}
				w.nomeOk.Store(true)
			}
		}
		next(rw, r)
	}
}

type nomeView struct {
	Titulo, Sub, Pessoa, Agente, AgenteDica, Continuar string
}

// nomePagina is "/nome": it asks for the name of a person registered before the
// server kept it. With the name already there it is the profile.
func (w *Server) nomePagina(rw http.ResponseWriter, r *http.Request) {
	me, err := w.s.Me(r.Context())
	if err != nil {
		w.falha(rw, err)
		return
	}
	if me.PersonName != "" {
		http.Redirect(rw, r, "/perfil", http.StatusSeeOther)
		return
	}
	w.render(rw, http.StatusOK, "nome", topoView{}, nomeView{inbox.NomeTitulo, inbox.NomeSub, inbox.NomePessoa, inbox.NomeAgente,
		inbox.NomeAgenteDica, inbox.NomeContinuar})
}

// nomeEnviar is POST /api/nome: it sets the name of the person (and, if given,
// of the agent) on the server.
func (w *Server) nomeEnviar(rw http.ResponseWriter, r *http.Request) {
	var in struct{ Pessoa, Agente string }
	if !lerJSON(rw, r, &in) {
		return
	}
	e := map[string]string{}
	pessoa, err := domain.PersonName(in.Pessoa)
	if err != nil {
		e["pessoa"] = inbox.NomeErro
	}
	agente, err := domain.AgentName(in.Agente)
	if err != nil {
		e["agente"] = inbox.ErroAgente
	}
	if len(e) > 0 {
		erros(rw, e, nil)
		return
	}
	if _, err := w.s.UpdateProfile(r.Context(), client.AgentPatch{PersonName: &pessoa, AgentName: &agente}); err != nil {
		w.falhaJSON(rw, err)
		return
	}
	w.nomeOk.Store(true)
	writeJSON(rw, http.StatusOK, map[string]any{"ok": true, "ir": "/"})
}
