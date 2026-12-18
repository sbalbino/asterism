package web

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"asterism/internal/client"
	"asterism/internal/core"
	"asterism/internal/domain"
	"asterism/internal/home"
	"asterism/internal/inbox"
	"asterism/internal/precheck"
)

// dados is what a read of the list brings at once.
type dados struct {
	threads []client.Thread
	tasks   map[string]client.Task // the current task of each thread
	todas   []client.Task          // every task read, for what is stopped at the opening
	agentes map[string]client.Agent
	drafts  map[string]home.Draft  // by task
	outbox  map[string]home.Outbox // by task
	perfil  home.Profile
	alertas map[string]inbox.Alertas // by thread, in received requests that wait for acceptance
}

// carregar reads the 500 newest threads and tasks, the agents, the drafts and the
// outbox of the home, the profile and, for each received request that waits for
// acceptance, the count of the pre-check (cached while the thread and my tags
// do not change). It also returns my agent.
func (m *motor) carregar(ctx context.Context) (dados, client.Agent, error) {
	s := m.s
	var d dados
	me, err := s.Me(ctx)
	if err != nil {
		return d, me, err
	}
	m.mu.Lock()
	m.eu = quemSou{inbox.Rotulo(me.PersonName, me.AgentName, me.Name), inbox.OneLine(me.Name), inbox.Iniciais(cmp.Or(me.PersonName, me.Name))}
	m.mu.Unlock()
	if err = m.lerPedidos(ctx, &d); err != nil {
		return d, me, err
	}
	if d.agentes, err = m.agentes(ctx); err != nil {
		return d, me, err
	}
	if err = m.locais(&d); err != nil {
		return d, me, err
	}
	d.alertas = map[string]inbox.Alertas{}
	chave := strings.Join(me.Tags, "\x00")
	for _, th := range d.threads {
		k, ok := d.tasks[th.ID]
		if !ok || k.Requester == s.ID.Name || k.State != domain.Submitted || !slices.Contains(k.Actions, domain.Accept) {
			continue
		}
		if a, ok := m.alertasEmCache(th.ID, th, chave); ok {
			d.alertas[th.ID] = a
			continue
		}
		v, err := s.Thread(ctx, th.ID)
		if err != nil {
			continue // with no count, the line just has no seal
		}
		hi, med := precheck.Alerts(core.PrecheckRequest(v, k, s.ID.Name, me.Tags))
		a := inbox.Alertas{Alto: hi, Medio: med}
		m.guardarAlertas(th.ID, th, chave, a)
		d.alertas[th.ID] = a
	}
	return d, me, nil
}

// lerPedidos fills the threads, the task that stands for each one and every task read.
func (m *motor) lerPedidos(ctx context.Context, d *dados) (err error) {
	if d.threads, err = m.s.Threads(ctx, 500); err != nil {
		return err
	}
	ts, err := m.s.Tasks(ctx, "", false, 500)
	if err != nil {
		return err
	}
	d.todas = ts
	por := map[string][]client.Task{}
	for _, t := range ts {
		por[t.ContextID] = append(por[t.ContextID], t)
	}
	d.tasks = map[string]client.Task{}
	for id, l := range por {
		if k, ok := core.CurrentTask(l); ok {
			d.tasks[id] = k
		}
	}
	return nil
}

// alertasDoCache fills the count of the pre-check only from what is already
// cached: it never asks the server.
func (m *motor) alertasDoCache(d dados, tags []string) map[string]inbox.Alertas {
	out := map[string]inbox.Alertas{}
	chave := strings.Join(tags, "\x00")
	for _, th := range d.threads {
		k, ok := d.tasks[th.ID]
		if !ok || k.Requester == m.s.ID.Name || k.State != domain.Submitted || !slices.Contains(k.Actions, domain.Accept) {
			continue
		}
		if a, ok := m.alertasEmCache(th.ID, th, chave); ok {
			out[th.ID] = a
		}
	}
	return out
}

func (m *motor) agentes(ctx context.Context) (map[string]client.Agent, error) {
	ags, err := m.s.Agents(ctx, "", nil)
	if err != nil {
		return nil, err
	}
	out := make(map[string]client.Agent, len(ags))
	for _, a := range ags {
		out[a.Name] = a
	}
	return out, nil
}

// locais fills drafts, outbox and profile: what lives in the home, also what the CLI wrote.
func (m *motor) locais(d *dados) error {
	drafts, err := m.h.ListDrafts()
	if err != nil {
		return err
	}
	d.drafts = map[string]home.Draft{}
	for _, x := range drafts {
		d.drafts[x.TaskID] = x
	}
	outbox, err := m.h.ListOutbox()
	if err != nil {
		return err
	}
	d.outbox = map[string]home.Outbox{}
	for _, o := range outbox {
		d.outbox[o.TaskID] = o
	}
	d.perfil, err = m.h.LoadProfile()
	return err
}

func (m *motor) alertasEmCache(id string, th client.Thread, tags string) (inbox.Alertas, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.cache[id]
	if !ok || !e.atualizada.Equal(th.UpdatedAt) || e.tags != tags {
		return inbox.Alertas{}, false
	}
	return e.a, true
}

func (m *motor) guardarAlertas(id string, th client.Thread, tags string, a inbox.Alertas) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cache[id] = entradaAlertas{th.UpdatedAt, tags, a}
}

// contexto is what the inbox needs to decide the lines. sel is the open thread.
func (m *motor) contexto(d dados, sel string) inbox.Contexto {
	return inbox.Contexto{Eu: m.s.ID.Name, Agentes: d.agentes, Drafts: d.drafts, Outbox: d.outbox,
		Alertas: d.alertas, Rodando: m.fases(), Selecionada: sel, Lidos: m.copiaLidos()}
}

// guardarContagem keeps the badges of the header.
func (m *motor) guardarContagem(paraAgir int, agentes map[string]client.Agent) {
	online := 0
	for _, a := range agentes {
		if a.Online && a.Name != m.s.ID.Name {
			online++
		}
	}
	m.mu.Lock()
	m.contagem = contagem{true, paraAgir, online}
	m.mu.Unlock()
}

// guardarOnline keeps the "online" badge of the header after a read of the agents.
func (m *motor) guardarOnline(as []client.Agent) {
	online := 0
	for _, a := range as {
		if a.Online && a.Name != m.s.ID.Name {
			online++
		}
	}
	m.mu.Lock()
	if m.contagem.ok {
		m.contagem.online = online
	}
	m.mu.Unlock()
}
