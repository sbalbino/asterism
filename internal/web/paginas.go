package web

import (
	"cmp"
	"context"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"asterism/internal/brand"
	"asterism/internal/client"
	"asterism/internal/core"
	"asterism/internal/domain"
	"asterism/internal/inbox"
	"asterism/internal/mdsafe"
	"asterism/internal/precheck"
)

//go:embed assets
var assets embed.FS

// paginas has one template set per page, each with the base layout.
var paginas = func() map[string]*template.Template {
	m := map[string]*template.Template{}
	for _, nome := range []string{"inicio", "pedidos", "thread", "novo", "erro", "agentes", "memorias", "memoria", "memoria-nova", "perfil", "cadastro", "nome"} {
		m[nome] = template.Must(template.ParseFS(assets, "assets/templates/base.html", "assets/templates/painel.html", "assets/templates/coluna.html", "assets/templates/"+nome+".html"))
	}
	return m
}()

// idRe is the id of a thread in the URL.
var idRe = regexp.MustCompile(`^[a-z0-9_]{1,80}$`)

// umaLinha leaves s in one line, with no control character; zero-width and
// bidi characters show as "␣U+XXXX".
func umaLinha(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, precheck.ShowInvisible(s))
	return strings.Join(strings.Fields(s), " ")
}

func (w *Server) quando(t time.Time) string { return inbox.Ha(w.now().Sub(t)) }

// quadro is what the base layout gets: the header and the data of the page.
type quadro struct {
	Topo topoView
	D    any
}

// topoView is the header of the pages: state of the connection, badges and the
// notice of a new version. Only the pages of a signed-in person have it ("Vivo").
type topoView struct {
	Pagina, Thread           string // for the JS: which page it is on and which thread it shows
	Vivo                     bool
	ConexaoTexto, ConexaoTom string
	Erro                     string
	TemContagem              bool
	ParaAgir, Online         int
	Versao                   string
	Cliente                  string // "Cliente 0.2.0", in the footer
	Quem, Usuario, Iniciais  string // who I am (the label, for the tooltip, and the user name shown), as of the last read of the list ("" before it)
	NovoPedido               string // the text of the button of the header
	ParaAgirLeitor           string // the text a screen reader adds to the count of "to act"
	Nav                      []navLink
}

// navLink is a link of the navigation of the header.
type navLink struct {
	Texto, Href string
	Ativo       bool
}

func (w *Server) topo(pagina, thread string) topoView {
	c := w.m.estadoConn()
	w.m.mu.Lock()
	n, versao, eu := w.m.contagem, w.m.versaoTexto, w.m.eu
	w.m.mu.Unlock()
	return topoView{Pagina: pagina, Thread: thread, Vivo: true, ConexaoTexto: c.Texto, ConexaoTom: c.Tom, Erro: c.Erro,
		TemContagem: n.ok, ParaAgir: n.paraAgir, Online: n.online, Versao: versao,
		Cliente: fmt.Sprintf(inbox.LatClienteFmt, umaLinha(w.version)), Quem: eu.Nome, Usuario: eu.Usuario, Iniciais: eu.Iniciais,
		NovoPedido: inbox.NovoPedido, ParaAgirLeitor: inbox.PedParaAgirLeitor,
		Nav: []navLink{
			{inbox.NavInicio, "/", pagina == "inicio"},
			{inbox.NavPedidos, "/pedidos", pagina == "pedidos" || pagina == "thread" || pagina == "novo"},
			{inbox.NavAgentes, "/agentes", pagina == "agentes"},
			{inbox.NavMemorias, "/memorias", pagina == "memorias" || pagina == "memoria" || pagina == "memoria-nova"},
			{inbox.NavPerfil, "/perfil", pagina == "perfil"},
		}}
}

// tipoThread is "Direta" or "#tag".
func tipoThread(t client.Thread) string {
	if t.Kind == domain.Group {
		return "#" + umaLinha(t.Tag)
	}
	return inbox.PedDireta
}

// falha writes the page of a failure talking to the server (or the disk).
func (w *Server) falha(rw http.ResponseWriter, err error) {
	var ae *client.APIError
	if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
		w.erro(rw, http.StatusNotFound, "Não encontrado.", "")
		return
	}
	w.render(rw, http.StatusBadGateway, "erro", topoView{}, erroView{"Falha ao falar com o servidor.", err.Error(), true})
}

// ---- the list ----

type linhaLista struct {
	ID, Titulo, Quem, Quando, Tipo string
	Iniciais                       string // of the other side
	Estado, EstadoTom              string
	Alerta, AlertaTom              string
	Modo, ModoTom                  string
	Naolido                        bool
}

type filtroLink struct {
	Nome, Href string
	Ativo      bool
	N          int
}

// filtros are the names of the filter in the query ?f=, in the order of inbox.Filtros.
var filtros = [...]string{"", "agir", "recebidos", "enviados", "arquivadas"}

func filtroDe(nome string) int {
	for i, f := range filtros {
		if f == nome && i > 0 {
			return i
		}
	}
	return inbox.FiltroTodos
}

// maxBusca is the longest search text taken.
const maxBusca = 200

// consulta reads the filter (?f=) and the search (?q=) of a page of the list.
func consulta(r *http.Request) (filtro int, busca string) {
	filtro = filtroDe(r.URL.Query().Get("f"))
	busca = r.URL.Query().Get("q")
	if len([]rune(busca)) > maxBusca {
		busca = string([]rune(busca)[:maxBusca])
	}
	return filtro, busca
}

// qsDe is the query of a filter and a search ("?f=agir&q=x"; "" with neither).
func qsDe(filtro int, busca string) string {
	q := url.Values{}
	if filtros[filtro] != "" {
		q.Set("f", filtros[filtro])
	}
	if busca != "" {
		q.Set("q", busca)
	}
	if len(q) == 0 {
		return ""
	}
	return "?" + q.Encode()
}

// linksFiltro are the filters of a page of the list; each one goes to base
// (the page itself) with its query and the search kept.
func linksFiltro(todos []inbox.Pedido, filtro int, busca, base string) []filtroLink {
	links := make([]filtroLink, len(filtros))
	for i, nome := range inbox.Filtros {
		links[i] = filtroLink{Nome: nome, Href: base + qsDe(i, busca), Ativo: i == filtro, N: len(inbox.FiltrarPedidos(todos, "", i))}
	}
	return links
}

// alertaDe is the text and the tone of the count of alerts of a request ("" if
// the pre-check did not count it).
func alertaDe(it inbox.Pedido) (texto, tom string) {
	a := it.Alertas
	switch {
	case a == nil:
		return "", ""
	case a.Alto > 0:
		return inbox.TextoAlertas(a.Total()), "ruim"
	case a.Medio > 0:
		return inbox.TextoAlertas(a.Total()), "aviso"
	}
	return inbox.PedSemAlertas, "ok"
}

// vazioView is what an empty list says: a title, a line and, when everything
// went to the archive, the link to the archived ones.
type vazioView struct {
	Titulo, Sub, Link, LinkTexto string
}

// vazioDe is the empty list of the filter and the search. When the list is
// empty only because what was there is archived (all, no search), it says so
// and links to the archived ones on base, instead of the text of a new person.
func vazioDe(todos []inbox.Pedido, filtro int, busca, base string) vazioView {
	if q := strings.TrimSpace(busca); q != "" {
		return vazioView{Titulo: inbox.PedVazioTitulo, Sub: fmt.Sprintf(inbox.PedVazioBuscaFmt, umaLinha(q))}
	}
	if n := inbox.Arquivadas(todos); n > 0 && filtro == inbox.FiltroTodos {
		return vazioView{Titulo: inbox.ArqVazioTitulo, Sub: inbox.ArqVazioSub,
			Link: base + qsDe(inbox.FiltroArquivadas, ""), LinkTexto: inbox.ArqVerArquivadas + " (" + strconv.Itoa(n) + ")"}
	}
	return vazioView{Titulo: inbox.PedVazioTitulo, Sub: inbox.PedVazioSub}
}

// inicio is "/": the start page. The threads with the shortcuts, the queue and
// the ring; its filters and its search lead to the page of the requests (/pedidos).
// It still reads ?f= and ?q= as the list always did.
func (w *Server) inicio(rw http.ResponseWriter, r *http.Request) {
	filtro, busca := consulta(r)
	d, _, err := w.m.carregar(r.Context())
	if err != nil {
		w.falha(rw, err)
		return
	}
	w.m.baselineSe(d.threads)
	todos := w.m.contexto(d, "").Pedidos(d.threads, d.tasks)
	agir := inbox.ParaAgir(todos)
	w.m.guardarContagem(agir, d.agentes)

	itens := inbox.FiltrarPedidos(todos, busca, filtro)
	linhas := make([]linhaLista, len(itens))
	for i, it := range itens {
		l := linhaLista{ID: it.Thread.ID, Titulo: umaLinha(it.Thread.Title), Quem: umaLinha(it.Quem), Quando: it.Thread.UpdatedAt.In(time.Local).Format("15:04"),
			Tipo: tipoThread(it.Thread), Iniciais: iniciaisDe(it), Estado: it.Estado, EstadoTom: tomDe(it), Naolido: it.Naolido}
		l.Alerta, l.AlertaTom = alertaDe(it)
		if it.Modo != "" {
			l.Modo, l.ModoTom = inbox.ModoTexto(it.Modo), "neutro"
			if it.Modo == domain.Auto {
				l.ModoTom = "ok"
			}
		}
		linhas[i] = l
	}
	w.render(rw, http.StatusOK, "inicio", w.topo("inicio", ""), struct {
		Busca, Filtro, Placeholder string
		Filtros                    []filtroLink
		Dias                       []grupoDia
		Vazio                      vazioView
		Resumo                     resumoView
		Titulo, Recentes, Abrir    string
	}{busca, filtros[filtro], inbox.PedBusca, linksFiltro(todos, filtro, busca, "/pedidos"), w.agrupar(itens, linhas), vazioDe(todos, filtro, busca, "/pedidos"),
		w.resumo(todos), inbox.NavInicio, inbox.InicioRecentes, inbox.InicioAbrir})
}

// ---- the requests, as a chat ----

// itemPedido is a request in the column of the list of the chat.
type itemPedido struct {
	Href, Titulo, Quando, Sub, Iniciais  string
	Estado, EstadoTom, Alerta, AlertaTom string
	Naolido, Atual                       bool
}

type grupoPedidos struct {
	Nome  string
	Itens []itemPedido
}

// colunaView is the column of the list of /pedidos and of /t/{id}. Acao is the
// page that its search and its filters stay on; Qs is the query that the links
// of the requests keep (the filter and the search).
type colunaView struct {
	Principal               bool // /pedidos: the title of the column is the h1 of the page
	Titulo, NovoPedido      string
	Aria                    string // the label of the column
	Placeholder             string
	Busca, Filtro, Acao, Qs string
	Filtros                 []filtroLink
	Grupos                  []grupoPedidos
	Vazio                   vazioView
	Falhou                  string // the text, when the list could not be read
}

// rotuloDia is "Hoje", "Ontem" or the date: how the list names the day of t.
func (w *Server) rotuloDia(t time.Time) string {
	agora := w.now().In(time.Local)
	t = t.In(time.Local)
	mesmoDia := func(a, b time.Time) bool {
		ay, am, ad := a.Date()
		by, bm, bd := b.Date()
		return ay == by && am == bm && ad == bd
	}
	switch {
	case mesmoDia(t, agora):
		return inbox.DiaHoje
	case mesmoDia(t, agora.AddDate(0, 0, -1)):
		return inbox.DiaOntem
	}
	return t.Format(inbox.DiaDataFmt)
}

// horaDeLista is the time of a request in the column: the hour for today, the day for the rest.
func (w *Server) horaDeLista(t time.Time) string {
	if d := w.rotuloDia(t); d != inbox.DiaHoje {
		return d
	}
	return t.In(time.Local).Format("15:04")
}

// coluna builds the column of the list. ok false is a list that could not be
// read: the column says so and the page goes on without it.
func (w *Server) coluna(todos []inbox.Pedido, ok bool, filtro int, busca, acao, atual string, principal bool) colunaView {
	qs := qsDe(filtro, busca)
	c := colunaView{Principal: principal, Aria: inbox.PedListaAria, Titulo: inbox.NavPedidos, NovoPedido: inbox.NovoPedido, Placeholder: inbox.PedBusca,
		Busca: busca, Filtro: filtros[filtro], Acao: acao, Qs: qs, Filtros: linksFiltro(todos, filtro, busca, acao),
		Vazio: vazioDe(todos, filtro, busca, acao)}
	if !ok {
		c.Falhou = inbox.PedListaFalhou
		return c
	}
	grupos := []grupoPedidos{{Nome: inbox.GrupoAgir}, {Nome: inbox.GrupoAndamento}, {Nome: inbox.GrupoEncerrado}}
	for _, it := range inbox.FiltrarPedidos(todos, busca, filtro) {
		x := itemPedido{Href: "/t/" + it.Thread.ID + qs, Titulo: umaLinha(it.Thread.Title), Quando: w.horaDeLista(it.Thread.UpdatedAt),
			Sub: umaLinha(it.Quem) + " · " + tipoThread(it.Thread), Iniciais: iniciaisDe(it), Estado: it.Estado, EstadoTom: tomDe(it),
			Naolido: it.Naolido, Atual: it.Thread.ID == atual}
		x.Alerta, x.AlertaTom = alertaDe(it)
		g := &grupos[2]
		switch {
		case it.Agir:
			g = &grupos[0]
		case aberto(it):
			g = &grupos[1]
		}
		g.Itens = append(g.Itens, x)
	}
	for _, g := range grupos {
		if len(g.Itens) > 0 {
			c.Grupos = append(c.Grupos, g)
		}
	}
	return c
}

// pedidos is "/pedidos": the column of the list and, in the middle, the call to
// open one. ?f= and ?q= work as in the start page.
func (w *Server) pedidos(rw http.ResponseWriter, r *http.Request) {
	filtro, busca := consulta(r)
	d, _, err := w.m.carregar(r.Context())
	if err != nil {
		w.falha(rw, err)
		return
	}
	w.m.baselineSe(d.threads)
	todos := w.m.contexto(d, "").Pedidos(d.threads, d.tasks)
	w.m.guardarContagem(inbox.ParaAgir(todos), d.agentes)
	w.render(rw, http.StatusOK, "pedidos", w.topo("pedidos", ""), struct {
		Coluna       colunaView
		Titulo, Sub  string
		ConversaAria string
	}{w.coluna(todos, true, filtro, busca, "/pedidos", "", true), inbox.PedEscolha, inbox.PedEscolhaSub, inbox.ConversaAria})
}

// ---- a thread ----

type mensagem struct {
	ID, Rotulo, Tipo, Quando, Via string
	Iniciais                      string
	Minha                         bool   // sent by me or by my agent: it goes on the right
	Fonte                         string // the exact body, for Copy
	Formatado                     template.HTML
	TemFormatado                  bool // false above mdsafe.Limit
	MostraFormatado               bool // opens formatted
	Aviso                         bool // the guard failed: the formatted would hide parts of the text
	Marcado                       bool // a text of others in a request with alerts: the marks show in the text, and a notice in the formatted
	Cru                           []precheck.Segment
}

// modoView is the control of my mode: two buttons, the current one pressed.
type modoView struct {
	Rotulo, Manual, Auto, Api string
	EhAuto                    bool
}

type cabecalho struct {
	Titulo, Tipo, TaskID, Vence string
	Iniciais, Rota              string // the avatar and "de → para" of the header
	Estado, EstadoTom           string
	Modo                        *modoView
	ModoDoOutro                 string
	Soltar                      string // the route; empty when I am not responsible for the group
	SoltarTexto                 string
	Arquivo, ArquivoTexto       string // the route and the text of Arquivar or Desarquivar; empty while a task is open
	Arquivada                   string // the line that says since when it is archived
}

// continuarView is the form that opens a new request in this thread.
type continuarView struct {
	Titulo, Placeholder, Sub, Enviar, Api, Modo string
	Manual, Auto                                string
	EhAuto                                      bool
	Segredos                                    segredosView
}

// detalheView is a line of the card of details of the request.
type detalheView struct{ Rotulo, Valor string }

// diaHora is "hoje, 10:42", "ontem, 17:20" or "02/01/2006 08:03".
func (w *Server) diaHora(t time.Time) string {
	t = t.In(time.Local)
	switch d := w.rotuloDia(t); d {
	case inbox.DiaHoje, inbox.DiaOntem:
		return strings.ToLower(d) + ", " + t.Format("15:04")
	}
	return t.Format(inbox.DiaDataFmt + " 15:04")
}

// thread is "/t/{id}": the chat of one request. The column of the list on the
// left, the conversation (the messages, formatted or in text, with the marks)
// in the middle, the state and the actions on the right.
func (w *Server) thread(rw http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !idRe.MatchString(id) {
		w.erro(rw, http.StatusNotFound, "Não encontrado.", "")
		return
	}
	ctx := r.Context()
	filtro, busca := consulta(r)
	v, err := w.s.Thread(ctx, id)
	if err != nil {
		w.falha(rw, err)
		return
	}
	// Archiving is for a thread that ended: every task terminal (the server checks it too).
	encerrada := true
	for _, k := range v.Tasks {
		if !k.State.Terminal() {
			encerrada = false
		}
	}
	dismissed, err := w.h.Dismissed()
	if err != nil {
		w.erro(rw, http.StatusInternalServerError, "Erro ao ler o estado local.", err.Error())
		return
	}
	kept := v.Tasks[:0]
	for _, k := range v.Tasks {
		if !dismissed[k.ID] {
			kept = append(kept, k)
		}
	}
	v.Tasks = kept
	me, err := w.s.Me(ctx)
	if err != nil {
		w.falha(rw, err)
		return
	}
	var d dados
	if d.agentes, err = w.m.agentes(ctx); err != nil {
		w.falha(rw, err)
		return
	}
	if err = w.m.locais(&d); err != nil {
		w.erro(rw, http.StatusInternalServerError, "Erro ao ler o estado local.", err.Error())
		return
	}
	todos, okLista := w.linhasDeApoio(ctx, d, id, me.Tags)
	rev := core.ReviewThread(v, w.s.ID.Name, me.Tags)
	var task *client.Task
	if rev.HasTask {
		k := rev.Task
		task = &k
	}
	// Reading it is what marks it as read (the page is what the person sees).
	w.m.lido(id, v.Thread.UpdatedAt)
	ctxIn := w.m.contexto(d, id)
	it := ctxIn.NovoPedido(v.Thread, task)
	dec := inbox.Painel(it, w.s.ID.Name, rev.Findings, d.perfil.DefaultMode)
	eu := inbox.Rotulo(me.PersonName, me.AgentName, me.Name)

	cab := cabecalho{Titulo: umaLinha(v.Thread.Title),
		Iniciais: iniciaisDe(it), Estado: it.Estado, EstadoTom: tomDe(it)}
	de, para := umaLinha(it.Rotulo), inbox.DetVocePron
	switch {
	case it.Enviado:
		de, para = inbox.DetVocePron, umaLinha(it.Rotulo)
	case v.Thread.Kind == domain.Group:
		para = "#" + umaLinha(v.Thread.Tag)
	}
	cab.Rota = fmt.Sprintf(inbox.DetSetaFmt, de, para)
	if v.Thread.Kind == domain.Group {
		cab.Tipo = fmt.Sprintf(inbox.DetGrupoFmt, "#"+umaLinha(v.Thread.Tag))
	} else {
		cab.Tipo = inbox.DetDireta
	}
	if task != nil {
		cab.TaskID = task.ID
		if task.State == domain.Submitted {
			cab.Vence = inbox.Vence(time.Until(task.ExpiresAt))
		}
	}
	if v.Thread.Kind == domain.Group && v.Thread.Responsible == w.s.ID.Name {
		cab.Soltar, cab.SoltarTexto = "/api/threads/"+id+"/soltar", inbox.DetSoltar
	}
	switch {
	case v.Thread.ArchivedAt != nil:
		cab.Arquivo, cab.ArquivoTexto = "/api/threads/"+id+"/desarquivar", inbox.DetDesarquivar
		fmtArq := inbox.DetArquivadaFmt
		if v.Thread.ArchivedAuto {
			fmtArq = inbox.DetArquivadaAutoFmt
		}
		cab.Arquivada = fmt.Sprintf(fmtArq, w.diaHora(*v.Thread.ArchivedAt))
	case encerrada:
		cab.Arquivo, cab.ArquivoTexto = "/api/threads/"+id+"/arquivar", inbox.DetArquivar
	}
	if inbox.ControleModo(it) {
		cab.Modo = &modoView{Rotulo: inbox.DetSeuModo, Manual: inbox.ModoManual, Auto: inbox.ModoAuto, Api: "/api/tasks/" + task.ID + "/modo", EhAuto: it.Modo == domain.Auto}
		if o := inbox.ModoDoOutro(it); o != "" {
			cab.ModoDoOutro = fmt.Sprintf(inbox.DetModoDeFmt, inbox.NomeCurto(it.Outro), inbox.ModoTexto(o))
		}
	}
	digest := ""
	if dec.Tipo == inbox.PainelAceite {
		digest = digestHex(core.RequestDigest(v, rev.Task, w.s.ID.Name))
	}
	painel := w.painelDe(it, dec, rev, digest, me, ctxIn, d.perfil)
	// The panels that ask for a review of a text (the draft and the outbox) close
	// the conversation; the others are in the column of the right. Both regions
	// are always in the page, empty when it is not their turn, so that the swap
	// of the stream finds them when the type changes.
	var revisao painelView
	if painel.Tipo == string(inbox.PainelRascunho) || painel.Tipo == string(inbox.PainelCaixa) {
		revisao, painel = painel, painelView{}
	}
	det := []detalheView{{inbox.DetDe, de}, {inbox.DetPara, para}, {inbox.DetTipo, cab.Tipo}}
	if it.Enviado {
		det = append(det, detalheView{inbox.DetEnviado, w.diaHora(v.Thread.CreatedAt)})
	} else {
		det = append(det, detalheView{inbox.DetRecebido, w.diaHora(v.Thread.CreatedAt)})
	}
	if cab.Vence != "" {
		det = append(det, detalheView{inbox.DetVence, cab.Vence})
	}
	if cab.Modo != nil {
		modo := inbox.ModoTexto(it.Modo)
		if cab.ModoDoOutro != "" {
			modo += " · " + cab.ModoDoOutro
		}
		det = append(det, detalheView{inbox.DetSeuModo, modo})
	}

	var msgs []mensagem
	for _, m := range v.Messages {
		mine := m.Sender == w.s.ID.Name
		rotulo, pessoa := inbox.OneLine(m.Sender), m.Sender
		if a, ok := d.agentes[m.Sender]; ok {
			rotulo, pessoa = inbox.Rotulo(a.PersonName, a.AgentName, a.Name), cmp.Or(a.PersonName, a.Name)
		}
		if mine {
			rotulo, pessoa = fmt.Sprintf(inbox.DetVoceFmt, eu), cmp.Or(me.PersonName, me.Name)
		}
		x := mensagem{
			ID: m.ID, Rotulo: rotulo, Iniciais: inbox.Iniciais(pessoa), Tipo: inbox.TipoMensagem(m.Kind), Quando: w.quando(m.CreatedAt),
			Fonte: m.Body, Marcado: rev.Marked(m), Via: inbox.ViaTexto(m.Via, pessoa), Minha: mine,
		}
		x.TemFormatado = len(m.Body) <= mdsafe.Limit
		ok := false
		if x.TemFormatado {
			x.Formatado, ok = mdsafe.Render(m.Body)
		}
		// A marked message opens as text while the decision to accept is pending
		// or if it has an invisible character; later it opens formatted, with the
		// notice, and "Ver texto" leads to the marks.
		raw := rev.OpenRaw(m)
		x.MostraFormatado = x.TemFormatado && !raw && ok
		x.Aviso = x.TemFormatado && !raw && !ok
		x.Cru = precheck.Segments(m.Body)
		msgs = append(msgs, x)
	}
	var cont *continuarView
	chaveCont := "cont|nao"
	if task == nil || task.State.Terminal() { // with a live request, the person answers it instead
		chaveCont = "cont|sim"
		if task != nil {
			chaveCont += "|" + task.ID
		}
		cont = &continuarView{Titulo: txtContinuar, Placeholder: txtContinuarPh, Sub: txtContinuarSub, Enviar: inbox.NovoEnviar, Api: "/api/threads/" + id + "/continuar",
			Modo: inbox.DetSeuModo, Manual: inbox.ModoManual, Auto: inbox.ModoAuto, EhAuto: d.perfil.DefaultMode == string(domain.Auto),
			Segredos: segredosView{Substituir: inbox.RevSubstituir}}
	}
	w.render(rw, http.StatusOK, "thread", w.topo("thread", id), struct {
		Thread  string
		Coluna  colunaView
		Cab     cabecalho
		Detalhe []detalheView
		// Painel is the one of the right column; Revisao the one at the end of the
		// conversation (the draft and the outbox). One of them is empty.
		Painel, Revisao painelView
		Continuar       *continuarView
		// ChaveContinuar changes when the form appears or goes: the page swaps its
		// region only then, so what was typed in it stays.
		ChaveContinuar string
		Mensagens      []mensagem
		// Texts of the page.
		Voltar, EstadoTitulo, DetalhesTitulo, ConversaAria, EstadoAria string
	}{id, w.coluna(todos, okLista, filtro, busca, "/t/"+id, id, false), cab, det, painel, revisao, cont, chaveCont, msgs,
		inbox.DetVoltar, inbox.DetEstado, inbox.DetDetalhes, inbox.ConversaAria, inbox.EstadoAria})
}

// linhasDeApoio are the lines of the list that a page uses as context (the
// column of the list of the chat, the side column and the badge of the header).
// They are optional: if the threads and the tasks cannot be read, ok is false
// and the page shows without them. It is the same read as the list's (500
// threads and 500 tasks); the count of the pre-check only comes from the cache
// of the list, never from the server.
func (w *Server) linhasDeApoio(ctx context.Context, d dados, sel string, tags []string) (todos []inbox.Pedido, ok bool) {
	if err := w.m.lerPedidos(ctx, &d); err != nil {
		w.log.Warn("pedidos para o contexto da página", "err", err.Error())
		return nil, false
	}
	d.alertas = w.m.alertasDoCache(d, tags)
	todos = w.m.contexto(d, sel).Pedidos(d.threads, d.tasks)
	w.m.guardarContagem(inbox.ParaAgir(todos), d.agentes)
	return todos, true
}

// alvoView is a destination of the new request: the value that the page sends
// back ("@agent" or "#tag") and the label that shows.
type alvoView struct {
	Valor, Rotulo string
	Selecionado   bool
}

// novo is "/novo": the form of a new request that the person writes. The query
// ?para= (the value of a destination, "@agent" or "#tag") chooses the destination
// beforehand, only if it is one of the destinations of the list.
func (w *Server) novo(rw http.ResponseWriter, r *http.Request) {
	var d dados
	var err error
	if d.agentes, err = w.m.agentes(r.Context()); err != nil {
		w.falha(rw, err)
		return
	}
	if err = w.m.locais(&d); err != nil {
		w.erro(rw, http.StatusInternalServerError, "Erro ao ler o estado local.", err.Error())
		return
	}
	todos, _ := w.linhasDeApoio(r.Context(), d, "", nil)
	para := r.URL.Query().Get("para")
	var lista []alvoView
	alvos := inbox.Contexto{Eu: w.s.ID.Name, Agentes: d.agentes}.Alvos()
	for _, a := range alvos {
		lista = append(lista, alvoView{valorAlvo(a), umaLinha(a.Rotulo), para != "" && valorAlvo(a) == para})
	}
	w.render(rw, http.StatusOK, "novo", w.topo("novo", ""), struct {
		Titulo, Sub, Para, ParaPh, CampoTitulo, CampoTexto, Enviar, SemAgentes, Modo, Manual, Auto string
		Alvos                                                                                      []alvoView
		EhAuto                                                                                     bool
		Segredos                                                                                   segredosView
		Abertos                                                                                    []miniPedido
		Voltar, AbertosTitulo, AbertosNenhum, VerTodos                                             string
	}{inbox.NovoTitulo, inbox.NovoSub, inbox.NovoPara, inbox.NovoParaPh, inbox.NovoCampoTitulo, inbox.NovoCampoTexto, inbox.NovoEnviar,
		inbox.NovoSemAgentes, inbox.DetSeuModo, inbox.ModoManual, inbox.ModoAuto, lista, d.perfil.DefaultMode == string(domain.Auto),
		segredosView{Substituir: inbox.RevSubstituir}, emAberto(todos),
		inbox.DetVoltar, inbox.AbertosTitulo, inbox.AbertosNenhum, inbox.VerTodos})
}

var iconPNG = sync.OnceValue(func() []byte { return brand.PNGSize(64) })

// static serves the three files of the page; nothing else is read from disk.
func (w *Server) static(rw http.ResponseWriter, r *http.Request) {
	var body []byte
	var tipo string
	switch name := r.PathValue("arquivo"); name {
	case "app.css", "app.js":
		b, err := fs.ReadFile(assets, "assets/static/"+name)
		if err != nil {
			w.erro(rw, http.StatusNotFound, "Não encontrado.", "")
			return
		}
		body, tipo = b, "text/css; charset=utf-8"
		if name == "app.js" {
			tipo = "text/javascript; charset=utf-8"
		}
	case "icon.png":
		body, tipo = iconPNG(), "image/png"
	default:
		w.erro(rw, http.StatusNotFound, "Não encontrado.", "")
		return
	}
	rw.Header().Set("Content-Type", tipo)
	_, _ = rw.Write(body)
}
