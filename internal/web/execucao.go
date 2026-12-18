package web

import (
	"context"
	"errors"
	"slices"
	"time"

	"asterism/internal/client"
	"asterism/internal/core"
	"asterism/internal/domain"
	"asterism/internal/home"
	"asterism/internal/inbox"
	"asterism/internal/runner"
)

// execucao is a task that runs here: the evaluator and the local agent. There
// is one per task; Interromper cancels its context.
type execucao struct {
	cancel context.CancelFunc
	fase   string // "eval" or "run"
}

var (
	errEmAndamento  = errors.New(msgEmAndamento)
	errSemDiretorio = errors.New(inbox.SemDiretorio)
)

// fases is what the inbox needs of the executions: task -> phase.
func (m *motor) fases() map[string]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]string, len(m.exec))
	for id, ex := range m.exec {
		out[id] = ex.fase
	}
	return out
}

func (m *motor) rodando(taskID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.exec[taskID]
	return ok
}

// interromper cancels the execution of the task; false when none runs.
func (m *motor) interromper(taskID string) bool {
	m.mu.Lock()
	ex, ok := m.exec[taskID]
	m.mu.Unlock()
	if ok {
		ex.cancel()
	}
	return ok
}

// mudou tells the pages that something of the thread and of the task changed.
func (m *motor) mudou(thread, task string) {
	e := eventoMudou{Threads: []string{}, Tasks: []string{}}
	if idRe.MatchString(thread) {
		e.Threads = append(e.Threads, thread)
	}
	if idRe.MatchString(task) {
		e.Tasks = append(e.Tasks, task)
	}
	m.emitir("mudou", e)
}

// rodar accepts (when accept is not nil) and runs the task k in the
// background: the evaluator, the local agent and, in auto mode, the send. It
// needs a workdir in the profile, and there is one execution per task. The
// accept is made here, before returning, so that its failure reaches whoever
// asked; the rest goes on in a goroutine, with the phases told by the stream.
// A failure of the run itself (not of the accept) reaches the pages as a notice.
func (m *motor) rodar(k client.Task, accept *core.AcceptIn, pular bool) error {
	// Does not claim (nor run) a task this computer cannot execute.
	prof, err := m.h.LoadProfile()
	if err != nil {
		return err
	}
	if runner.RunWorkdir(prof) == "" {
		return errSemDiretorio
	}
	if m.ctx == nil || m.ctx.Err() != nil {
		return errors.New(msgEncerrando)
	}
	ctx, cancel := context.WithCancel(m.ctx)
	ex := &execucao{cancel: cancel, fase: "eval"}
	if pular {
		ex.fase = "run"
	}
	m.mu.Lock()
	if _, ok := m.exec[k.ID]; ok {
		m.mu.Unlock()
		cancel()
		return errEmAndamento
	}
	m.exec[k.ID] = ex
	m.mu.Unlock()
	if accept != nil {
		if _, err := m.s.AcceptWith(ctx, k.ID, *accept); err != nil {
			m.libera(k.ID, ex)
			return err // the task goes on waiting for the accept
		}
	}
	m.mudou(k.ContextID, k.ID)
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		out, err := m.s.Process(ctx, k.ID, pular, func(fase string) {
			m.mu.Lock()
			if m.exec[k.ID] == ex {
				ex.fase = fase
			}
			m.mu.Unlock()
			m.mudou(k.ContextID, k.ID)
		})
		interrompido := ctx.Err() != nil
		m.libera(k.ID, ex)
		switch {
		case err != nil && !interrompido:
			m.log.Warn("run failed", "err", err.Error())
			m.falhou(k, err)
		case err == nil:
			m.resultado(k, out)
		}
		m.mudou(k.ContextID, k.ID)
	}()
	return nil
}

// libera drops the execution ex of the task, if it is still the registered one.
func (m *motor) libera(taskID string, ex *execucao) {
	m.mu.Lock()
	if m.exec[taskID] == ex {
		delete(m.exec, taskID)
	}
	m.mu.Unlock()
	ex.cancel()
}

// meuRotulo is how my agent shows as the "De" of a notice about what it did.
func (m *motor) meuRotulo() string {
	me, err := m.s.Me(m.ctx)
	if err != nil {
		return inbox.OneLine(m.s.ID.Name)
	}
	return inbox.Rotulo(me.PersonName, me.AgentName, me.Name)
}

// avisoLocal is a notice about what my agent did: the "De" is me. Corpo is
// the title of a group thread only.
func (m *motor) avisoLocal(titulo, corpo, thread string, tom inbox.Tom) aviso {
	return aviso{Titulo: titulo, Corpo: corpo, Thread: thread, Tom: tom, De: m.meuRotulo()}
}

// threadDe reads the thread of the task k, for the notices (a failure is not told).
func (m *motor) threadDe(k client.Task) client.Thread {
	v, err := m.s.Thread(m.ctx, k.ContextID)
	if err != nil {
		return client.Thread{ID: k.ContextID}
	}
	return v.Thread
}

// resultado tells what the run did. Held is empty also in the refusal by
// verdict (Process returns before the send): the draft is what says.
//   - sent by itself: a card;
//   - refusal suggested by the evaluator: a notice (card and system);
//   - "secret" or "rounds": a notice that the send was paused;
//   - "manual": nothing, the review is waiting in the page.
func (m *motor) resultado(k client.Task, out core.Outcome) {
	switch {
	case out.Sent:
		m.emitir("aviso", eventoAviso{Titulo: inbox.AvisoAuto, De: m.meuRotulo(), Thread: k.ContextID, Tom: tomClasse(inbox.TomOk)})
	case out.Draft != nil && out.Draft.Kind == home.DraftRefusal:
		th := m.threadDe(k)
		m.avisar(m.avisoLocal(inbox.NatSugereRecusa, inbox.CorpoSeGrupo(th, "%s", ""), th.ID, inbox.TomAviso))
	case out.Held == core.HeldSecret:
		th := m.threadDe(k)
		m.avisar(m.avisoLocal(inbox.NatPausado, inbox.CorpoSeGrupo(th, inbox.NatPausadoGrupoFmt, inbox.NatPausadoDireta), th.ID, inbox.TomAviso))
	case out.Held == core.HeldRounds:
		th := m.threadDe(k)
		m.avisar(m.avisoLocal(inbox.NatPausado, inbox.CorpoSeGrupo(th, inbox.NatPausadoRoundsFmt, inbox.NatPausadoRoundsDireta), th.ID, inbox.TomAviso))
	}
}

// falhou tells that the run of k failed (a failure the person must see).
func (m *motor) falhou(k client.Task, err error) {
	m.emitir("aviso", eventoAviso{Titulo: inbox.ExecFalhou, Corpo: inbox.OneLine(err.Error()), De: m.meuRotulo(), Thread: k.ContextID, Tom: tomClasse(inbox.TomRuim)})
}

// retomar runs the new round of a task of mine that went back to working
// (another agent gave the context it asked for). It does nothing when the task
// is already running, has a draft waiting for review (a repeated event) or was
// accepted with no local agent (the CLI, the MCP).
func (m *motor) retomar(ctx context.Context, taskID string) {
	if m.rodando(taskID) {
		return
	}
	k, err := m.s.API.Task(ctx, taskID)
	if err != nil || k.Assignee != m.s.ID.Name || k.State != domain.Working || m.rodando(taskID) {
		return
	}
	if _, err := m.h.LoadDraft(taskID); err == nil {
		return
	}
	if m.h.NoAgent(taskID) {
		return
	}
	if err := m.rodar(k, nil, false); err != nil && !errors.Is(err, errEmAndamento) {
		m.log.Warn("resume failed", "err", err.Error())
		m.falhou(k, err)
	}
}

// paradas are the tasks that I run, working, with no draft, whose last message
// is a context from another agent: the round that the event task.resumed would
// have started.
func (m *motor) paradas(ctx context.Context, ts []client.Task, drafts map[string]home.Draft) []string {
	me := m.s.ID.Name
	var ids []string
	for _, k := range ts {
		if _, ok := drafts[k.ID]; ok || k.State != domain.Working || k.Assignee != me {
			continue
		}
		v, err := m.s.Thread(ctx, k.ContextID)
		if err != nil {
			continue
		}
		var ultima *client.Message
		for i, msg := range v.Messages {
			if msg.TaskID == k.ID {
				ultima = &v.Messages[i]
			}
		}
		if ultima != nil && ultima.Kind == domain.Context && ultima.Sender != me {
			ids = append(ids, k.ID)
		}
	}
	return ids
}

// abertura is the first read of the list: what is read from now on, the badges
// and what stayed stopped while this process was closed (a continuation that
// the event would have started).
func (m *motor) abertura(ctx context.Context) error {
	d, _, err := m.carregar(ctx)
	if err != nil {
		return err
	}
	m.baselineSe(d.threads)
	m.guardarContagem(inbox.ParaAgir(m.contexto(d, "").Pedidos(d.threads, d.tasks)), d.agentes)
	for _, id := range m.paradas(ctx, d.todas, d.drafts) {
		m.retomar(ctx, id)
	}
	return nil
}

// intervaloCaixa is how often the outbox is looked at: the CLI writes to it
// from outside this process.
var intervaloCaixa = 3 * time.Second

// vigiarCaixa looks at the outbox every intervalo until ctx ends.
func (m *motor) vigiarCaixa(ctx context.Context, intervalo time.Duration) {
	t := time.NewTicker(intervalo)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if lista, err := m.h.ListOutbox(); err == nil {
				m.caixaMudou(lista)
			}
		}
	}
}

// caixaMudou compares the outbox with the one of the last look. The first look
// only sets the base. A change tells the pages (ids only); an entry that is new
// also tells that my agent wants to answer.
func (m *motor) caixaMudou(lista []home.Outbox) {
	cur := map[string]home.Outbox{}
	for _, o := range lista {
		cur[o.TaskID+"@"+o.CreatedAt.Format(time.RFC3339Nano)] = o
	}
	m.mu.Lock()
	antes, vista := m.caixa, m.caixaVista
	m.caixa, m.caixaVista = cur, true
	m.mu.Unlock()
	if !vista {
		return
	}
	var novos []home.Outbox
	e := eventoMudou{Threads: []string{}, Tasks: []string{}}
	marca := func(o home.Outbox) {
		if idRe.MatchString(o.ThreadID) && !slices.Contains(e.Threads, o.ThreadID) {
			e.Threads = append(e.Threads, o.ThreadID)
		}
		if idRe.MatchString(o.TaskID) && !slices.Contains(e.Tasks, o.TaskID) {
			e.Tasks = append(e.Tasks, o.TaskID)
		}
	}
	for k, o := range cur {
		if _, ok := antes[k]; !ok {
			marca(o)
			novos = append(novos, o)
		}
	}
	for k, o := range antes {
		if _, ok := cur[k]; !ok {
			marca(o)
		}
	}
	if len(e.Threads) == 0 && len(e.Tasks) == 0 {
		return
	}
	m.emitir("mudou", e)
	slices.SortFunc(novos, func(a, b home.Outbox) int { return a.CreatedAt.Compare(b.CreatedAt) })
	for _, o := range novos {
		var th client.Thread
		if v, err := m.s.Thread(m.ctx, o.ThreadID); err == nil {
			th = v.Thread
		}
		m.avisar(m.avisoLocal(inbox.NatQuerResponder, inbox.CorpoSeGrupo(th, inbox.NatQuerResponderGrupoFmt, ""), o.ThreadID, inbox.TomAzul))
	}
}
