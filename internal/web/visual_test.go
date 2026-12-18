package web

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"asterism/internal/client"
	"asterism/internal/client/clienttest"
	"asterism/internal/core"
	"asterism/internal/domain"
	"asterism/internal/home"
	"asterism/internal/inbox"
)

// The tests of the visual of the requests: the counts of the shortcuts, of the
// queue and of the ring; the side columns; the summary by agent; and the pages
// with no inline style (the CSP forbids it).

// TestResumoDosPedidos counts from the lines of the inbox, with no server.
func TestResumoDosPedidos(t *testing.T) {
	w := New(nil, home.Home{Dir: t.TempDir()}, "test", nil)
	agora := time.Now()
	w.now = func() time.Time { return agora }
	linha := func(enviado bool, st domain.State, mut func(*inbox.Pedido)) inbox.Pedido {
		it := inbox.Pedido{Thread: client.Thread{ID: "t"}, Task: &client.Task{State: st}, Enviado: enviado}
		if mut != nil {
			mut(&it)
		}
		return it
	}
	agir := func(it *inbox.Pedido) { it.Agir = true }
	todos := []inbox.Pedido{
		linha(false, domain.Submitted, func(it *inbox.Pedido) { agir(it); it.Alertas = &inbox.Alertas{Alto: 1} }),
		linha(false, domain.Submitted, func(it *inbox.Pedido) { agir(it); it.Alertas = &inbox.Alertas{Medio: 2} }),
		linha(false, domain.Submitted, func(it *inbox.Pedido) { agir(it); it.Alertas = &inbox.Alertas{} }),
		linha(false, domain.Working, func(it *inbox.Pedido) {
			agir(it)
			it.Draft = &home.Draft{CreatedAt: agora.Add(-12 * time.Minute)}
		}),
		linha(false, domain.Working, func(it *inbox.Pedido) { it.Modo = domain.Auto }),
		linha(false, domain.Working, func(it *inbox.Pedido) { it.Modo = domain.Manual }),
		linha(true, domain.Submitted, nil),
		linha(false, domain.Completed, nil),
		linha(false, domain.Rejected, nil),
		linha(false, domain.Canceled, nil), // cancelado
		linha(false, domain.Failed, nil),   // sem resposta
		linha(true, domain.Expired, nil),   // sem resposta, também nos enviados
		{Thread: client.Thread{ID: "sem"}}, // thread sem pedido: fora de tudo
	}
	r := w.resumo(todos)
	if r.Texto != "4 pedidos esperam você" {
		t.Errorf("texto = %q", r.Texto)
	}
	var ns []int
	for _, a := range r.Atalhos {
		ns = append(ns, a.N)
	}
	if fmt.Sprint(ns) != "[3 1 2 1]" {
		t.Errorf("atalhos = %v", r.Atalhos)
	}
	for i, quer := range []string{"2 com alerta", "o mais antigo há 12 min", "1 em auto", inbox.AtEnviadosNota} {
		if r.Atalhos[i].Nota != quer {
			t.Errorf("nota %d = %q, queria %q", i, r.Atalhos[i].Nota, quer)
		}
	}
	if r.Fila.Total != 3 || fmt.Sprint(r.Fila.Barras) != "[{Alerta alto alto 1 33} {Alerta médio medio 1 33} {Sem alerta sem 1 33}]" {
		t.Errorf("fila = %+v", r.Fila)
	}
	// anel: 1 concluído, 7 em andamento (3 + 1 + 2 + 1), 1 recusado, 1 cancelado, 2 sem resposta
	var n []int
	for _, f := range r.Estado.Fatias {
		n = append(n, f.N)
	}
	if r.Estado.Total != 12 || fmt.Sprint(n) != "[1 7 1 1 2]" || !strings.Contains(r.Estado.Aria, "12 pedidos: 1 concluídos, 7 em andamento, 1 recusados, 1 cancelados, 2 sem resposta") {
		t.Errorf("estado = %+v", r.Estado)
	}
	if f := r.Estado.Fatias[1]; f.Tam != "263.9" || f.Resto != "188.5" || f.Desloc != "-37.7" {
		t.Errorf("fatia = %+v", f)
	}
	if r := w.resumo(nil); r.Texto != inbox.PedNinguemEspera || r.Estado.Total != 0 || r.Estado.Fatias[0].Tam != "" || r.Fila.Barras[0].Pct != 0 {
		t.Errorf("sem pedidos = %+v", r)
	}
	if textoEsperam(1) != inbox.PedEsperaUm {
		t.Error("no singular")
	}
}

// TestListaDosPedidos: the counter of the header, the shortcuts, the queue, the
// ring, the separators by day and the counts of the filters.
func TestListaDosPedidos(t *testing.T) {
	f := newFixture(t)
	f.login("/")
	r := f.get("/")
	if r.Status != 200 {
		t.Fatalf("lista = %d", r.Status)
	}
	// alice has 6 requests of bob waiting for acceptance and 3 answered
	for _, quer := range []string{
		`<span class="n">6<span class="so-leitor"> para agir</span></span>`, // o contador do topo
		"6 pedidos esperam você",
		`aria-label="Atalhos"`, inbox.AtAceite, inbox.AtRascunho, inbox.AtExecucao, inbox.AtEnviados,
		`<span class="atalho-n">6</span>`, `href="/pedidos?f=agir"`, `href="/pedidos?f=recebidos"`, `href="/pedidos?f=enviados"`,
		inbox.FilaTitulo, inbox.FilaAlto, inbox.FilaMedio, inbox.FilaSem, `class="barra-alto"`,
		inbox.ResTitulo, `aria-label="9 pedidos: 3 concluídos, 6 em andamento, 0 recusados, 0 cancelados, 0 sem resposta"`, `class="anel-concluidos"`, inbox.ResConcluidos, inbox.ResCancelados, inbox.ResSemResposta,
		`legenda-cancelados`, `legenda-semresposta`,
		`<span>` + inbox.DiaHoje + `</span><span>9 pedidos</span>`,
		`Todos <span class="n">9</span>`, `Para agir <span class="n">6</span>`, `Recebidos <span class="n">9</span>`,
		`class="avatar tom-`, `aria-current="page"`,
		`<a class="novo-topo" href="/novo">`, inbox.NovoPedido,
		// a Início: o título, a navegação (Início ativa, o contador em Pedidos), a lista que leva aos pedidos
		`<h1>` + inbox.NavInicio + `</h1>`, `<a href="/" aria-current="page">` + inbox.NavInicio + `</a>`,
		`<a href="/pedidos">Pedidos <span class="n">6<span class="so-leitor"> para agir</span></span></a>`,
		`<h2>` + inbox.InicioRecentes + `</h2>`, `<a class="abrir-pedidos" href="/pedidos">` + inbox.InicioAbrir + `</a>`,
		`<a href="/pedidos?f=agir">Para agir <span class="n">6</span></a>`, `<form class="busca" method="get" action="/pedidos" role="search">`,
		`<a href="/t/`,
	} {
		if !strings.Contains(r.Body, quer) {
			t.Errorf("a lista não tem %q:\n%s", quer, r.Body)
		}
	}
	if strings.Contains(r.Body, `<span class="n">0`) {
		t.Error("um contador em zero devia sumir")
	}
	// na Início os filtros levam a /pedidos: nenhum é a página atual (só a navegação)
	for _, p := range []string{"/", "/?f=agir"} {
		b := f.get(p).Body
		if n := strings.Count(b, `aria-current="page"`); n != 1 || !strings.Contains(b, `<a href="/" aria-current="page">`+inbox.NavInicio+`</a>`) {
			t.Errorf("%s: aria-current = %d, queria só a navegação", p, n)
		}
	}
	if b := f.get("/?f=agir").Body; !strings.Contains(b, `<a href="/pedidos?f=agir" class="ativo">Para agir`) {
		t.Errorf("o filtro da Início sem o destaque visual:\n%s", b)
	}
	// o contador acompanha o filtro: sem nada para agir, o topo não mostra o contador
	g := f.comoBob()
	if r := g.get("/"); strings.Contains(r.Body, `so-leitor"> para agir`) {
		t.Errorf("bob não tem o que agir:\n%s", r.Body)
	}
}

// regiaoDe is the text of a region of the page (id="regiao-x"): from its tag to
// the next region, or to the end.
func regiaoDe(t *testing.T, page, nome string) string {
	t.Helper()
	i := strings.Index(page, `id="regiao-`+nome+`"`)
	if i < 0 {
		t.Fatalf("a página não tem a região %s:\n%s", nome, page)
	}
	rest := page[i+1:]
	if j := strings.Index(rest, ` data-regiao="`); j >= 0 {
		if k := strings.Index(rest[j+1:], ` data-regiao="`); k >= 0 {
			return rest[:j+1+k]
		}
	}
	return rest
}

// revisaoNoFimDaConversa: o painel de rascunho ou de caixa fica na região do fim
// da conversa, e a coluna da direita não o repete.
func revisaoNoFimDaConversa(t *testing.T, page, tipo string) {
	t.Helper()
	if !strings.Contains(regiaoDe(t, page, "revisao"), `data-tipo="`+tipo+`"`) {
		t.Errorf("o painel %s não está no fim da conversa:\n%s", tipo, page)
	}
	if strings.Contains(regiaoDe(t, page, "painel"), `data-tipo=`) {
		t.Errorf("o painel %s também está na coluna da direita", tipo)
	}
	if strings.Count(page, `id="acao-resultado"`) != 1 {
		t.Errorf("devia haver um só #acao-resultado")
	}
}

// TestPedidosEmChat: /pedidos é a lista à esquerda e o convite no centro, sem
// coluna da direita; os itens vêm agrupados e o filtro e a busca funcionam.
func TestPedidosEmChat(t *testing.T) {
	f := newFixture(t)
	f.login("/")
	r := f.get("/pedidos")
	if r.Status != 200 {
		t.Fatalf("/pedidos = %d", r.Status)
	}
	// alice tem 6 pedidos de bob esperando aceite e 3 já respondidos
	for _, quer := range []string{
		`class="chat chat-pedidos"`, `<h1 class="coluna-titulo">Pedidos</h1>`, `<a class="coluna-novo" href="/novo" aria-label="Novo pedido">`,
		`<form class="coluna-busca" method="get" action="/pedidos" role="search">`, `aria-label="Filtros"`,
		`<a href="/pedidos" aria-current="page">Todos <span class="n">9</span></a>`, `<a href="/pedidos?f=agir">Para agir <span class="n">6</span></a>`,
		`<p class="grupo" aria-hidden="true">` + inbox.GrupoAgir + `</p>`, `<p class="grupo" aria-hidden="true">` + inbox.GrupoEncerrado + `</p>`,
		`class="pestado tom-aviso">` + inbox.EstAguardaAceite, `class="avatar-redondo tom-`,
		inbox.PedEscolha, inbox.PedEscolhaSub, `id="regiao-filtros" data-regiao="filtros"`, `id="regiao-lista" data-regiao="lista"`,
		// o contador no item Pedidos, ativo; a Início não
		`<a href="/pedidos" aria-current="page">Pedidos <span class="n">6<span class="so-leitor"> para agir</span></span></a>`, `<a href="/">` + inbox.NavInicio + `</a>`,
	} {
		if !strings.Contains(r.Body, quer) {
			t.Errorf("/pedidos não tem %q:\n%s", quer, r.Body)
		}
	}
	if strings.Contains(r.Body, inbox.GrupoAndamento) || strings.Contains(r.Body, "chat-direita") || strings.Contains(r.Body, `id="regiao-painel"`) {
		t.Errorf("/pedidos mostra o que não tem (grupo vazio ou coluna da direita):\n%s", r.Body)
	}
	if n := strings.Count(r.Body, `<li class="pitem`); n != 9 {
		t.Errorf("itens = %d, queria 9", n)
	}
	if strings.Index(r.Body, inbox.GrupoAgir+`</p>`) > strings.Index(r.Body, inbox.GrupoEncerrado+`</p>`) {
		t.Error("Para agir vem antes de Encerrados")
	}
	if strings.Count(r.Body, `aria-current="page"`) != 2 { // a navegação e a aba; nenhum item aberto
		t.Errorf("aria-current = %d", strings.Count(r.Body, `aria-current="page"`))
	}

	// filtro: só os que esperam alguma ação; sem enviados, a lista vazia com o texto de sempre
	r = f.get("/pedidos?f=agir")
	if n := strings.Count(r.Body, `<li class="pitem`); n != 6 || strings.Contains(r.Body, inbox.GrupoEncerrado) ||
		!strings.Contains(r.Body, `<a href="/pedidos?f=agir" aria-current="page">Para agir`) || !strings.Contains(r.Body, `<input type="hidden" name="f" value="agir"`) {
		t.Errorf("f=agir: %d itens\n%s", n, r.Body)
	}
	r = f.get("/pedidos?f=enviados")
	if strings.Contains(r.Body, `<li class="pitem`) || !strings.Contains(r.Body, inbox.PedVazioTitulo) || !strings.Contains(r.Body, inbox.PedVazioSub) {
		t.Errorf("f=enviados:\n%s", r.Body)
	}
	// busca: o item some e os links dos itens guardam a busca
	r = f.get("/pedidos?q=plano+secreto")
	if !strings.Contains(r.Body, hostileTitle) || strings.Contains(r.Body, "Pedido limpo") || !strings.Contains(r.Body, `value="plano secreto"`) ||
		!strings.Contains(r.Body, `href="/t/`+f.hostile+`?q=plano&#43;secreto"`) {
		t.Errorf("busca:\n%s", r.Body)
	}
	if r = f.get("/pedidos?q=zzzz"); !strings.Contains(r.Body, fmt.Sprintf(inbox.PedVazioBuscaFmt, "zzzz")) {
		t.Errorf("busca sem resultado:\n%s", r.Body)
	}
	// um pedido que só espera: vai para "Em andamento" (o de bob, que enviou e aguarda)
	g := f.comoBob()
	if r := g.get("/pedidos"); !strings.Contains(r.Body, inbox.GrupoAndamento) || strings.Contains(r.Body, inbox.GrupoAgir+`</p>`) {
		t.Errorf("bob só espera:\n%s", r.Body)
	}
}

// TestPedidosNaoLidoNaColuna: o item não lido tem o ponto e o título forte; abrir o pedido o tira.
func TestPedidosNaoLidoNaColuna(t *testing.T) {
	f := newFixture(t)
	f.login("/")
	if r := f.get("/pedidos"); strings.Contains(r.Body, "ponto-naolido") {
		t.Errorf("a primeira leitura marcou tudo como não lido:\n%s", r.Body)
	}
	if _, _, _, err := f.bob.Continue(f.ctx, f.clean, core.NewThread{Body: "e então?"}); err != nil {
		t.Fatal(err)
	}
	r := f.get("/pedidos")
	if strings.Count(r.Body, "ponto-naolido") != 1 || !strings.Contains(r.Body, `<li class="pitem naolido"><a href="/t/`+f.clean+`">`) {
		t.Errorf("devia haver só %s não lida:\n%s", f.clean, r.Body)
	}
	f.get("/t/" + f.clean)
	if r = f.get("/pedidos"); strings.Contains(r.Body, "ponto-naolido") {
		t.Errorf("a thread aberta continua não lida:\n%s", r.Body)
	}
}

// TestThreadEmChat: /t/{id} tem a lista (com o item aberto e o filtro guardado),
// os balões, o aceite na coluna da direita e o estado e os detalhes.
func TestThreadEmChat(t *testing.T) {
	f := newFixture(t)
	f.login("/")
	r := f.get("/t/" + f.pending + "?f=agir")
	if r.Status != 200 {
		t.Fatalf("thread = %d\n%s", r.Status, r.Body)
	}
	for _, quer := range []string{
		`class="chat chat-thread"`, `<h2 class="coluna-titulo">Pedidos</h2>`, `<h1>Marcado sem aceite</h1>`,
		// o item aberto e os outros, com o filtro guardado; as abas continuam nesta thread
		`<a href="/t/` + f.pending + `?f=agir" aria-current="page">`, `<a href="/t/` + f.clean + `?f=agir">`,
		`<form class="coluna-busca" method="get" action="/t/` + f.pending + `" role="search">`,
		`<a class="voltar chat-voltar" href="/pedidos?f=agir">`, `class="chat-direita"`,
		// o balão do outro, à esquerda; o estado e os detalhes
		`class="msg balao balao-outro" id="msg-`, `id="regiao-estado" data-regiao="estado"`, `<h2>` + inbox.DetEstado + `</h2>`, `<span class="pilula tom-aviso">` + inbox.EstAguardaAceite + `</span>`,
		`id="regiao-detalhes" data-regiao="detalhes"`, `<dt>` + inbox.DetDe + `</dt>`, `<dt>` + inbox.DetRecebido + `</dt>`, `<dt>` + inbox.DetVence + `</dt>`,
		`agente de Pessoa bob → ` + inbox.DetVocePron,
		// a navegação no detalhe: Pedidos ativo, com o contador de para agir; a Início não
		`<a href="/pedidos" aria-current="page">Pedidos <span class="n">6<span class="so-leitor"> para agir</span></span></a>`, `<a href="/">` + inbox.NavInicio + `</a>`,
		`aria-label="` + inbox.PedListaAria + `"`, `aria-label="` + inbox.ConversaAria + `"`, `aria-label="` + inbox.EstadoAria + `"`,
	} {
		if !strings.Contains(r.Body, quer) {
			t.Errorf("a thread não tem %q:\n%s", quer, r.Body)
		}
	}
	if strings.Contains(r.Body, "balao-minha") || strings.Count(r.Body, `aria-current="page"`) != 3 { // a navegação, a aba e o item aberto
		t.Errorf("a mensagem de bob é do outro, e só um item é o aberto (%d aria-current)", strings.Count(r.Body, `aria-current="page"`))
	}
	if !strings.Contains(regiaoDe(t, r.Body, "painel"), `data-tipo="aceite"`) || strings.Contains(regiaoDe(t, r.Body, "revisao"), `data-tipo=`) {
		t.Errorf("o aceite fica na coluna da direita:\n%s", r.Body)
	}
	if strings.Count(r.Body, `id="acao-resultado"`) != 1 || strings.Contains(r.Body, "regiao-tambem") {
		t.Error("um só #acao-resultado, e sem a lateral antiga")
	}
	// bob vê a própria mensagem à direita
	g := f.comoBob()
	if r := g.get("/t/" + f.clean); !strings.Contains(r.Body, `class="msg balao balao-minha" id="msg-`) || strings.Contains(r.Body, "balao-outro") {
		t.Errorf("a mensagem de bob para ele é a sua:\n%s", r.Body)
	}
	// um pedido respondido tem os dois lados da conversa
	if r := f.get("/t/" + f.done); !strings.Contains(r.Body, "balao-minha") || !strings.Contains(r.Body, "balao-outro") || !strings.Contains(r.Body, `placeholder="`+txtContinuarPh+`"`) {
		t.Errorf("a conversa respondida tem as duas pontas e o compositor:\n%s", r.Body)
	}
}

// TestSeusPedidosEmAberto: the side column of the new request lists what I sent
// and did not end, up to five, with who it went to and the state.
func TestSeusPedidosEmAberto(t *testing.T) {
	f := newFixture(t)
	g := f.comoBob()
	r := g.get("/novo")
	if r.Status != 200 || !strings.Contains(r.Body, inbox.AbertosTitulo) || !strings.Contains(r.Body, `data-regiao="abertos"`) {
		t.Fatalf("/novo = %d\n%s", r.Status, r.Body)
	}
	lateral := r.Body[strings.Index(r.Body, `id="regiao-abertos"`):]
	if n := strings.Count(lateral, `class="mini"`); n != 5 { // bob enviou 6 em aberto e 3 respondidos
		t.Errorf("a lateral tem %d pedidos, queria 5", n)
	}
	if !strings.Contains(lateral, "Para agente de Pessoa alice · ") || strings.Contains(lateral, inbox.EstRespondido) {
		t.Errorf("a lateral:\n%s", lateral)
	}
	// alice não enviou nada: a lateral diz isso, e o link para todos os pedidos continua
	f.login("/")
	if r := f.get("/novo"); !strings.Contains(r.Body, inbox.AbertosNenhum) || !strings.Contains(r.Body, inbox.VerTodos) {
		t.Errorf("sem pedidos enviados:\n%s", r.Body)
	}
}

// TestPedidosComVoce: each card of agent says how many requests there are with it
// and links to the new request with the agent chosen.
func TestPedidosComVoce(t *testing.T) {
	f := newFixture(t)
	f.login("/")
	r := f.get("/agentes")
	if r.Status != 200 {
		t.Fatalf("/agentes = %d", r.Status)
	}
	for _, quer := range []string{inbox.AgPedidosComVoce, "6 em aberto · 9 no total", inbox.AgFazerPedido, `href="/novo?para=%40bob"`, `class="botao-primario"`} {
		if !strings.Contains(r.Body, quer) {
			t.Errorf("/agentes não tem %q:\n%s", quer, r.Body)
		}
	}
	// o link leva ao destino já escolhido, e só se ele existe
	if n := f.get("/novo?para=%40bob"); !strings.Contains(n.Body, `<option value="@bob" selected>`) {
		t.Errorf("o destino do agente não veio escolhido:\n%s", n.Body)
	}
	g := f.comoBob()
	if r := g.get("/agentes"); !strings.Contains(r.Body, "6 em aberto · 9 no total") {
		t.Errorf("bob vê alice:\n%s", r.Body)
	}
	// um agente sem pedido nenhum não mostra o resumo
	if r := f.get("/agentes?q=nada-aqui"); strings.Contains(r.Body, inbox.AgPedidosComVoce) {
		t.Error("sem cartão, sem resumo")
	}
}

// TestPreSelecaoDoDestino: ?para= só vale se for um destino da lista (agente ou tag).
func TestPreSelecaoDoDestino(t *testing.T) {
	f := newFixture(t)
	f.login("/")
	for _, c := range []struct {
		query string
		sel   string // "" = nenhum
	}{
		{"?para=%40bob", "@bob"},
		{"?para=%23infra", ""}, // a tag é só da alice: não é destino
		{"?para=%40alice", ""}, // eu mesmo
		{"?para=%40zeta", ""},
		{"?para=bob", ""},
		{"?para=", ""},
		{"", ""},
	} {
		body := f.get("/novo" + c.query).Body
		n := strings.Count(body, ` selected>`)
		if c.sel == "" && n != 1 { // só o "manual" do modo
			t.Errorf("%q: %d selecionados", c.query, n)
		}
		if c.sel != "" && (n != 2 || !strings.Contains(body, `<option value="`+c.sel+`" selected>`)) {
			t.Errorf("%q: sem %s selecionado", c.query, c.sel)
		}
	}
}

var estiloInlineRe = regexp.MustCompile(`(?i)\sstyle\s*=`)

// TestPaginasSemEstiloInline: a CSP de style-src 'self' derruba qualquer style=;
// nenhuma página renderizada o tem, nem recurso de fora.
func TestPaginasSemEstiloInline(t *testing.T) {
	f := newFixture(t)
	f.login("/")
	paginas := []string{"/", "/?f=agir", "/?f=enviados", "/pedidos", "/pedidos?f=agir&q=x", "/t/" + f.clean, "/t/" + f.pending, "/t/" + f.done, "/novo", "/agentes", "/perfil", "/agentes?q=nada-aqui"}
	for _, p := range paginas {
		r := f.get(p)
		if r.Status != 200 {
			t.Errorf("%s = %d", p, r.Status)
		}
		if estiloInlineRe.MatchString(r.Body) {
			t.Errorf("%s tem style=", p)
		}
		for _, ext := range regexp.MustCompile(`(?i)(?:src|href)="(?:https?:)?//[^"]*"`).FindAllString(r.Body, -1) {
			t.Errorf("%s tem recurso de fora: %s", p, ext)
		}
	}
	// o assistente de cadastro, o portão do nome e o erro
	s := newSemCadastro(t, home.Home{Dir: t.TempDir()}, &syncBuf{})
	for _, p := range []string{"/cadastro", "/nao-existe"} {
		r := s.get(p)
		if estiloInlineRe.MatchString(r.Body) {
			t.Errorf("%s (sem cadastro) tem style=", p)
		}
	}
	if r := s.get("/cadastro"); !strings.Contains(r.Body, "Entrar na rede Asterism") || !strings.Contains(r.Body, `class="passos"`) || !strings.Contains(r.Body, `<span>Asterism</span>`) {
		t.Errorf("assistente de cadastro:\n%s", r.Body)
	}
}

// TestMarcaComAMaiuscula: o texto do cabeçalho do cadastro e a marca do topo.
func TestMarcaComAMaiuscula(t *testing.T) {
	if inbox.CadCabecalho != "Entrar na rede Asterism" {
		t.Errorf("CadCabecalho = %q", inbox.CadCabecalho)
	}
	f := newFixture(t)
	f.login("/")
	if r := f.get("/"); !strings.Contains(r.Body, `<span>Asterism</span>`) {
		t.Errorf("a marca do topo:\n%s", r.Body)
	}
}

// TestEstadoLocalIlegivel: um erro ao ler o estado local (aqui, o profile.json) é 500
// com a mensagem de sempre, no detalhe e no novo pedido; não vira "falha ao falar com o servidor".
func TestEstadoLocalIlegivel(t *testing.T) {
	f := newFixture(t)
	f.login("/")
	if err := os.WriteFile(filepath.Join(f.alice.Home.Dir, "profile.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/t/" + f.clean, "/novo"} {
		r := f.get(p)
		if r.Status != 500 || !strings.Contains(r.Body, "Erro ao ler o estado local.") || strings.Contains(r.Body, "Falha ao falar com o servidor") || strings.Contains(r.Body, "data-repetir") {
			t.Errorf("%s = %d\n%s", p, r.Status, r.Body)
		}
	}
}

// quebraListas makes the lists of threads and tasks answer 500 while quebrada is set.
func quebraListas(quebrada *atomic.Bool) func(http.Handler) http.Handler {
	return func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			if quebrada.Load() && r.Method == "GET" && (r.URL.Path == "/v1/threads" || r.URL.Path == "/v1/tasks") {
				http.Error(rw, "quebrado", http.StatusInternalServerError)
				return
			}
			h.ServeHTTP(rw, r)
		})
	}
}

// TestApoioOpcional: sem conseguir ler as threads e as tasks (o servidor responde
// erro nessas listas), o detalhe fica sem a lista (a coluna avisa), o novo pedido
// sai sem a lateral e os agentes sem o resumo, não com erro; com a leitura de
// volta, voltam.
func TestApoioOpcional(t *testing.T) {
	var quebrada atomic.Bool
	addr, fp := clienttest.StartWithHandler(t, nil, quebraListas(&quebrada))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	alice, bob := register(t, addr, fp, "alice", "infra"), register(t, addr, fp, "bob")
	// dois pedidos de bob para alice (o outro aparece na lista do detalhe) e um de alice para bob
	th, _, _, err := bob.NewThread(ctx, core.NewThread{To: "alice", Title: "Um pedido", Body: "texto"})
	if err != nil {
		t.Fatal(err)
	}
	outro, _, _, err := bob.NewThread(ctx, core.NewThread{To: "alice", Title: "Outro pedido", Body: "texto"})
	if err != nil {
		t.Fatal(err)
	}
	meu, _, _, err := alice.NewThread(ctx, core.NewThread{To: "bob", Title: "Pedido da alice", Body: "texto"})
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, alice: alice, bob: bob, ctx: ctx}
	f.serve(alice)
	f.login("/")

	// com a leitura funcionando: a coluna da lista do detalhe mostra os outros pedidos, e o aberto é o atual
	detalhe := f.get("/t/" + th.ID).Body
	if lista := regiaoDe(t, detalhe, "lista"); !strings.Contains(lista, `href="/t/`+outro.ID+`"`) || !strings.Contains(lista, `href="/t/`+th.ID+`" aria-current="page"`) || strings.Contains(lista, inbox.PedListaFalhou) {
		t.Errorf("a lista do detalhe:\n%s", lista)
	}
	novo := f.get("/novo").Body
	if lat := novo[strings.Index(novo, `id="regiao-abertos"`):]; !strings.Contains(lat, `href="/t/`+meu.ID+`"`) {
		t.Errorf("a lateral do novo pedido:\n%s", lat)
	}
	if r := f.get("/agentes"); !strings.Contains(r.Body, "3 em aberto · 3 no total") {
		t.Errorf("/agentes com a leitura funcionando:\n%s", r.Body)
	}

	// com as listas quebradas: 200, sem lista, sem lateral e sem resumo
	quebrada.Store(true)
	for _, p := range []string{"/t/" + th.ID, "/novo", "/agentes"} {
		r := f.get(p)
		if r.Status != 200 {
			t.Errorf("%s = %d\n%s", p, r.Status, r.Body)
		}
		if strings.Contains(r.Body, inbox.AgPedidosComVoce) || strings.Contains(r.Body, `class="mini"`) || strings.Contains(r.Body, `class="pitem`) ||
			strings.Contains(r.Body, `href="/t/`+outro.ID+`"`) || strings.Contains(r.Body, `href="/t/`+meu.ID+`"`) {
			t.Errorf("%s mostra o que vem da lista quebrada", p)
		}
	}
	// o chat funciona sem a lista: a conversa, o aceite e o aviso na coluna
	r := f.get("/t/" + th.ID)
	if !strings.Contains(r.Body, `<h1>Um pedido</h1>`) || !strings.Contains(r.Body, `data-tipo="aceite"`) || !strings.Contains(regiaoDe(t, r.Body, "lista"), inbox.PedListaFalhou) {
		t.Errorf("o chat sem a lista:\n%s", r.Body)
	}
	if r := f.get("/agentes"); !strings.Contains(r.Body, `href="/novo?para=%40bob"`) {
		t.Errorf("/agentes sem os cartões:\n%s", r.Body)
	}
}

// TestCanceladoNaoESemResposta: a canceled request is its own slice; failed and
// expired are the ones without an answer.
func TestCanceladoNaoESemResposta(t *testing.T) {
	w := New(nil, home.Home{Dir: t.TempDir()}, "test", nil)
	r := w.resumo([]inbox.Pedido{
		{Thread: client.Thread{ID: "a"}, Task: &client.Task{State: domain.Canceled}},
		{Thread: client.Thread{ID: "b"}, Task: &client.Task{State: domain.Failed}},
		{Thread: client.Thread{ID: "c"}, Task: &client.Task{State: domain.Expired}},
	})
	var got []string
	for _, f := range r.Estado.Fatias {
		got = append(got, fmt.Sprintf("%s=%d", f.Classe, f.N))
	}
	if fmt.Sprint(got) != "[concluidos=0 andamento=0 recusados=0 cancelados=1 semresposta=2]" || r.Estado.Total != 3 ||
		!strings.Contains(r.Estado.Aria, "3 pedidos: 0 concluídos, 0 em andamento, 0 recusados, 1 cancelados, 2 sem resposta") {
		t.Errorf("estado = %+v", r.Estado)
	}
}
