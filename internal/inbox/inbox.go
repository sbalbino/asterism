// Package inbox são as regras da caixa de pedidos: o que se mostra de uma
// thread e da sua task (estado, rótulos, filtros, quem age), que painel a
// situação pede, os textos dos achados da pré-avaliação, o das notificações e
// o dos erros de rede. É Go puro, sem interface: a regra mora aqui e a interface web
// (internal/web) só a chama.
package inbox

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"asterism/internal/client"
	"asterism/internal/core"
	"asterism/internal/domain"
	"asterism/internal/home"
)

// Tom é a cor semântica de um estado; a interface escolhe as cores.
type Tom int

const (
	TomNeutro Tom = iota
	TomAzul
	TomOk
	TomAviso
	TomRuim
)

// Os filtros da lista, na ordem de Filtros.
const (
	FiltroTodos = iota
	FiltroAgir
	FiltroRecebidos
	FiltroEnviados
	FiltroArquivadas // só as arquivadas; os outros filtros as escondem
)

// Alertas é a contagem da pré-avaliação.
type Alertas struct{ Alto, Medio int }

// Total é a soma dos alertas alto e médio.
func (a Alertas) Total() int { return a.Alto + a.Medio }

// Pedido é uma linha da lista: a thread, a task que importa nela e tudo que o
// cartão e o detalhe mostram, já decidido.
type Pedido struct {
	Thread    client.Thread
	Task      *client.Task // nil: thread sem pedido (threads antigas)
	Enviado   bool         // fui eu quem pediu
	Outro     client.Agent // o agente do outro lado (só o nome, se não for conhecido)
	Rotulo    string       // o rótulo do outro lado, ou "#tag" se ninguém aceitou ainda
	Quem      string       // "De <rótulo>" ou "Para <rótulo | #tag>"
	Estado    string
	Tom       Tom
	Alertas   *Alertas // só em pedido recebido que espera aceite
	Draft     *home.Draft
	Outbox    *home.Outbox
	Fase      string // "eval" ou "run" enquanto roda aqui
	Rodando   bool
	Modo      domain.Mode // o meu modo, enquanto o pedido não terminou
	Agir      bool        // espera uma ação minha
	Assumido  bool        // pedido de grupo que outro membro aceitou: só acompanho
	Naolido   bool
	Arquivado bool // arquivado por mim e sem nada novo desde então
	Busca     string
}

// Contexto é o que NovoPedido precisa saber além da thread e da task.
type Contexto struct {
	Eu          string                  // o identificador do meu agente
	Agentes     map[string]client.Agent // por nome
	Drafts      map[string]home.Draft   // por task
	Outbox      map[string]home.Outbox  // por task
	Alertas     map[string]Alertas      // por thread
	Rodando     map[string]string       // tasks que executo aqui -> fase ("eval", "run" ou "")
	Selecionada string                  // a thread aberta
	Lidos       map[string]time.Time    // por thread: até quando já li
}

// OneLine faz o texto de outra pessoa caber numa linha, sem caracteres de controle.
func OneLine(s string) string {
	b := []rune(s)
	for i, r := range b {
		if r < 0x20 || r == 0x7f {
			b[i] = ' '
		}
	}
	return string(b)
}

// Rotulo é como os colegas veem alguém: "atlas, agente de Maria Souza" ou
// "agente de Maria Souza". Sem o nome da pessoa (cadastro antigo), vale o identificador.
func Rotulo(personName, agentName, name string) string {
	if personName == "" {
		return OneLine(name)
	}
	if agentName != "" {
		return fmt.Sprintf(AgenteDeFmt, OneLine(agentName), OneLine(personName))
	}
	return fmt.Sprintf(AgenteDe, OneLine(personName))
}

// NomeCurto é como se chama o outro lado em frases: o agente, ou a pessoa.
func NomeCurto(a client.Agent) string {
	return cmp.Or(OneLine(a.AgentName), OneLine(a.PersonName), OneLine(a.Name))
}

// RotuloDe é o rótulo de um agente, ou só o identificador quando ele não está
// na lista de agentes.
func (c Contexto) RotuloDe(name string) string {
	a, ok := c.Agentes[name]
	if !ok {
		return OneLine(name)
	}
	return Rotulo(a.PersonName, a.AgentName, a.Name)
}

// Situacao é o texto e o tom do estado de um pedido. agente é o nome curto do
// outro lado. fase é a etapa em curso aqui, se houver.
func Situacao(enviado bool, k client.Task, d *home.Draft, o *home.Outbox, fase, agente string) (string, Tom) {
	switch k.State {
	case domain.Completed:
		return EstRespondido, TomOk
	case domain.Rejected:
		return EstRecusado, TomNeutro
	case domain.Canceled:
		return EstCancelado, TomNeutro
	case domain.Failed:
		return EstFalhou, TomRuim
	case domain.Expired:
		return EstExpirou, TomNeutro
	}
	if enviado {
		switch {
		case o != nil:
			return EstAprovacao, TomAviso
		case k.State == domain.InputRequired:
			return EstAguardaCtx, TomAzul
		}
		return fmt.Sprintf(EstAguardandoFmt, cmp.Or(agente, EstAgente)), TomNeutro
	}
	switch k.State {
	case domain.Submitted:
		if !slices.Contains(k.Actions, domain.Accept) {
			return EstAguardaAceite, TomNeutro // outro agente do grupo é quem aceita
		}
		return EstAguardaAceite, TomAzul
	case domain.InputRequired:
		return EstAguardandoCtx, TomAzul
	}
	switch {
	case d == nil && fase == "eval":
		return EstAvaliando, TomAzul
	case d == nil:
		return EstExecutando, TomAzul
	case d.Kind == home.DraftRefusal:
		return EstSugereRecusa, TomAviso
	case d.Held == core.HeldSecret:
		return EstRevSegredo, TomRuim
	}
	return EstRevisao, TomAzul
}

// EstadoAssumido é o estado de um pedido de grupo que outro membro aceitou.
func EstadoAssumido(rotulo string) string { return fmt.Sprintf(EstAssumidoFmt, rotulo) }

// NovoPedido decide tudo o que se mostra de uma thread e da sua task.
func (c Contexto) NovoPedido(th client.Thread, k *client.Task) Pedido {
	me := c.Eu
	it := Pedido{Thread: th, Task: k}
	var outro string
	if k != nil {
		it.Enviado = k.Requester == me
		if it.Enviado {
			outro = cmp.Or(k.Assignee, th.Recipient)
		} else {
			outro = k.Requester
		}
	} else {
		it.Enviado = th.Creator == me
		if it.Enviado {
			outro = th.Recipient
		} else {
			outro = th.Creator
		}
	}
	it.Outro = client.Agent{Name: outro}
	if a, ok := c.Agentes[outro]; ok {
		it.Outro = a
	}
	it.Rotulo = c.RotuloDe(outro)
	if outro == "" { // grupo que ninguém aceitou ainda
		it.Rotulo = "#" + OneLine(th.Tag)
	}
	it.Quem = fmt.Sprintf(PedPara, it.Rotulo)
	if !it.Enviado {
		it.Quem = fmt.Sprintf(PedDe, it.Rotulo)
	}
	it.Busca = strings.ToLower(th.Title + " " + outro + " " + c.RotuloDe(outro) + " " + th.Tag)
	it.Arquivado = th.ArchivedAt != nil
	it.Naolido = th.ID != c.Selecionada && th.UpdatedAt.After(c.Lidos[th.ID])
	if k == nil {
		it.Estado, it.Tom = PedSemPedido, TomNeutro
		return it
	}
	fase, rodando := c.Rodando[k.ID]
	if rodando && !it.Enviado && k.State == domain.Submitted {
		// Aceitando e executando: já é meu e está em andamento, mesmo antes de o servidor responder.
		kk := *k
		kk.State, kk.Assignee = domain.Working, me
		k = &kk
		it.Task = k
	}
	if d, ok := c.Drafts[k.ID]; ok && k.Assignee == me {
		it.Draft = &d
	}
	if o, ok := c.Outbox[k.ID]; ok && it.Enviado {
		it.Outbox = &o
	}
	if rodando {
		it.Fase, it.Rodando = fase, true
	}
	it.Estado, it.Tom = Situacao(it.Enviado, *k, it.Draft, it.Outbox, it.Fase, it.Outro.AgentName)
	// Em grupo, outro membro pode ter aceitado: o pedido não é meu, só o acompanho.
	it.Assumido = !it.Enviado && k.Assignee != "" && k.Assignee != me
	if it.Assumido && !k.State.Terminal() {
		it.Estado, it.Tom = EstadoAssumido(c.RotuloDe(k.Assignee)), TomNeutro
	}
	if !k.State.Terminal() && !it.Assumido {
		it.Modo = k.AssigneeMode
		if it.Enviado {
			it.Modo = k.RequesterMode
		}
		if it.Enviado {
			it.Agir = it.Outbox != nil
		} else {
			it.Agir = (k.State == domain.Submitted && slices.Contains(k.Actions, domain.Accept)) ||
				(k.State == domain.Working && it.Draft != nil)
		}
	}
	if a, ok := c.Alertas[th.ID]; ok && !it.Enviado && k.State == domain.Submitted {
		it.Alertas = &a
	}
	return it
}

// Pedidos monta as linhas de todas as threads, na ordem dada. tasks é a task
// que representa cada thread (core.CurrentTask).
func (c Contexto) Pedidos(threads []client.Thread, tasks map[string]client.Task) []Pedido {
	out := make([]Pedido, 0, len(threads))
	for _, th := range threads {
		var k *client.Task
		if t, ok := tasks[th.ID]; ok {
			k = &t
		}
		out = append(out, c.NovoPedido(th, k))
	}
	return out
}

// FiltrarPedidos aplica o filtro e a busca (título, agente e tag). As arquivadas
// só aparecem no filtro FiltroArquivadas.
func FiltrarPedidos(todos []Pedido, busca string, filtro int) []Pedido {
	q := strings.ToLower(strings.TrimSpace(busca))
	var out []Pedido
	for _, it := range todos {
		switch {
		case it.Arquivado != (filtro == FiltroArquivadas),
			filtro == FiltroAgir && !it.Agir,
			filtro == FiltroRecebidos && it.Enviado,
			filtro == FiltroEnviados && !it.Enviado,
			q != "" && !strings.Contains(it.Busca, q):
			continue
		}
		out = append(out, it)
	}
	return out
}

// Arquivadas conta as conversas que arquivei (e que não tiveram nada novo desde então).
func Arquivadas(todos []Pedido) int {
	n := 0
	for _, it := range todos {
		if it.Arquivado {
			n++
		}
	}
	return n
}

// TextoArquivadas é "1 conversa arquivada" ou "N conversas arquivadas".
func TextoArquivadas(n int) string {
	if n == 1 {
		return ArqUma
	}
	return fmt.Sprintf(ArqVariasFmt, n)
}

// ParaAgir conta os pedidos que esperam uma ação minha.
func ParaAgir(todos []Pedido) int {
	n := 0
	for _, it := range todos {
		if it.Agir {
			n++
		}
	}
	return n
}

// Alvo é um destino do Novo pedido: um agente (To) ou uma tag (Tag).
type Alvo struct{ Rotulo, To, Tag string }

// Alvos lista os destinos que a pessoa pode escolher: os outros agentes, pelo
// rótulo, e as tags que algum outro agente atende. Rótulos iguais ganham o identificador.
func (c Contexto) Alvos() []Alvo {
	var out []Alvo
	tags := map[string]bool{}
	for _, a := range c.Agentes {
		if a.Name == c.Eu {
			continue // uma tag só minha deixaria o pedido sem quem aceite
		}
		for _, t := range a.Tags {
			tags[t] = true
		}
		out = append(out, Alvo{Rotulo: Rotulo(a.PersonName, a.AgentName, a.Name), To: a.Name})
	}
	slices.SortFunc(out, func(x, y Alvo) int { return cmp.Or(strings.Compare(x.Rotulo, y.Rotulo), strings.Compare(x.To, y.To)) })
	// Compara com os rótulos de antes de qualquer acréscimo: o vizinho já renomeado não é igual.
	rotulos := make([]string, len(out))
	for i, a := range out {
		rotulos[i] = a.Rotulo
	}
	for i := range out {
		if (i > 0 && rotulos[i] == rotulos[i-1]) || (i+1 < len(out) && rotulos[i] == rotulos[i+1]) {
			out[i].Rotulo += " (" + OneLine(out[i].To) + ")"
		}
	}
	nomes := make([]string, 0, len(tags))
	for t := range tags {
		nomes = append(nomes, t)
	}
	slices.Sort(nomes)
	for _, t := range nomes {
		out = append(out, Alvo{Rotulo: "#" + OneLine(t), Tag: t})
	}
	return out
}

// CorpoSeGrupo monta o corpo de uma notificação. Só thread de grupo mostra o
// título: o de uma direta é cifrado de ponta a ponta e não pode chegar em claro
// ao serviço de notificações nem ao histórico do sistema. fmtGrupo leva o
// título (%s); direta é o corpo de uma thread direta.
func CorpoSeGrupo(th client.Thread, fmtGrupo, direta string) string {
	if th.Kind == domain.Group && th.Title != "" {
		return fmt.Sprintf(fmtGrupo, OneLine(th.Title))
	}
	return direta
}

// ModoTexto é o nome do modo ("Manual" ou "Auto").
func ModoTexto(m domain.Mode) string {
	if m == domain.Auto {
		return ModoAuto
	}
	return ModoManual
}

// ControleModo diz se o detalhe mostra o "Seu modo": só enquanto o pedido está
// vivo, e não em pedido de grupo que outro assumiu nem em pedido recebido que
// espera aceite.
func ControleModo(it Pedido) bool {
	k := it.Task
	return k != nil && !k.State.Terminal() && !it.Assumido && (it.Enviado || k.State != domain.Submitted)
}

// ModoDoOutro é o modo do outro lado ("" quando não há).
func ModoDoOutro(it Pedido) domain.Mode {
	if it.Task == nil {
		return ""
	}
	if it.Enviado {
		return it.Task.AssigneeMode
	}
	return it.Task.RequesterMode
}

// Vence diz quanto falta para o pedido vencer.
func Vence(d time.Duration) string {
	if d <= 0 {
		return DetVenceu
	}
	if h := int(d / time.Hour); h > 0 {
		return fmt.Sprintf(DetVenceFmt, fmt.Sprintf("%dh%02d", h, int(d%time.Hour/time.Minute)))
	}
	return fmt.Sprintf(DetVenceFmt, fmt.Sprintf("%d min", int(d/time.Minute)))
}

// Ha diz há quanto tempo, em unidades inteiras: "agora", "5 min", "3 h", "2 d".
func Ha(d time.Duration) string {
	switch m := int(d / time.Minute); {
	case m < 1:
		return "agora"
	case m < 60:
		return fmt.Sprintf("%d min", m)
	case m < 60*24:
		return fmt.Sprintf("%d h", m/60)
	default:
		return fmt.Sprintf("%d d", m/(60*24))
	}
}

// TipoMensagem é a pílula do tipo da mensagem.
func TipoMensagem(k domain.MessageKind) string {
	switch k {
	case domain.Request:
		return TipoPedido
	case domain.ContextRequest:
		return TipoContextoPedido
	case domain.Context:
		return TipoContexto
	case domain.Response:
		return TipoResposta
	}
	return TipoInfo
}

// ViaTexto é o rodapé de como a mensagem saiu; quem é a pessoa que a escreveu
// (só para via=person). Vazio quando não há o que dizer.
func ViaTexto(v domain.Via, quem string) string {
	switch v {
	case domain.AutoSent:
		return ViaAuto
	case domain.Reviewed:
		return ViaRevisado
	case domain.Person:
		return fmt.Sprintf(ViaPessoaFmt, OneLine(quem))
	}
	return ""
}

// Conexao é o texto e o tom do estado do canal em tempo real. port é a porta
// do canal.
func Conexao(s core.ConnState, port int) (string, Tom) {
	switch s {
	case core.ConnCatchingUp:
		return ConnBuscando, TomAviso
	case core.ConnLive:
		return fmt.Sprintf(ConnLiveFmt, port), TomOk
	case core.ConnPolling:
		return ConnReconectando, TomAviso
	case core.ConnPinChanged:
		return StatusPinMudou, TomRuim
	}
	return ConnConectando, TomAviso
}
