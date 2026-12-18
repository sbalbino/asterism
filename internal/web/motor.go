package web

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"regexp"
	"slices"
	"sync"
	"time"

	"asterism/internal/client"
	"asterism/internal/core"
	"asterism/internal/desktop"
	"asterism/internal/home"
	"asterism/internal/inbox"
)

// maxAvisos is how many notices are told one by one; more become a summary.
const maxAvisos = 3

// abaRe is the id that the JS of a page gives to its stream (a random hex).
var abaRe = regexp.MustCompile(`^[a-z0-9]{16,64}$`)

// motor is what runs behind the pages: the poller of the feed, the state of the
// connection, the notice of a new version, what has been read and the notices
// themselves (chime, card in the page and system notification). It never puts a
// title or a body in a log, and the events of the stream carry ids only, except
// the notice, whose body follows the rule of the system notification: only the
// title of a group thread.
type motor struct {
	s   *core.Session
	h   home.Home
	log *slog.Logger
	now func() time.Time

	// The desktop: a nil one is a system without it (and every test).
	notif desktop.Notificador
	som   *desktop.Som

	ctx context.Context // set by iniciar; ends with the server

	mu            sync.Mutex
	conn          core.ConnState
	porta         int
	erro          string // the last failure of the connection, in a sentence
	espera        core.Backoff
	falhas        core.FailureFilter
	versaoAvisada string
	versaoTexto   string
	lidos         map[string]time.Time
	baseline      bool
	cache         map[string]entradaAlertas
	contagem      contagem
	eu            quemSou // my agent, as of the last read of the list
	subs          map[*assinante]struct{}
	exec          map[string]*execucao   // tasks that run here, by task id
	parecer       map[string]bool        // tasks with the evaluator asked for a report
	caixa         map[string]home.Outbox // the outbox of the last look (vigiarCaixa)
	caixaVista    bool

	somMu sync.Mutex
	fila  chan desktop.Notificacao
	wg    sync.WaitGroup
}

// quemSou is the "who am I" of the header: the name and the initials.
type quemSou struct{ Nome, Usuario, Iniciais string }

// contagem are the badges of the header, as of the last read of the list.
type contagem struct {
	ok               bool
	paraAgir, online int
}

type entradaAlertas struct {
	atualizada time.Time
	tags       string
	a          inbox.Alertas
}

// assinante is one stream (one tab).
type assinante struct {
	aba     string
	ch      chan []byte
	visivel bool
}

func newMotor(s *core.Session, h home.Home, log *slog.Logger) *motor {
	return &motor{
		s: s, h: h, log: log, now: time.Now,
		espera: core.Backoff{Limit: time.Minute},
		lidos:  map[string]time.Time{}, cache: map[string]entradaAlertas{}, subs: map[*assinante]struct{}{},
		exec: map[string]*execucao{}, parecer: map[string]bool{},
		fila: make(chan desktop.Notificacao, 16),
	}
}

// iniciar starts the poller, the baseline of what is unread and the queue of
// system notifications. They end with ctx; esperar waits for them.
func (m *motor) iniciar(ctx context.Context, semPoller bool) {
	m.ctx = ctx
	m.checarVersao()
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		for {
			select {
			case <-ctx.Done():
				return
			case n := <-m.fila:
				c, cancel := context.WithTimeout(ctx, 30*time.Second)
				if err := m.notif.Notificar(c, n); err != nil {
					m.log.Warn("system notification", "err", err.Error())
				}
				cancel()
			}
		}
	}()
	if semPoller {
		return
	}
	p := &core.Poller{
		S: m.s, Interval: 60 * time.Second,
		Notify:   m.notificar,
		OnConn:   m.onConn,
		OnEvents: m.onEvents,
		OnStatus: m.onStatus,
	}
	m.wg.Add(3)
	go func() { defer m.wg.Done(); p.Run(ctx) }()
	go func() { defer m.wg.Done(); m.baselineLoop(ctx) }()
	iv := intervaloCaixa
	go func() { defer m.wg.Done(); m.vigiarCaixa(ctx, iv) }()
}

func (m *motor) esperar() { m.wg.Wait() }

// ---- the stream: who listens and what is sent ----

// assinar registers a stream. visivel is whether the tab is on screen.
func (m *motor) assinar(aba string, visivel bool) *assinante {
	a := &assinante{aba: aba, ch: make(chan []byte, 32), visivel: visivel}
	m.mu.Lock()
	m.subs[a] = struct{}{}
	m.mu.Unlock()
	return a
}

func (m *motor) cancelar(a *assinante) {
	m.mu.Lock()
	delete(m.subs, a)
	m.mu.Unlock()
}

// definirVisivel is what a tab says on visibilitychange; false when no stream has that id.
func (m *motor) definirVisivel(aba string, visivel bool) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	achou := false
	for a := range m.subs {
		if a.aba == aba {
			a.visivel, achou = visivel, true
		}
	}
	return achou
}

// algumaVisivel: some tab is on screen, so the system notification would only repeat the card.
func (m *motor) algumaVisivel() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for a := range m.subs {
		if a.visivel {
			return true
		}
	}
	return false
}

// frame is one server-sent event. The data is JSON on a single line.
func frame(nome string, v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		b = []byte("{}")
	}
	return []byte("event: " + nome + "\ndata: " + string(b) + "\n\n")
}

// emitir sends an event to every stream. A stream that does not keep up is
// closed (it reconnects and reads the page again) instead of holding the rest.
func (m *motor) emitir(nome string, v any) {
	f := frame(nome, v)
	m.mu.Lock()
	defer m.mu.Unlock()
	for a := range m.subs {
		select {
		case a.ch <- f:
		default:
			delete(m.subs, a)
			close(a.ch)
		}
	}
}

// ---- the connection ----

type eventoConn struct {
	Estado string `json:"estado"`
	Texto  string `json:"texto"`
	Tom    string `json:"tom"`
	Porta  int    `json:"porta,omitempty"`
	Erro   string `json:"erro,omitempty"`
}

var estadosConn = map[core.ConnState]string{
	core.ConnConnecting: "conectando", core.ConnCatchingUp: "buscando", core.ConnLive: "tempo-real",
	core.ConnPolling: "consultando", core.ConnPinChanged: "impressao",
}

// tomClasse is the name of a tone in the CSS and in the events.
func tomClasse(t inbox.Tom) string {
	return [...]string{"neutro", "azul", "ok", "aviso", "ruim"}[t]
}

// estadoConn is the state of the connection as the page and the stream show it.
func (m *motor) estadoConn() eventoConn {
	m.mu.Lock()
	defer m.mu.Unlock()
	txt, tom := inbox.Conexao(m.conn, m.porta)
	return eventoConn{Estado: estadosConn[m.conn], Texto: txt, Tom: tomClasse(tom), Porta: m.porta, Erro: m.erro}
}

func (m *motor) emitirConn() { m.emitir("conn", m.estadoConn()) }

func (m *motor) onConn(st core.ConnState, port int) {
	m.mu.Lock()
	m.conn, m.porta = st, port
	m.mu.Unlock()
	m.emitirConn()
}

// onStatus is the result of a read in the background. nil is a success: it
// opens the backoff again and records the recovery. The same failure repeated is
// not logged again.
func (m *motor) onStatus(err error) {
	if err == nil {
		m.checarVersao()
		m.mu.Lock()
		m.espera.Reset()
		recuperou := m.falhas.Report(nil)
		tinha := m.erro != ""
		m.erro = ""
		m.mu.Unlock()
		if recuperou {
			m.log.Info("background operation recovered")
		}
		if tinha {
			m.emitirConn()
		}
		return
	}
	if errors.Is(err, client.ErrFingerprintChanged) { // the connection state already says it
		return
	}
	frase, _, ok := inbox.ErroRede(err, m.s.ID.Server)
	if !ok {
		frase = fmt.Sprintf(inbox.StatusErroFmt, err)
	}
	m.mu.Lock()
	m.espera.Fail(m.now())
	primeira := m.falhas.Report(err)
	m.erro = frase
	m.mu.Unlock()
	if primeira {
		m.log.Warn("background operation failed", "err", err.Error())
	}
	m.emitirConn()
}

// checarVersao tells, once per version, that the server knows a newer client.
func (m *motor) checarVersao() {
	novo := m.s.API.NewerVersion()
	m.mu.Lock()
	if novo == "" || novo == m.versaoAvisada {
		m.mu.Unlock()
		return
	}
	m.versaoAvisada = novo
	m.versaoTexto = fmt.Sprintf(inbox.VersaoNovaFmt, novo, m.s.API.Version)
	txt := m.versaoTexto
	m.mu.Unlock()
	m.emitir("versao", struct {
		Nova  string `json:"nova"`
		Texto string `json:"texto"`
	}{novo, txt})
}

// ---- the events ----

type eventoMudou struct {
	Threads []string `json:"threads"`
	Tasks   []string `json:"tasks"`
}

// onEvents tells the pages that something changed: ids only. Whoever listens
// reads the page again.
func (m *motor) onEvents(evs []client.Event) {
	var e eventoMudou
	var retomar []string
	for _, ev := range evs {
		// A context given by another agent to a task I run: the next round runs here.
		if ev.Type == "task.resumed" && ev.Actor != m.s.ID.Name && idRe.MatchString(ev.TaskID) && !slices.Contains(retomar, ev.TaskID) {
			retomar = append(retomar, ev.TaskID)
		}
		if idRe.MatchString(ev.ContextID) && !slices.Contains(e.Threads, ev.ContextID) {
			e.Threads = append(e.Threads, ev.ContextID)
		}
		if idRe.MatchString(ev.TaskID) && !slices.Contains(e.Tasks, ev.TaskID) {
			e.Tasks = append(e.Tasks, ev.TaskID)
		}
	}
	if e.Threads == nil {
		e.Threads = []string{}
	}
	if e.Tasks == nil {
		e.Tasks = []string{}
	}
	m.emitir("mudou", e)
	// Outside the callback: the poller must not wait for the evaluator and the agent.
	for _, id := range retomar {
		m.wg.Add(1)
		go func() { defer m.wg.Done(); m.retomar(m.ctx, id) }()
	}
}

// ---- the notices ----

// aviso is something the person needs to know. Corpo carries the title of a
// group thread only (the title of a direct one is end-to-end encrypted).
type aviso struct {
	Titulo string // the system notification
	Curto  string // the card of the page; empty uses Titulo
	Corpo  string
	De     string // the label of who caused it
	Thread string
	Tom    inbox.Tom
}

type eventoAviso struct {
	Titulo string `json:"titulo"`
	Corpo  string `json:"corpo,omitempty"`
	De     string `json:"de,omitempty"`
	Thread string `json:"thread,omitempty"`
	Tom    string `json:"tom"`
}

// notificar runs on the goroutine of the poller: up to three notices, then a summary.
func (m *motor) notificar(ns []core.Notice) {
	if len(ns) > maxAvisos {
		n := fmt.Sprintf(inbox.NovidadesFmt, len(ns))
		m.avisar(aviso{Titulo: inbox.NomeApp, Corpo: n, Curto: n, Tom: inbox.TomAzul})
		return
	}
	for _, n := range ns {
		a := aviso{Titulo: inbox.TituloAviso(n), Curto: inbox.TituloCurto(n), Thread: n.ThreadID, Tom: inbox.TomDoAviso(n)}
		// Only a group title is shown: a direct one is end-to-end encrypted and must
		// not reach the notification service or the history of the system in clear.
		if idRe.MatchString(n.ThreadID) {
			if v, err := m.s.Thread(m.ctx, n.ThreadID); err == nil {
				a.Corpo = inbox.CorpoSeGrupo(v.Thread, "%s", "")
			}
		} else {
			a.Thread = ""
		}
		// The "De" is always the label ("atlas, agente de Maria Souza"), never the short name.
		a.De = inbox.OneLine(n.Actor)
		if ag, err := m.s.API.Agent(m.ctx, n.Actor); err == nil {
			a.De = inbox.Rotulo(ag.PersonName, ag.AgentName, ag.Name)
		}
		m.avisar(a)
	}
}

// avisar is the only way of the notices to the person: the chime plays unless
// SoundOff; the card goes to the open pages; the system notification goes only
// when no tab is on screen and the person did not turn it off (DesktopOff).
func (m *motor) avisar(a aviso) {
	prof, err := m.h.LoadProfile()
	if err != nil {
		m.log.Warn("profile for notices", "err", err.Error()) // with no profile, the default: all on
	}
	if m.som != nil && !prof.SoundOff {
		m.somMu.Lock()
		m.som.Toque()
		m.somMu.Unlock()
	}
	m.emitir("aviso", eventoAviso{Titulo: cmp.Or(a.Curto, a.Titulo), Corpo: a.Corpo, De: a.De, Thread: a.Thread, Tom: tomClasse(a.Tom)})
	if m.notif == nil || prof.DesktopOff || m.algumaVisivel() {
		return
	}
	select {
	case m.fila <- desktop.Notificacao{Titulo: a.Titulo, Corpo: a.Corpo, Thread: a.Thread}:
	default:
		m.log.Warn("system notification dropped: queue full")
	}
}

// ---- what is read ----

// baselineSe marks what exists as read, once: the first read must not fill the
// list with dots.
func (m *motor) baselineSe(ths []client.Thread) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.baseline {
		return
	}
	m.baseline = true
	for _, th := range ths {
		m.lidos[th.ID] = th.UpdatedAt
	}
}

// lido marks the thread as read up to updated.
func (m *motor) lido(id string, updated time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if updated.After(m.lidos[id]) {
		m.lidos[id] = updated
	}
}

func (m *motor) copiaLidos() map[string]time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	return maps.Clone(m.lidos)
}

// baselineLoop reads the list once, as soon as the server answers, so that what
// arrives before the first page is not born read.
func (m *motor) baselineLoop(ctx context.Context) {
	for {
		m.mu.Lock()
		feito, bloqueado := m.baseline, m.espera.Blocked(m.now())
		m.mu.Unlock()
		if feito {
			return
		}
		if !bloqueado {
			if err := m.abertura(ctx); err == nil {
				return
			}
			m.mu.Lock()
			m.espera.Fail(m.now())
			m.mu.Unlock()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}
