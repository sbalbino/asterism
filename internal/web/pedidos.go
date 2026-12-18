package web

import (
	"cmp"
	"fmt"
	"strconv"
	"time"

	"asterism/internal/domain"
	"asterism/internal/inbox"
)

// What the pages show about the set of requests, besides the list itself: the
// shortcuts, the queue of acceptance, the state ring, the small lists of the
// side columns and the summary by agent. All of it is counted from the lines
// that the inbox already decided (inbox.Pedido), never from the server again.

// maxLateral is how many requests a side column lists.
const maxLateral = 5

// atalhoView is a shortcut card of the list: a count and a note, linking to the
// filter that holds those requests.
type atalhoView struct {
	Titulo, Href, Nota string
	N                  int
	NotaTom            string
}

// barraView is a bar of the queue of acceptance; Pct is its share (0 to 100).
type barraView struct {
	Rotulo, Classe string
	N, Pct         int
}

type filaView struct {
	Total  int
	Barras []barraView
}

// fatiaView is a slice of the state ring: the lengths are those of the stroke
// of a circle of radius 72 (see circunferencia), drawn with attributes only.
type fatiaView struct {
	Rotulo, Classe string
	N              int
	Tam, Resto     string
	Desloc         string
}

type estadoView struct {
	Total  int
	Aria   string
	Fatias []fatiaView
}

// resumoView is everything of the list that is not the list.
type resumoView struct {
	Texto string // "N pedidos esperam você"
	// Titles of the side cards.
	FilaTitulo, EstadoTitulo string
	Atalhos                  []atalhoView
	Fila                     filaView
	Estado                   estadoView
	// The line under the state ring: how many threads I archived, with a link
	// to them (none when there is none). They are not a slice: an archived
	// thread keeps its state, archiving only takes it out of my list.
	Arquivadas                     int
	ArquivadasTexto, ArquivadasVer string
}

// circunferencia is the length of the circle of the ring (2 * pi * 72).
const circunferencia = 452.389

func fmt1(f float64) string { return strconv.FormatFloat(f, 'f', 1, 64) }

// textoEsperam is "N pedidos esperam você".
func textoEsperam(n int) string {
	switch n {
	case 0:
		return inbox.PedNinguemEspera
	case 1:
		return inbox.PedEsperaUm
	}
	return fmt.Sprintf(inbox.PedEsperamFmt, n)
}

// tomDe is the tone of the state of a request: what waits for an action of mine
// stands out (orange) from the rest of the blue ones.
func tomDe(it inbox.Pedido) string {
	if it.Agir && it.Tom == inbox.TomAzul {
		return tomClasse(inbox.TomAviso)
	}
	return tomClasse(it.Tom)
}

// aberto says the request is alive: it has a task that did not end.
func aberto(it inbox.Pedido) bool { return it.Task != nil && !it.Task.State.Terminal() }

// resumo counts the lines. The shortcuts are the states that a person acts on or waits for:
// received and waiting for acceptance; received with a draft to review; received and
// running (or being evaluated); sent and waiting for an answer.
func (w *Server) resumo(todos []inbox.Pedido) resumoView {
	var aceite, comAlerta, rascunhos, exec, auto, enviados int
	var maisAntigo time.Time
	var alto, medio, sem int
	var concluidos, andamento, recusados, cancelados, semResposta int
	for _, it := range todos {
		if it.Task != nil {
			switch {
			case it.Task.State == domain.Completed:
				concluidos++
			case it.Task.State == domain.Rejected:
				recusados++
			case it.Task.State == domain.Canceled:
				cancelados++
			case it.Task.State == domain.Failed, it.Task.State == domain.Expired:
				semResposta++
			case aberto(it):
				andamento++
			}
		}
		if !aberto(it) || it.Assumido {
			continue
		}
		k := it.Task
		switch {
		case it.Enviado:
			if !it.Agir {
				enviados++
			}
		case k.State == domain.Submitted && it.Agir:
			aceite++
			switch a := it.Alertas; {
			case a == nil:
			case a.Alto > 0:
				alto++
				comAlerta++
			case a.Medio > 0:
				medio++
				comAlerta++
			default:
				sem++
			}
		case it.Draft != nil && it.Agir:
			rascunhos++
			if maisAntigo.IsZero() || it.Draft.CreatedAt.Before(maisAntigo) {
				maisAntigo = it.Draft.CreatedAt
			}
		case k.State == domain.Working && it.Draft == nil:
			exec++
			if it.Modo == domain.Auto {
				auto++
			}
		}
	}
	r := resumoView{Texto: textoEsperam(inbox.ParaAgir(todos)), FilaTitulo: inbox.FilaTitulo, EstadoTitulo: inbox.ResTitulo}
	if n := inbox.Arquivadas(todos); n > 0 {
		r.Arquivadas, r.ArquivadasTexto, r.ArquivadasVer = n, inbox.TextoArquivadas(n), inbox.ArqVer
	}

	notaAceite, tomAceite := inbox.AtAceiteLimpo, "neutro"
	if comAlerta > 0 {
		notaAceite, tomAceite = fmt.Sprintf(inbox.AtAceiteAlertaFmt, comAlerta), "aviso"
	}
	notaRascunho := ""
	if rascunhos > 0 {
		notaRascunho = fmt.Sprintf(inbox.AtRascunhoHaFmt, inbox.Ha(w.now().Sub(maisAntigo)))
	}
	notaExec, tomExec := "", "azul"
	if auto > 0 {
		notaExec = fmt.Sprintf(inbox.AtExecucaoAutoFmt, auto)
	}
	r.Atalhos = []atalhoView{
		{inbox.AtAceite, "/pedidos?f=agir", notaAceite, aceite, tomAceite},
		{inbox.AtRascunho, "/pedidos?f=agir", notaRascunho, rascunhos, "neutro"},
		{inbox.AtExecucao, "/pedidos?f=recebidos", notaExec, exec, tomExec},
		{inbox.AtEnviados, "/pedidos?f=enviados", inbox.AtEnviadosNota, enviados, "neutro"},
	}

	// The queue only counts the lines that have the count of the pre-check.
	r.Fila.Total = alto + medio + sem
	pct := func(n, total int) int {
		if total == 0 {
			return 0
		}
		return n * 100 / total
	}
	r.Fila.Barras = []barraView{
		{inbox.FilaAlto, "alto", alto, pct(alto, r.Fila.Total)},
		{inbox.FilaMedio, "medio", medio, pct(medio, r.Fila.Total)},
		{inbox.FilaSem, "sem", sem, pct(sem, r.Fila.Total)},
	}

	// The ring counts every request: done, alive, refused, canceled by whoever
	// asked, or ended without an answer (failed or expired). Only the threads
	// with no request are not in it.
	total := concluidos + andamento + recusados + cancelados + semResposta
	r.Estado = estadoView{Total: total, Aria: fmt.Sprintf(inbox.ResAriaFmt, total, concluidos, andamento, recusados, cancelados, semResposta)}
	var acumulado float64
	for _, f := range []fatiaView{
		{Rotulo: inbox.ResConcluidos, Classe: "concluidos", N: concluidos},
		{Rotulo: inbox.ResAndamento, Classe: "andamento", N: andamento},
		{Rotulo: inbox.ResRecusados, Classe: "recusados", N: recusados},
		{Rotulo: inbox.ResCancelados, Classe: "cancelados", N: cancelados},
		{Rotulo: inbox.ResSemResposta, Classe: "semresposta", N: semResposta},
	} {
		if total > 0 {
			tam := circunferencia * float64(f.N) / float64(total)
			f.Tam, f.Resto, f.Desloc = fmt1(tam), fmt1(circunferencia-tam), fmt1(-acumulado)
			acumulado += tam
		}
		r.Estado.Fatias = append(r.Estado.Fatias, f)
	}
	return r
}

// miniPedido is a request of a side column: a link with the state.
type miniPedido struct {
	ID, Titulo, Iniciais, Tom string
	Sub                       string // for the sent ones: "Para X · state"
	Estado, EstadoTom         string
	Alerta, AlertaTom         string
}

func miniDe(it inbox.Pedido) miniPedido {
	m := miniPedido{ID: it.Thread.ID, Titulo: umaLinha(it.Thread.Title), Iniciais: iniciaisDe(it), Tom: tomDe(it),
		Estado: it.Estado, EstadoTom: tomDe(it)}
	if a := it.Alertas; a != nil && a.Total() > 0 {
		m.Alerta, m.AlertaTom = inbox.TextoAlertas(a.Total()), "aviso"
		if a.Alto > 0 {
			m.AlertaTom = "ruim"
		}
	}
	return m
}

// iniciaisDe are the initials of the other side of the request; a group nobody
// accepted yet is "#".
func iniciaisDe(it inbox.Pedido) string {
	if it.Outro.Name == "" {
		return "#"
	}
	return inbox.Iniciais(cmp.Or(it.Outro.PersonName, it.Outro.Name))
}

// emAberto are the requests that I sent and that did not end, up to maxLateral.
func emAberto(todos []inbox.Pedido) []miniPedido {
	var out []miniPedido
	for _, it := range inbox.FiltrarPedidos(todos, "", inbox.FiltroEnviados) {
		if !aberto(it) {
			continue
		}
		m := miniDe(it)
		m.Sub = umaLinha(it.Quem) + " · " + it.Estado
		if out = append(out, m); len(out) == maxLateral {
			break
		}
	}
	return out
}

// resumoAgentes counts, by agent, the requests with this person: open ones and all.
func resumoAgentes(todos []inbox.Pedido) map[string][2]int {
	out := map[string][2]int{}
	for _, it := range todos {
		if it.Task == nil || it.Outro.Name == "" {
			continue
		}
		c := out[it.Outro.Name]
		if aberto(it) {
			c[0]++
		}
		c[1]++
		out[it.Outro.Name] = c
	}
	return out
}

// grupoDia is the lines of one day, under a separator.
type grupoDia struct {
	Nome, Contagem string
	Linhas         []linhaLista
}

// agrupar puts the lines (already in order) under a separator by day of their
// last change: "Hoje", "Ontem" or the date.
func (w *Server) agrupar(itens []inbox.Pedido, linhas []linhaLista) []grupoDia {
	var out []grupoDia
	for i, l := range linhas {
		nome := w.rotuloDia(itens[i].Thread.UpdatedAt)
		if len(out) == 0 || out[len(out)-1].Nome != nome {
			out = append(out, grupoDia{Nome: nome})
		}
		g := &out[len(out)-1]
		g.Linhas = append(g.Linhas, l)
	}
	for i := range out {
		out[i].Contagem = inbox.DiaPedidoUm
		if n := len(out[i].Linhas); n != 1 {
			out[i].Contagem = fmt.Sprintf(inbox.DiaPedidosFmt, n)
		}
	}
	return out
}
