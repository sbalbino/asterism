package web

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"asterism/internal/client"
	"asterism/internal/core"
	"asterism/internal/domain"
	"asterism/internal/home"
	"asterism/internal/inbox"
	"asterism/internal/precheck"
	"asterism/internal/runner"
	"asterism/internal/secrets"
)

// The panel under the conversation: the one that inbox.Painel decides (type and
// key). The page swaps it only when the key changes, so what was typed stays.
// The buttons carry data-api (the route) and the fields data-campo; the JS only
// collects the fields and sends them. Everything that decides is in Go.

// textosPainel are the fixed texts of the panels that the template shows.
type textosPainel struct {
	Aceitar, AceitarMesmo, Recusar, ConfirmaRecusar, Ciente, ResponderEm, Manual, Auto, Nota                    string
	PedirParecer, Consultando, ParecerDo                                                                        string
	Interromper, ExecutarDeNovo, MarcarFalha, Descartar, ConfirmaDescartar, Substituir, Enviar, EnviarRecusa    string
	ExecutarMesmo, RecusarSemMsg, ObsRotulo, ObsDica, Copiar, ErroMantido, ErroMantidoDescartar, MensagemRecusa string
	NotaNumeracao, Sem                                                                                          string
	Aprovar, DescartarCaixa, CancelarPedido, ConfirmaCancelar                                                   string
}

var tp = textosPainel{
	Aceitar: inbox.Aceitar, AceitarMesmo: inbox.PreAceitarMesmo, Recusar: inbox.Recusar, ConfirmaRecusar: inbox.ConfirmaRecusar,
	Ciente: inbox.PreCiente, ResponderEm: inbox.PreResponderEm, Manual: inbox.ModoManual, Auto: inbox.ModoAuto, Nota: inbox.PreNota,
	PedirParecer: "Pedir o parecer do avaliador", Consultando: "Consultando o avaliador…", ParecerDo: inbox.AlertaNotaAvaliador,
	Interromper: inbox.CancelarExecucao, ExecutarDeNovo: inbox.ExecutarDeNovo, MarcarFalha: inbox.MarcarFalha,
	Descartar: inbox.RevDescartar, ConfirmaDescartar: inbox.RevConfirmaDescartar, Substituir: inbox.RevSubstituir, Enviar: inbox.RevEnviar,
	EnviarRecusa: inbox.RecEnviar, ExecutarMesmo: inbox.RecExecutar, RecusarSemMsg: inbox.RecSemMsg,
	ObsRotulo: inbox.ObsRotulo, ObsDica: inbox.ObsDica, Copiar: "Copiar",
	ErroMantido: inbox.ErroMantidoTexto, ErroMantidoDescartar: inbox.ErroMantidoDescartar, MensagemRecusa: inbox.RecMensagem,
	NotaNumeracao: inbox.AlertaNumeracao, Sem: inbox.AlertaSemTrecho,
	Aprovar: inbox.CxAprovar, DescartarCaixa: inbox.CxDescartar, CancelarPedido: inbox.CancelarPedido, ConfirmaCancelar: inbox.ConfirmaCancelar,
}

type trechoView struct{ Onde, Texto string }

type achadoView struct {
	Nivel, Tom, Texto, Codigo string
	Alerta                    bool
	Trechos                   []trechoView
}

// editorView is the "Responder eu mesmo" of a panel: a text of the person that
// goes with via person, to the route Api.
type editorView struct {
	Titulo, Sub, Enviar, Api string
	Segredos                 segredosView
}

func editorDe(tarefa, rota, sub string) *editorView {
	return &editorView{Titulo: inbox.ResponderEuMesmo, Sub: sub, Enviar: inbox.RespEnviar, Api: "/api/tasks/" + tarefa + "/" + rota,
		Segredos: segredosView{Substituir: inbox.RevSubstituir}}
}

type aceiteView struct {
	Titulo, Sub, Tom, Resumo string
	Achados                  []achadoView
	TemAlertas, Numerada     bool
	Alto, Medio              int
	Digest                   string
	Auto                     bool // the default mode of the profile
	Responder                *editorView
}

type etapaView struct{ Texto, Estado string } // Estado: feita | atual | futura

// sessaoView is the box of the session of the agent: how to find it again.
type sessaoView struct{ Titulo, Texto, Nome string }

type trabalhoView struct {
	Titulo, Sub string
	Etapas      []etapaView
	Rodando     bool
	SemRascunho string
	Sessao      *sessaoView
}

// segredoView is a possible secret of a text under edition.
type segredoView struct {
	Indice int
	Rotulo string
}

// segredosView is the list of the possible secrets under a text; the page
// updates it while the person types (POST /api/segredos).
type segredosView struct {
	Itens      []segredoView
	Substituir string
}

type recusaView struct {
	Titulo, Veredito, Tom, Erro, Avaliado string
	Motivos                               []string
	Corpo                                 string
	Segredos                              segredosView
}

type rascunhoView struct {
	Titulo, Erro, Faixa, Sub string
	Corpo                    string
	Segredos                 segredosView
	Sessao                   *sessaoView
	Responder                *editorView
}

// caixaView is the message of my agent that waits for my approval.
type caixaView struct {
	Titulo, Sub, Corpo string
	Segredos           segredosView
	Responder          *editorView
}

type infoView struct {
	Titulo, Sub string
	Recusar     bool
	Cancelar    bool
	Contexto    *editorView // the answer to the context that the other side asked for
	Sessao      *sessaoView
}

type painelView struct {
	Tipo, Chave, Tarefa string
	T                   textosPainel
	Aceite              *aceiteView
	Trabalho            *trabalhoView
	Recusa              *recusaView
	Rascunho            *rascunhoView
	Caixa               *caixaView
	Info                *infoView
}

func segredosDe(texto string) segredosView {
	out := segredosView{Substituir: inbox.RevSubstituir}
	for i, f := range secrets.Scan(texto) {
		out.Itens = append(out.Itens, segredoView{i, rotuloSegredo(f)})
	}
	return out
}

// painelDe builds the panel of the request it. Without a request there is none.
func (w *Server) painelDe(it inbox.Pedido, dec inbox.Decisao, rev core.Review, digest string, me client.Agent, ctxIn inbox.Contexto, perfil home.Profile) painelView {
	p := painelView{Tipo: string(dec.Tipo), Chave: dec.Chave, T: tp}
	k := it.Task
	if k == nil {
		return p
	}
	p.Tarefa = k.ID
	switch dec.Tipo {
	case inbox.PainelAceite:
		p.Aceite = aceiteDe(rev, digest, perfil)
		p.Aceite.Responder = editorDe(k.ID, "responder", inbox.RespSubAceite)
	case inbox.PainelTrabalho:
		p.Trabalho = w.trabalhoDe(it, me, perfil)
	case inbox.PainelRecusa:
		p.Recusa = recusaDe(*it.Draft)
	case inbox.PainelRascunho:
		p.Rascunho = w.rascunhoDe(it, perfil)
		p.Rascunho.Responder = editorDe(k.ID, "responder", inbox.RespSubRascunho)
	case inbox.PainelFim:
		p.Info = w.fimDe(it, dec, perfil)
	case inbox.PainelCaixa:
		p.Caixa = caixaDe(it)
	default:
		p.Info = esperaDe(it, ctxIn)
	}
	return p
}

// aceiteDe is the pre-check with the report of the alerts: for each one its level,
// the spots where it matched and, on demand, the assessment of the evaluator.
func aceiteDe(rev core.Review, digest string, perfil home.Profile) *aceiteView {
	hi, med := precheck.Alerts(rev.Findings)
	v := &aceiteView{Titulo: inbox.PreTitulo, Sub: inbox.PreSub, Tom: "ok", Alto: hi, Medio: med, TemAlertas: hi+med > 0,
		Auto: perfil.DefaultMode == string(domain.Auto), Resumo: inbox.PreNenhum}
	switch total := hi + med; {
	case total == 1:
		v.Resumo = inbox.PreAlertaUm
	case total > 1:
		v.Resumo = fmt.Sprintf(inbox.PreAlertasFmt, total)
	}
	switch {
	case hi > 0:
		v.Tom = "ruim"
	case med > 0:
		v.Tom = "aviso"
	}
	v.Digest = digest // of the texts the pre-check read: the server compares it at the accept
	for _, f := range rev.Findings {
		nivel, tom := inbox.NivelTexto(f.Level)
		a := achadoView{Nivel: nivel, Tom: tomClasse(tom), Texto: inbox.TextoAchado(f), Codigo: f.Code,
			Alerta: f.Level == precheck.High || f.Level == precheck.Medium}
		if a.Alerta {
			for _, sp := range f.Spots {
				a.Trechos = append(a.Trechos, trechoView{Onde: inbox.Onde(sp.Part), Texto: umaLinha(sp.Snippet)})
				v.Numerada = v.Numerada || sp.Part > 0
			}
		}
		v.Achados = append(v.Achados, a)
	}
	return v
}

// caixaSessao is how to find the session that the agent opened: `claude -r` in
// the claude preset, only the name in the others. Nil when the run command of
// the profile does not use {session}.
func caixaSessao(it inbox.Pedido, perfil home.Profile) *sessaoView {
	si, ok := runner.RunSession(perfil, runner.Input{ThreadID: it.Thread.ID, TaskID: it.Task.ID, Title: it.Thread.Title, Requester: it.Task.Requester})
	if !ok {
		return nil
	}
	texto := umaLinha(si.Name)
	if si.Claude {
		texto = fmt.Sprintf(inbox.SessaoCaixaFmt, umaLinha(si.Workdir), texto)
	}
	return &sessaoView{Titulo: inbox.SessaoTitulo, Texto: texto, Nome: si.Name}
}

func (w *Server) trabalhoDe(it inbox.Pedido, me client.Agent, perfil home.Profile) *trabalhoView {
	v := &trabalhoView{Titulo: inbox.TrabTitulo, Sub: inbox.TrabModoManual, Rodando: it.Rodando, SemRascunho: inbox.SemRascunho}
	if it.Modo == domain.Auto {
		v.Sub = inbox.TrabModoAuto
	}
	workdir := perfil.Workdir
	if sp, err := runner.ResolveRun(perfil); err == nil {
		workdir = sp.Workdir
	}
	textos := []string{
		fmt.Sprintf(inbox.TrabEtapaAvalia, umaLinha(me.Role), umaLinha(strings.Join(me.Tags, ", "))),
		fmt.Sprintf(inbox.TrabEtapaExecuta, umaLinha(workdir)),
	}
	atual := 1
	if it.Fase == "eval" {
		atual = 0
	}
	for i, t := range textos {
		e := etapaView{Texto: t, Estado: "futura"}
		switch {
		case i < atual:
			e.Estado = "feita"
		case i == atual:
			e.Estado = "atual"
		}
		v.Etapas = append(v.Etapas, e)
	}
	v.Sessao = caixaSessao(it, perfil)
	return v
}

// recusaDe is the refusal that the evaluator suggests: verdict, error, reasons
// and model, and the text that the person may edit before it goes.
func recusaDe(dr home.Draft) *recusaView {
	v := &recusaView{Titulo: inbox.RecTitulo, Tom: "aviso", Veredito: inbox.RecFora, Avaliado: inbox.RecAvaliadoSem}
	switch {
	case dr.Error != "":
		v.Tom, v.Veredito = "ruim", inbox.RecFalhou
	case dr.Verdict == string(domain.Suspicious):
		v.Tom, v.Veredito = "ruim", inbox.RecSuspeito
	}
	if dr.Error != "" {
		v.Erro = umaLinha(dr.Error)
	}
	for _, r := range dr.Reasons {
		v.Motivos = append(v.Motivos, umaLinha(r))
	}
	if dr.EvalModel != "" {
		v.Avaliado = fmt.Sprintf(inbox.RecAvaliadoFmt, umaLinha(dr.EvalModel))
	}
	v.Corpo = cmp.Or(dr.Body, inbox.RecPadrao)
	v.Segredos = segredosDe(v.Corpo)
	return v
}

// rascunhoDe is the review of the answer (or of the question for more context).
func (w *Server) rascunhoDe(it inbox.Pedido, perfil home.Profile) *rascunhoView {
	dr := *it.Draft
	v := &rascunhoView{Titulo: inbox.RevTitulo}
	pergunta := dr.Kind == home.DraftInput
	if pergunta {
		v.Titulo = inbox.RevTituloCtx
	}
	v.Sessao = caixaSessao(it, perfil)
	if dr.Error != "" { // the local agent failed: there is no text to review
		v.Erro = inbox.RevErroAgente + ": " + umaLinha(dr.Error)
		return v
	}
	switch {
	case dr.Held == core.HeldSecret:
		v.Faixa = inbox.RevHeldSecret
	case dr.Held == core.HeldRounds:
		v.Faixa = fmt.Sprintf(inbox.RevHeldRoundsFmt, core.MaxAutoRounds)
	case pergunta:
		v.Sub = inbox.RevCtxSub
	case it.Modo != domain.Auto:
		v.Sub = inbox.RevManual
	}
	v.Corpo = dr.Body
	v.Segredos = segredosDe(dr.Body)
	return v
}

func (w *Server) fimDe(it inbox.Pedido, dec inbox.Decisao, perfil home.Profile) *infoView {
	if dec.EuExecutei {
		if cx := caixaSessao(it, perfil); cx != nil {
			return &infoView{Titulo: inbox.SessaoTitulo, Sessao: cx}
		}
		return &infoView{}
	}
	msg := map[domain.State]string{domain.Rejected: inbox.TermRecusado, domain.Failed: inbox.TermFalha,
		domain.Canceled: inbox.TermCancelado, domain.Expired: inbox.TermExpirou}[it.Task.State]
	return &infoView{Sub: msg}
}

// caixaDe is the message of my agent waiting for my approval: the text to
// review, the note that goes after it, and "Responder eu mesmo", which writes the
// context in its place.
func caixaDe(it inbox.Pedido) *caixaView {
	o, k := it.Outbox, it.Task
	sub := fmt.Sprintf(inbox.CxSubFmt, inbox.NomeCurto(it.Outro))
	switch o.Reason {
	case core.HeldSecret:
		sub = inbox.CxSegredo
	case core.HeldRounds:
		sub = fmt.Sprintf(inbox.CxRoundsFmt, core.MaxAutoRounds)
	}
	resp := inbox.RespSubComplemento // the outbox also holds the complement of a request not accepted yet
	if k.State == domain.InputRequired {
		resp = fmt.Sprintf(inbox.RespSubCtxFmt, inbox.NomeCurto(it.Outro))
	}
	return &caixaView{Titulo: inbox.CxTitulo, Sub: sub, Corpo: o.Body, Segredos: segredosDe(o.Body), Responder: editorDe(k.ID, "contexto", resp)}
}

// esperaDe is the wait for the other side (or for another agent of the group).
func esperaDe(it inbox.Pedido, ctxIn inbox.Contexto) *infoView {
	k := it.Task
	v := &infoView{Titulo: fmt.Sprintf(inbox.EspTitulo, it.Rotulo)}
	switch {
	case it.Assumido:
		v.Titulo, v.Sub = inbox.EstadoAssumido(ctxIn.RotuloDe(k.Assignee)), inbox.EspAssumido
	case !it.Enviado && k.State == domain.InputRequired:
		v.Sub = fmt.Sprintf(inbox.EspAssigneeCtxFmt, inbox.NomeCurto(it.Outro))
		v.Recusar = slices.Contains(k.Actions, domain.Reject)
	case !it.Enviado && k.State == domain.Submitted:
		v.Titulo, v.Sub = inbox.EstAguardaAceite, inbox.EspSemAcao
	case k.State == domain.Submitted:
		v.Sub = inbox.EspSubAceite
	default:
		v.Sub = fmt.Sprintf(inbox.EspSub, inbox.ModoPor(k.AssigneeMode))
	}
	if it.Enviado && k.State == domain.InputRequired && slices.Contains(k.Actions, domain.ProvideInput) {
		v.Contexto = editorDe(k.ID, "contexto", fmt.Sprintf(inbox.RespSubCtxFmt, inbox.NomeCurto(it.Outro)))
	}
	v.Cancelar = it.Enviado && slices.Contains(k.Actions, domain.Cancel)
	return v
}
