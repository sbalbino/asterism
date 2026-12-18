package web

import (
	"cmp"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"

	"asterism/internal/autostart"
	"asterism/internal/client"
	"asterism/internal/domain"
	"asterism/internal/home"
	"asterism/internal/inbox"
	"asterism/internal/runner"
)

// The profile: what the others see of the person and the agent (it goes to the
// server), and the local one (profile.json: workspace, the two commands of the
// agent, mode, guidance, time limit). The rules are in inbox: validation before anything is written, the warnings of
// protection, "Testar comando" (runner.Check: it shows what would run, and runs
// nothing) and the switches that are written at once. The page sends the whole
// form; the server answers what to show (see cadastro.go).

// perfilIn is the form of the profile, as the page sends it.
type perfilIn struct {
	Pessoa, Agente, Funcao, Tags string
	Workdir, Timeout, Orientacao string
	Modo                         string
	EvalPreset                   string `json:"eval_preset"`
	EvalModelo                   string `json:"eval_modelo"`
	EvalArgv                     string `json:"eval_argv"`
	EvalInput                    string `json:"eval_input"`
	EvalUltimo                   string `json:"eval_ultimo"`
	RunPreset                    string `json:"run_preset"`
	RunModelo                    string `json:"run_modelo"`
	RunArgv                      string `json:"run_argv"`
	RunInput                     string `json:"run_input"`
	RunSessao                    string `json:"run_sessao"`
	RunUltimo                    string `json:"run_ultimo"`
	Origem                       string // the field that changed (conferir)
}

var (
	valoresPreset = []string{"claude", "codex", "personalizado"}
	valoresInput  = []string{"stdin", "file", "arg"}
)

func (in perfilIn) secao(kind string) (inbox.SecaoCampos, string) {
	if kind == runner.KindEval {
		return inbox.SecaoCampos{Preset: inbox.IndiceDe(valoresPreset, in.EvalPreset), Modelo: in.EvalModelo, Argv: in.EvalArgv,
			Input: inbox.IndiceDe(valoresInput, in.EvalInput)}, in.EvalUltimo
	}
	return inbox.SecaoCampos{Preset: inbox.IndiceDe(valoresPreset, in.RunPreset), Modelo: in.RunModelo, Argv: in.RunArgv,
		Input: inbox.IndiceDe(valoresInput, in.RunInput), Sessao: in.RunSessao}, in.RunUltimo
}

// aplicar writes the two commands of the form on prof.
func (in perfilIn) aplicar(prof *home.Profile) {
	ev, _ := in.secao(runner.KindEval)
	ru, _ := in.secao(runner.KindRun)
	prof.Eval = inbox.SpecDe(runner.KindEval, ev, prof.Eval)
	prof.EvalModel = inbox.ModeloDaTela(ev.Modelo)
	prof.Run = inbox.SpecDe(runner.KindRun, ru, prof.Run)
}

// montar reads the form over the profile on disk, without losing what the page
// does not edit. The errors are by field; nothing is written.
func (w *Server) montar(in perfilIn) (home.Profile, map[string]string, error) {
	prof, err := w.h.LoadProfile()
	if err != nil {
		return prof, nil, err
	}
	e := map[string]string{}
	if wd := strings.TrimSpace(in.Workdir); wd != prof.Workdir && wd != "" {
		if _, err := inbox.CheckWorkspace(wd); err != nil {
			e["workdir"] = inbox.PerErroWorkdir
		}
	}
	prof.Workdir = strings.TrimSpace(in.Workdir)
	prof.Guidance = in.Orientacao
	prof.TimeoutMinutes = 0
	if s := strings.TrimSpace(in.Timeout); s != "" && s != "0" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 {
			e["timeout"] = inbox.PerErroTimeout
		} else {
			prof.TimeoutMinutes = n
		}
	}
	prof.DefaultMode = string(domain.Manual)
	if in.Modo == string(domain.Auto) {
		prof.DefaultMode = string(domain.Auto)
	}
	in.aplicar(&prof)
	return prof, e, nil
}

// validarComandos checks the two commands and puts the error of each in e.
func validarComandos(in perfilIn, prof home.Profile, e map[string]string) {
	for _, s := range []struct{ kind, nome string }{{runner.KindEval, inbox.PerAnalise}, {runner.KindRun, inbox.PerExecucao}} {
		c, _ := in.secao(s.kind)
		if err := inbox.ValidarSecao(s.kind, prof, c.Modelo); err != nil {
			e[s.kind] = fmt.Sprintf(inbox.PerErroComandoFmt, s.nome, err)
		}
	}
}

// saidasComandos are the warnings of protection of each command.
func saidasComandos(prof home.Profile, saidas map[string]string) {
	for _, kind := range []string{runner.KindEval, runner.KindRun} {
		saidas["avisos-"+kind] = strings.Join(inbox.AvisosSecao(kind, prof), "\n")
	}
}

// ---- the page ----

type opcao struct {
	Valor, Rotulo string
	Sel           bool
}

type secaoView struct {
	T                                                                    perfilTextos
	Kind, Titulo, Dica, ModeloDica, Preset, Modelo, Argv, Sessao, Ultimo string
	Presets, Inputs                                                      []opcao
	Sugestoes                                                            []string
	Custom, MostraSessao, TemSessao                                      bool
	Erro, Avisos                                                         string
}

type interruptor struct {
	Nome, Rotulo, Estado string
	Ligado               bool
	Proximo              string // "true" or "false": the value that the button sends
}

type perfilTextos struct {
	VoceTitulo, Pessoa, Agente, Id, Funcao, Tags, TagsDica                   string
	LocalTitulo, Workspace, WorkspaceDica, Timeout, TimeoutDica, ModoAceitar string
	ModoDica, Orientacao, Manual, Auto, Agente2, Modelo, Argv, ArgvDica      string
	Entrada, Sessao, SessaoDica, Testar, TesteDica, Salvar, SistemaTitulo    string
	Servidor, Impressao, Titulo                                              string
}

var textosPerfil = perfilTextos{
	inbox.PerVoceTitulo, inbox.PerPessoa, inbox.PerAgente, inbox.PerId, inbox.PerFuncao, inbox.PerTags, inbox.PerTagsDica,
	inbox.PerLocalTitulo, inbox.PerWorkspace, inbox.PerWorkspaceDica, inbox.PerTimeout, inbox.PerTimeoutDica, inbox.PerModoAceitar,
	inbox.PerModoDica, inbox.PerOrientacao, inbox.ModoManual, inbox.ModoAuto, inbox.PerAgenteCli, inbox.PerModelo, inbox.PerArgv, inbox.PerArgvDica,
	inbox.PerEntrada, inbox.PerSessao, inbox.PerSessaoDica, inbox.PerTestar, inbox.PerTesteDica, inbox.PerSalvar, inbox.PerSistemaTitulo,
	inbox.PerServidor, inbox.PerImpressao, inbox.NavPerfil,
}

func opcoes(rotulos, valores []string, atual int) []opcao {
	out := make([]opcao, len(valores))
	for i, v := range valores {
		out[i] = opcao{v, rotulos[i], i == atual}
	}
	return out
}

func (w *Server) secaoView(kind string, prof home.Profile) secaoView {
	titulo, dica, mdica, sugestoes := inbox.PerAnalise, inbox.PerAnaliseDica, inbox.PerModeloAnaliseDica, inbox.PerModelos[:]
	cs, modelo := prof.Eval, func(idx int) string {
		return inbox.ModeloParaTela(cmp.Or(prof.EvalModel, inbox.SpecModel(prof.Eval)), idx == 0)
	}
	if kind == runner.KindRun {
		titulo, dica, mdica, sugestoes = inbox.PerExecucao, inbox.PerExecucaoDica, inbox.PerModeloDica, inbox.PerModelosExecucao[:]
		cs, modelo = prof.Run, func(int) string { return inbox.SpecModel(prof.Run) }
	}
	c := inbox.CarregarSecao(cs, modelo)
	v := secaoView{T: textosPerfil, Kind: kind, Titulo: titulo, Dica: dica, ModeloDica: mdica, Preset: valoresPreset[c.Preset], Ultimo: valoresPreset[c.Preset],
		Modelo: c.Modelo, Argv: c.Argv, Sessao: c.Sessao, Sugestoes: sugestoes,
		Presets: opcoes(inbox.PerPresets[:], valoresPreset, c.Preset), Inputs: opcoes(inbox.PerEntradas[:], valoresInput, c.Input),
		Custom: c.Preset == inbox.PresetPersonalizado, TemSessao: kind == runner.KindRun, MostraSessao: c.Preset != inbox.PresetCodex}
	if err := inbox.ValidarSecao(kind, prof, c.Modelo); err != nil {
		v.Erro = fmt.Sprintf(inbox.PerErroComandoFmt, titulo, err)
	}
	v.Avisos = strings.Join(inbox.AvisosSecao(kind, prof), "\n")
	return v
}

// interruptores are the three switches that are written at once.
func (w *Server) interruptores(prof home.Profile) []interruptor {
	logon := false
	if on, err := autostart.Enabled(); err == nil {
		logon = on
	}
	mk := func(nome, rotulo string, ligado bool) interruptor {
		i := interruptor{Nome: nome, Rotulo: rotulo, Ligado: ligado, Estado: inbox.PerInterruptorF, Proximo: "true"}
		if ligado {
			i.Estado, i.Proximo = inbox.PerInterruptorO, "false"
		}
		return i
	}
	return []interruptor{mk("logon", inbox.PerLogon, logon), mk("som", inbox.PerSom, !prof.SoundOff), mk("desktop", inbox.PerAvisosSistema, !prof.DesktopOff)}
}

// subtitulo and dicaAgente are the two sentences of the card that depend on who I am.
func subtitulo(a client.Agent) string {
	return fmt.Sprintf(inbox.PerVoceSubFmt, inbox.Rotulo(a.PersonName, a.AgentName, a.Name))
}

func dicaAgente(a client.Agent) string {
	return fmt.Sprintf(inbox.PerAgenteDicaFmt, inbox.PrimeiroNome(a.PersonName))
}

// perfil is "/perfil".
func (w *Server) perfil(rw http.ResponseWriter, r *http.Request) {
	prof, err := w.h.LoadProfile()
	if err != nil {
		w.erro(rw, http.StatusInternalServerError, "Erro ao ler o estado local.", err.Error())
		return
	}
	me, err := w.s.Me(r.Context())
	if err != nil {
		w.falha(rw, err)
		return
	}
	servidor := umaLinha(w.s.ID.Server)
	if info, err := w.s.API.Info(r.Context()); err == nil { // with no answer, only the address
		tipo := inbox.LatAberto
		if info.Auth == "key" {
			tipo = inbox.LatChave
		}
		servidor += " · " + strings.ToLower(tipo)
	}
	w.render(rw, http.StatusOK, "perfil", w.topo("perfil", ""), struct {
		T                                          perfilTextos
		Subtitulo, DicaAgente, Servidor, Impressao string
		Pessoa, Agente, ID, Funcao, Tags           string
		Workdir, Timeout, Orientacao               string
		Auto                                       bool
		Eval, Run                                  secaoView
		Interruptores                              []interruptor
		TesteTitulo                                string
	}{textosPerfil, subtitulo(me), dicaAgente(me), servidor, inbox.Grupos8(w.s.ID.Fingerprint),
		me.PersonName, me.AgentName, umaLinha(me.Name), umaLinha(me.Role), strings.Join(me.Tags, ", "),
		prof.Workdir, strconv.Itoa(prof.TimeoutMinutes), prof.Guidance, prof.DefaultMode == string(domain.Auto),
		w.secaoView(runner.KindEval, prof), w.secaoView(runner.KindRun, prof), w.interruptores(prof), inbox.PerTestar})
}

// perfilConferir is POST /api/perfil/conferir: the form changed. It answers what
// the change does (a new preset fills the argv and the model), the error of each
// command and its warnings of protection, and writes nothing.
func (w *Server) perfilConferir(rw http.ResponseWriter, r *http.Request) {
	var in perfilIn
	if !lerJSON(rw, r, &in) {
		return
	}
	prof, err := w.h.LoadProfile()
	if err != nil {
		w.falhaJSON(rw, err)
		return
	}
	campos := map[string]any{}
	visivel := map[string]bool{}
	for _, kind := range []string{runner.KindEval, runner.KindRun} {
		c, ultimo := in.secao(kind)
		if in.Origem == kind+"_preset" {
			c.Argv, c.Modelo = inbox.PresetMudou(kind, c.Preset, inbox.IndiceDe(valoresPreset, ultimo), c.Argv, c.Modelo, prof.Command)
			campos[kind+"_argv"], campos[kind+"_modelo"], campos[kind+"_ultimo"] = c.Argv, c.Modelo, valoresPreset[c.Preset]
			if kind == runner.KindEval {
				in.EvalArgv, in.EvalModelo = c.Argv, c.Modelo
			} else {
				in.RunArgv, in.RunModelo = c.Argv, c.Modelo
			}
		}
		visivel["custom-"+kind] = c.Preset == inbox.PresetPersonalizado
		if kind == runner.KindRun {
			visivel["sessao-run"] = c.Preset != inbox.PresetCodex
		}
	}
	in.aplicar(&prof)
	e := map[string]string{}
	validarComandos(in, prof, e)
	saidas := map[string]string{"erro-eval": e[runner.KindEval], "erro-run": e[runner.KindRun]}
	saidasComandos(prof, saidas)
	writeJSON(rw, http.StatusOK, map[string]any{"campos": campos, "saidas": saidas, "visivel": visivel})
}

// perfilTestar is POST /api/perfil/testar: what the profile, as the page has it,
// would run. It is `asterism profile check` and runs nothing.
func (w *Server) perfilTestar(rw http.ResponseWriter, r *http.Request) {
	var in perfilIn
	if !lerJSON(rw, r, &in) {
		return
	}
	prof, e, err := w.montar(in)
	if err != nil {
		w.falhaJSON(rw, err)
		return
	}
	if e["timeout"] != "" {
		erros(rw, map[string]string{"timeout": e["timeout"]}, nil)
		return
	}
	texto := strings.TrimRight(runner.Check(prof, w.h.Dir).String(), "\n")
	writeJSON(rw, http.StatusOK, map[string]any{"saidas": map[string]string{"teste": texto}, "visivel": map[string]bool{"teste": true}})
}

// perfilSalvar is POST /api/perfil: it writes the agent on the server (person,
// agent, role, tags) and the local profile. Nothing is written if a field is invalid.
func (w *Server) perfilSalvar(rw http.ResponseWriter, r *http.Request) {
	var in perfilIn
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
	role := strings.TrimSpace(in.Funcao)
	if domain.Role(role) != nil {
		e["funcao"] = inbox.CadErroFuncao
	}
	tags, err := domain.Tags(inbox.SplitTags(in.Tags))
	if err != nil {
		e["tags"] = inbox.CadErroTags
	}
	prof, el, err := w.montar(in)
	if err != nil {
		w.falhaJSON(rw, err)
		return
	}
	for k, v := range el {
		e[k] = v
	}
	validarComandos(in, prof, e)
	if len(e) > 0 {
		saidas := map[string]string{"erro-eval": e[runner.KindEval], "erro-run": e[runner.KindRun]}
		erros(rw, e, map[string]any{"saidas": saidas})
		return
	}
	a, err := w.s.UpdateProfile(r.Context(), client.AgentPatch{PersonName: &pessoa, AgentName: &agente, Role: &role, Tags: &tags})
	if err != nil {
		w.falhaJSON(rw, err)
		return
	}
	if err := w.h.SaveProfile(prof); err != nil {
		w.falhaJSON(rw, err)
		return
	}
	w.nomeOk.Store(true)
	saidas := map[string]string{"subtitulo": subtitulo(a), "dica-agente": dicaAgente(a), "erro-eval": "", "erro-run": ""}
	saidasComandos(prof, saidas)
	writeJSON(rw, http.StatusOK, map[string]any{"ok": true, "aviso": inbox.PerSalvo, "saidas": saidas,
		"campos": map[string]any{"pessoa": a.PersonName, "agente": a.AgentName, "funcao": a.Role, "tags": strings.Join(a.Tags, ", ")}})
}

// perfilInterruptor is POST /api/perfil/interruptor: "logon", "som" or "desktop",
// written at once (without waiting for "Salvar").
func (w *Server) perfilInterruptor(rw http.ResponseWriter, r *http.Request) {
	var in struct {
		Nome   string
		Ligado bool
	}
	if !lerJSON(rw, r, &in) {
		return
	}
	switch in.Nome {
	case "som", "desktop":
		prof, err := w.h.LoadProfile()
		if err == nil {
			if in.Nome == "som" {
				prof.SoundOff = !in.Ligado
			} else {
				prof.DesktopOff = !in.Ligado
			}
			err = w.h.SaveProfile(prof)
		}
		if err != nil {
			w.falhaJSON(rw, err)
			return
		}
	case "logon":
		if err := w.logon(in.Ligado); err != nil {
			w.log.Warn("autostart", "err", err.Error())
			recusa(rw, http.StatusInternalServerError, inbox.PerLogonErro+": "+inbox.OneLine(err.Error()))
			return
		}
	default:
		recusa(rw, http.StatusBadRequest, msgSemInterr)
		return
	}
	writeJSON(rw, http.StatusOK, map[string]any{"ok": true})
}

// logon turns the start at logon on or off. The app runs with --hidden and keeps
// a non-default home through --home.
func (w *Server) logon(on bool) error {
	if !on {
		return autostart.Disable()
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	var extra []string
	if def, e := home.Resolve("", func(string) string { return "" }); e != nil || def.Dir != w.h.Dir {
		extra = []string{"--home", w.h.Dir}
	}
	return autostart.Enable(exe, extra)
}
