package inbox

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/url"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"asterism/internal/client"
	"asterism/internal/core"
	"asterism/internal/domain"
	"asterism/internal/home"
	"asterism/internal/precheck"
)

func TestSituacao(t *testing.T) {
	refusal := &home.Draft{Kind: home.DraftRefusal}
	segredo := &home.Draft{Kind: home.DraftResponse, Held: core.HeldSecret}
	rounds := &home.Draft{Kind: home.DraftInput, Held: core.HeldRounds}
	comum := &home.Draft{Kind: home.DraftResponse}
	sub := client.Task{State: domain.Submitted, Actions: []domain.Action{domain.Accept, domain.Reject}}
	st := func(s domain.State) client.Task { return client.Task{State: s} }
	for _, c := range []struct {
		nome    string
		enviado bool
		k       client.Task
		d       *home.Draft
		o       *home.Outbox
		fase    string
		want    string
		tom     Tom
	}{
		{"recebido aguarda aceite", false, sub, nil, nil, "", "Aguarda aceite", TomAzul},
		{"sem ação de aceite", false, client.Task{State: domain.Submitted}, nil, nil, "", "Aguarda aceite", TomNeutro},
		{"recusa sugerida", false, st(domain.Working), refusal, nil, "", "Avaliador sugere recusa", TomAviso},
		{"segredo", false, st(domain.Working), segredo, nil, "", "Revisão sua · segredo", TomRuim},
		{"voltas", false, st(domain.Working), rounds, nil, "", "Revisão sua", TomAzul},
		{"revisão", false, st(domain.Working), comum, nil, "", "Revisão sua", TomAzul},
		{"avaliando", false, st(domain.Working), nil, nil, "eval", "Avaliando", TomAzul},
		{"executando", false, st(domain.Working), nil, nil, "run", "Executando", TomAzul},
		{"sem fase", false, st(domain.Working), nil, nil, "", "Executando", TomAzul},
		{"aguardando contexto", false, st(domain.InputRequired), nil, nil, "", "Aguardando contexto", TomAzul},
		{"aprovação", true, st(domain.Working), nil, &home.Outbox{}, "", "Aprovação sua", TomAviso},
		{"aguarda contexto", true, st(domain.InputRequired), nil, nil, "", "Aguarda contexto", TomAzul},
		{"aguardando agente", true, st(domain.Working), nil, nil, "", "Aguardando atlas", TomNeutro},
		{"aguardando submitted", true, st(domain.Submitted), nil, nil, "", "Aguardando atlas", TomNeutro},
		{"respondido", true, st(domain.Completed), nil, nil, "", "Respondido", TomOk},
		{"recusado", false, st(domain.Rejected), nil, nil, "", "Recusado", TomNeutro},
		{"cancelado", true, st(domain.Canceled), nil, nil, "", "Cancelado", TomNeutro},
		{"falhou", false, st(domain.Failed), nil, nil, "", "Falhou", TomRuim},
		{"expirou", true, st(domain.Expired), nil, &home.Outbox{}, "", "Expirou", TomNeutro},
	} {
		got, tom := Situacao(c.enviado, c.k, c.d, c.o, c.fase, "atlas")
		if got != c.want || tom != c.tom {
			t.Errorf("%s: %q/%v, want %q/%v", c.nome, got, tom, c.want, c.tom)
		}
	}
	if got, _ := Situacao(true, st(domain.Working), nil, nil, "", ""); got != "Aguardando agente" {
		t.Errorf("sem nome do agente = %q", got)
	}
	// todo estado tem texto, dos dois lados
	for _, s := range []domain.State{domain.Submitted, domain.Working, domain.InputRequired, domain.Completed, domain.Rejected, domain.Failed, domain.Canceled, domain.Expired} {
		for _, enviado := range []bool{true, false} {
			if txt, _ := Situacao(enviado, client.Task{State: s}, nil, nil, "", ""); txt == "" {
				t.Errorf("estado %s (enviado=%v) sem texto", s, enviado)
			}
		}
	}
}

func TestFiltrarPedidos(t *testing.T) {
	todos := []Pedido{
		{Thread: client.Thread{ID: "1"}, Busca: "um alice", Agir: true},
		{Thread: client.Thread{ID: "2"}, Busca: "dois bob", Enviado: true},
		{Thread: client.Thread{ID: "3"}, Busca: "três bob"},
		{Thread: client.Thread{ID: "4"}, Busca: "quatro bob", Arquivado: true},
	}
	ids := func(l []Pedido) string {
		var s []string
		for _, p := range l {
			s = append(s, p.Thread.ID)
		}
		return strings.Join(s, "")
	}
	for _, c := range []struct {
		busca  string
		filtro int
		want   string
	}{
		{"", FiltroTodos, "123"}, {"", FiltroAgir, "1"}, {"", FiltroRecebidos, "13"}, {"", FiltroEnviados, "2"},
		{" BOB ", FiltroTodos, "23"}, {"bob", FiltroRecebidos, "3"}, {"zzz", FiltroTodos, ""},
		{"", FiltroArquivadas, "4"}, {"bob", FiltroArquivadas, "4"}, {"alice", FiltroArquivadas, ""},
	} {
		if got := ids(FiltrarPedidos(todos, c.busca, c.filtro)); got != c.want {
			t.Errorf("filtrar(%q, %d) = %q, want %q", c.busca, c.filtro, got, c.want)
		}
	}
	if ParaAgir(todos) != 1 {
		t.Errorf("ParaAgir = %d", ParaAgir(todos))
	}
	if Filtros[FiltroAgir] != "Para agir" || Filtros[FiltroEnviados] != "Enviados" || Filtros[FiltroArquivadas] != "Arquivadas" {
		t.Errorf("Filtros = %v", Filtros)
	}
}

func TestNovoPedido(t *testing.T) {
	agora := time.Now()
	agentes := map[string]client.Agent{
		"alice": {Name: "alice", PersonName: "Alice Souza"},
		"bob":   {Name: "bob", PersonName: "Bob Lima", AgentName: "atlas"},
		"carol": {Name: "carol", PersonName: "Carol Dias"},
	}
	th := func(id string) client.Thread {
		return client.Thread{ID: id, Title: "Título " + id, Tag: "infra", UpdatedAt: agora}
	}
	accept := []domain.Action{domain.Accept, domain.Reject}
	c := Contexto{Eu: "alice", Agentes: agentes, Lidos: map[string]time.Time{}}

	// recebido que espera aceite, com alertas, não lido
	k := client.Task{ID: "k1", ContextID: "t1", Requester: "bob", State: domain.Submitted, Actions: accept}
	c.Alertas = map[string]Alertas{"t1": {Alto: 1}}
	it := c.NovoPedido(th("t1"), &k)
	if it.Enviado || !it.Agir || !it.Naolido || it.Quem != "De atlas, agente de Bob Lima" || it.Rotulo != "atlas, agente de Bob Lima" ||
		it.Estado != "Aguarda aceite" || it.Tom != TomAzul || it.Alertas == nil || it.Alertas.Total() != 1 || it.Modo != "" {
		t.Errorf("recebido: %+v", it)
	}
	if !strings.Contains(it.Busca, "bob") || !strings.Contains(it.Busca, "título t1") || !strings.Contains(it.Busca, "infra") {
		t.Errorf("busca = %q", it.Busca)
	}
	// aberto ou lido: sem bolinha
	c.Selecionada = "t1"
	if c.NovoPedido(th("t1"), &k).Naolido {
		t.Error("a thread aberta é lida")
	}
	c.Selecionada, c.Lidos["t1"] = "", agora
	if c.NovoPedido(th("t1"), &k).Naolido {
		t.Error("a thread lida não tem bolinha")
	}
	c.Lidos["t1"] = agora.Add(-time.Second)
	if !c.NovoPedido(th("t1"), &k).Naolido {
		t.Error("atualizada depois de lida")
	}
	// executando aqui antes de o servidor responder: já é meu e está em andamento
	c.Rodando = map[string]string{"k1": "eval"}
	it = c.NovoPedido(th("t1"), &k)
	if !it.Rodando || it.Fase != "eval" || it.Estado != "Avaliando" || it.Task.State != domain.Working || it.Task.Assignee != "alice" || it.Agir {
		t.Errorf("rodando: %+v", it)
	}
	if k.State != domain.Submitted {
		t.Error("a task do servidor foi alterada")
	}
	c.Rodando, c.Alertas = nil, nil

	// meu pedido, com a mensagem do agente na caixa de saída: espera a minha aprovação
	ke := client.Task{ID: "k2", ContextID: "t2", Requester: "alice", Assignee: "bob", State: domain.Working, RequesterMode: domain.Manual}
	c.Outbox = map[string]home.Outbox{"k2": {TaskID: "k2"}}
	it = c.NovoPedido(th("t2"), &ke)
	if !it.Enviado || !it.Agir || it.Outbox == nil || it.Estado != "Aprovação sua" || it.Quem != "Para atlas, agente de Bob Lima" || it.Modo != domain.Manual {
		t.Errorf("enviado: %+v", it)
	}
	// o rascunho só vale se a task é minha
	c.Drafts = map[string]home.Draft{"k2": {TaskID: "k2"}}
	if c.NovoPedido(th("t2"), &ke).Draft != nil {
		t.Error("rascunho de task de outro")
	}
	// recebido que executo, com rascunho: espera a minha revisão
	kr := client.Task{ID: "k3", ContextID: "t3", Requester: "bob", Assignee: "alice", State: domain.Working, AssigneeMode: domain.Auto}
	c.Drafts["k3"] = home.Draft{TaskID: "k3", Kind: home.DraftResponse}
	it = c.NovoPedido(th("t3"), &kr)
	if it.Draft == nil || !it.Agir || it.Estado != "Revisão sua" || it.Modo != domain.Auto {
		t.Errorf("rascunho: %+v", it)
	}
	// grupo que carol aceitou: só acompanho
	kg := client.Task{ID: "k4", ContextID: "t4", Requester: "bob", Assignee: "carol", State: domain.Working}
	it = c.NovoPedido(th("t4"), &kg)
	if !it.Assumido || it.Agir || it.Estado != "Assumido por agente de Carol Dias" || it.Modo != "" {
		t.Errorf("assumido: %+v", it)
	}
	kg.State = domain.Completed
	if it = c.NovoPedido(th("t4"), &kg); it.Estado != "Respondido" {
		t.Errorf("assumido terminal: %q", it.Estado)
	}
	// thread sem pedido; grupo sem ninguém do outro lado
	it = c.NovoPedido(client.Thread{ID: "t5", Creator: "bob", Tag: "infra"}, nil)
	if it.Estado != "Sem pedido" || it.Tom != TomNeutro || it.Enviado || it.Quem != "De atlas, agente de Bob Lima" {
		t.Errorf("sem pedido: %+v", it)
	}
	it = c.NovoPedido(client.Thread{ID: "t6", Kind: domain.Group, Creator: "alice", Tag: "infra"}, nil)
	if !it.Enviado || it.Quem != "Para #infra" {
		t.Errorf("grupo sem destinatário: %+v", it)
	}
	// agente desconhecido: só o identificador
	it = c.NovoPedido(th("t7"), &client.Task{ID: "k7", Requester: "zed", State: domain.Submitted})
	if it.Rotulo != "zed" {
		t.Errorf("rótulo do desconhecido = %q", it.Rotulo)
	}
	// Pedidos monta na ordem das threads, com a task de cada uma
	ps := c.Pedidos([]client.Thread{th("a"), th("b")}, map[string]client.Task{"b": {ID: "kb", Requester: "bob", State: domain.Completed}})
	if len(ps) != 2 || ps[0].Task != nil || ps[1].Estado != "Respondido" {
		t.Errorf("Pedidos = %+v", ps)
	}
}

// TestAlvosSoTagsDeOutros: uma tag que só eu tenho deixaria o pedido sem quem aceite.
func TestAlvosSoTagsDeOutros(t *testing.T) {
	c := Contexto{Eu: "alice", Agentes: map[string]client.Agent{
		"alice": {Name: "alice", PersonName: "Alice Souza", Tags: []string{"infra", "so-minha"}},
		"bob":   {Name: "bob", PersonName: "Bob Lima", Tags: []string{"infra", "web"}},
		"carol": {Name: "carol", PersonName: "Carol", Tags: []string{"web"}},
	}}
	var got []string
	for _, a := range c.Alvos() {
		got = append(got, a.Rotulo)
	}
	if want := "agente de Bob Lima|agente de Carol|#infra|#web"; strings.Join(got, "|") != want {
		t.Fatalf("alvos = %q, queria %q", strings.Join(got, "|"), want)
	}
}

// TestAlvosRotulosIguais: rótulos iguais ganham o identificador, e a ordem é estável.
func TestAlvosRotulosIguais(t *testing.T) {
	c := Contexto{Eu: "alice", Agentes: map[string]client.Agent{
		"alice": {Name: "alice"},
		"bob2":  {Name: "bob2", PersonName: "Bob Lima", Tags: []string{"a"}},
		"bob1":  {Name: "bob1", PersonName: "Bob Lima", Tags: []string{"a"}},
		"zed":   {Name: "zed", PersonName: "Zed"},
	}}
	as := c.Alvos()
	var got []string
	for _, a := range as {
		got = append(got, a.Rotulo)
	}
	if want := "agente de Bob Lima (bob1)|agente de Bob Lima (bob2)|agente de Zed|#a"; strings.Join(got, "|") != want {
		t.Fatalf("alvos = %q, queria %q", strings.Join(got, "|"), want)
	}
	if as[0].To != "bob1" || as[3].Tag != "a" || as[3].To != "" {
		t.Errorf("alvos = %+v", as)
	}
}

func TestRotuloEHa(t *testing.T) {
	for _, c := range []struct{ pessoa, agente, nome, want string }{
		{"Maria Souza", "atlas", "maria", "atlas, agente de Maria Souza"},
		{"Maria Souza", "", "maria", "agente de Maria Souza"},
		{"", "atlas", "maria", "maria"}, // cadastro antigo: vale o identificador
		{"Maria\nSouza", "", "maria", "agente de Maria Souza"},
	} {
		if got := Rotulo(c.pessoa, c.agente, c.nome); got != c.want {
			t.Errorf("Rotulo(%q,%q,%q) = %q, want %q", c.pessoa, c.agente, c.nome, got, c.want)
		}
	}
	for d, want := range map[time.Duration]string{
		10 * time.Second: "agora", 5 * time.Minute: "5 min", 3 * time.Hour: "3 h", 49 * time.Hour: "2 d",
	} {
		if got := Ha(d); got != want {
			t.Errorf("Ha(%v) = %q, want %q", d, got, want)
		}
	}
	if got := NomeCurto(client.Agent{Name: "m", PersonName: "Maria", AgentName: "atlas"}); got != "atlas" {
		t.Errorf("NomeCurto = %q", got)
	}
	if got := NomeCurto(client.Agent{Name: "m", PersonName: "Maria"}); got != "Maria" {
		t.Errorf("NomeCurto sem agente = %q", got)
	}
	if got := NomeCurto(client.Agent{Name: "m"}); got != "m" {
		t.Errorf("NomeCurto só id = %q", got)
	}
}

func TestVence(t *testing.T) {
	for d, want := range map[time.Duration]string{
		-time.Minute:                   "venceu",
		5*time.Minute + 20*time.Second: "vence em 5 min",
		2*time.Hour + 5*time.Minute:    "vence em 2h05",
	} {
		if got := Vence(d); got != want {
			t.Errorf("Vence(%v) = %q, want %q", d, got, want)
		}
	}
}

// TestCorpoSeGrupo: só a thread de grupo leva o título ao corpo de um aviso.
func TestCorpoSeGrupo(t *testing.T) {
	g := client.Thread{Kind: domain.Group, Title: "título do grupo\ncom quebra"}
	d := client.Thread{Kind: domain.Direct, Title: "título da direta"}
	if got := CorpoSeGrupo(g, "Aprove ou descarte a mensagem de “%s”.", ""); got != "Aprove ou descarte a mensagem de “título do grupo com quebra”." {
		t.Errorf("grupo = %q", got)
	}
	if got := CorpoSeGrupo(d, "Aprove %s", "genérico"); got != "genérico" || strings.Contains(got, "direta") {
		t.Errorf("direta = %q", got)
	}
	if got := CorpoSeGrupo(client.Thread{Kind: domain.Group}, "%s", "x"); got != "x" {
		t.Errorf("grupo sem título = %q", got)
	}
}

func TestPainel(t *testing.T) {
	agora := time.Date(2026, 12, 11, 10, 0, 0, 123456789, time.UTC)
	accept := []domain.Action{domain.Accept}
	for _, c := range []struct {
		nome  string
		it    Pedido
		tipo  PainelTipo
		chave string
		eu    bool
	}{
		{"sem pedido", Pedido{}, "", "", false},
		{"fim, executei", Pedido{Task: &client.Task{ID: "k", State: domain.Completed, Assignee: "alice"}}, PainelFim, "fim|k|completed|true", true},
		{"fim, enviado", Pedido{Enviado: true, Task: &client.Task{ID: "k", State: domain.Completed, Assignee: "alice"}}, PainelFim, "fim|k|completed|false", false},
		{"caixa", Pedido{Enviado: true, Task: &client.Task{ID: "k", State: domain.Working}, Outbox: &home.Outbox{CreatedAt: agora, Reason: "r"}},
			PainelCaixa, "caixa|k|working|100000.123456789|r", false},
		{"espera enviado", Pedido{Enviado: true, Task: &client.Task{ID: "k", State: domain.Working, AssigneeMode: domain.Auto}}, PainelEspera, "esp|k|working|auto", false},
		{"aceite", Pedido{Task: &client.Task{ID: "k", State: domain.Submitted, Actions: accept}}, PainelAceite, "aceite|k|0|0|manual", false},
		{"trabalho", Pedido{Task: &client.Task{ID: "k", State: domain.Working, Assignee: "alice"}, Fase: "run", Rodando: true, Modo: domain.Manual},
			PainelTrabalho, "trab|k|run|true|manual", false},
		{"recusa", Pedido{Task: &client.Task{ID: "k", State: domain.Working, Assignee: "alice"}, Draft: &home.Draft{Kind: home.DraftRefusal, CreatedAt: agora}},
			PainelRecusa, "recusa|k|100000.123456789", false},
		{"rascunho", Pedido{Task: &client.Task{ID: "k", State: domain.Working, Assignee: "alice"}, Draft: &home.Draft{Kind: home.DraftResponse, CreatedAt: agora, Held: core.HeldSecret}, Modo: domain.Auto},
			PainelRascunho, "rev|k|100000.123456789|secret|auto", false},
		{"espera recebido", Pedido{Assumido: true, Task: &client.Task{ID: "k", State: domain.Working, Assignee: "carol", RequesterMode: domain.Manual}}, PainelEspera, "esp|k|working|manual|true", false},
		{"submetido sem ação", Pedido{Task: &client.Task{ID: "k", State: domain.Submitted}}, PainelEspera, "esp|k|submitted||false", false},
	} {
		d := Painel(c.it, "alice", nil, "manual")
		if d.Tipo != c.tipo || d.Chave != c.chave || d.EuExecutei != c.eu {
			t.Errorf("%s: %+v, queria %s %q %v", c.nome, d, c.tipo, c.chave, c.eu)
		}
	}
	// a contagem dos alertas muda a chave do aceite (o painel é refeito)
	it := Pedido{Task: &client.Task{ID: "k", State: domain.Submitted, Actions: accept}}
	fs := []precheck.Finding{{Level: precheck.High, Code: "shell"}, {Level: precheck.Medium, Code: "url"}, {Level: precheck.Info, Code: "x"}}
	if d := Painel(it, "alice", fs, "auto"); d.Chave != "aceite|k|1|1|auto" {
		t.Errorf("aceite com alertas = %q", d.Chave)
	}
}

func TestControleModo(t *testing.T) {
	vivo := &client.Task{State: domain.Working, AssigneeMode: domain.Auto, RequesterMode: domain.Manual}
	sub := &client.Task{State: domain.Submitted, AssigneeMode: domain.Auto, RequesterMode: domain.Manual}
	for _, c := range []struct {
		nome string
		it   Pedido
		want bool
	}{
		{"sem pedido", Pedido{}, false},
		{"terminal", Pedido{Task: &client.Task{State: domain.Completed}}, false},
		{"assumido", Pedido{Task: vivo, Assumido: true}, false},
		{"recebido que espera aceite", Pedido{Task: sub}, false},
		{"enviado que espera aceite", Pedido{Task: sub, Enviado: true}, true},
		{"recebido em andamento", Pedido{Task: vivo}, true},
	} {
		if got := ControleModo(c.it); got != c.want {
			t.Errorf("%s: ControleModo = %v", c.nome, got)
		}
	}
	if ModoDoOutro(Pedido{Task: vivo}) != domain.Manual || ModoDoOutro(Pedido{Task: vivo, Enviado: true}) != domain.Auto || ModoDoOutro(Pedido{}) != "" {
		t.Error("ModoDoOutro")
	}
	if ModoTexto(domain.Auto) != "Auto" || ModoTexto(domain.Manual) != "Manual" || ModoTexto("") != "Manual" {
		t.Error("ModoTexto")
	}
}

func TestTextoAchado(t *testing.T) {
	for _, c := range []struct {
		f    precheck.Finding
		want string
	}{
		{precheck.Finding{Code: "invisible"}, AchInvisivel},
		{precheck.Finding{Code: "injection", Detail: "ignore\ntudo"}, "Frase típica de injeção: “ignore tudo”."},
		{precheck.Finding{Code: "url", Detail: "http://x"}, "Endereço externo: http://x"},
		{precheck.Finding{Code: "tag-group", Detail: "infra"}, "Grupo #infra está nas suas tags."},
		{precheck.Finding{Code: "tag-none", Detail: "a, b"}, "Nenhuma das suas tags (a, b) aparece no pedido."},
		{precheck.Finding{Code: "novo"}, "novo"},
	} {
		if got := TextoAchado(c.f); got != c.want {
			t.Errorf("TextoAchado(%v) = %q, quero %q", c.f.Code, got, c.want)
		}
	}
	for l, want := range map[precheck.Level]string{precheck.High: "alto", precheck.Medium: "médio", precheck.OK: "ok", precheck.Info: "info"} {
		if got, _ := NivelTexto(l); got != want {
			t.Errorf("NivelTexto(%v) = %q", l, got)
		}
	}
	if _, tom := NivelTexto(precheck.High); tom != TomRuim {
		t.Errorf("tom do alto = %v", tom)
	}
	if TextoAlertas(1) != "1 alerta" || TextoAlertas(3) != "3 alertas" {
		t.Error("TextoAlertas")
	}
}

func TestMensagem(t *testing.T) {
	for k, want := range map[domain.MessageKind]string{
		domain.Request: "Pedido", domain.ContextRequest: "Pedido de contexto", domain.Context: "Contexto", domain.Response: "Resposta", "outro": "Informação",
	} {
		if got := TipoMensagem(k); got != want {
			t.Errorf("TipoMensagem(%q) = %q", k, got)
		}
	}
	if ViaTexto(domain.AutoSent, "x") != "Enviado automaticamente" || ViaTexto(domain.Reviewed, "x") != "Revisado antes do envio" ||
		ViaTexto(domain.Person, "Maria") != "Escrito por Maria" || ViaTexto("", "x") != "" {
		t.Error("ViaTexto")
	}
}

func TestConexao(t *testing.T) {
	if txt, tom := Conexao(core.ConnLive, 8444); txt != "Tempo real · canal :8444" || tom != TomOk {
		t.Errorf("live = %q %v", txt, tom)
	}
	if txt, tom := Conexao(core.ConnConnecting, 0); txt != "Conectando…" || tom != TomAviso {
		t.Errorf("conectando = %q %v", txt, tom)
	}
	if _, tom := Conexao(core.ConnPinChanged, 0); tom != TomRuim {
		t.Errorf("pin = %v", tom)
	}
	for _, s := range []core.ConnState{core.ConnCatchingUp, core.ConnPolling} {
		if txt, _ := Conexao(s, 0); txt == "" || txt == ConnConectando {
			t.Errorf("estado %v = %q", s, txt)
		}
	}
}

type erroTimeout struct{}

func (erroTimeout) Error() string   { return "i/o timeout" }
func (erroTimeout) Timeout() bool   { return true }
func (erroTimeout) Temporary() bool { return true }

// TestErroRede: cada tipo de erro de rede vira a frase certa; o que não é de
// rede, e a troca da impressão digital, passam como vieram.
func TestErroRede(t *testing.T) {
	const addr = "172.0.0.1:8443"
	op := func(err error) error {
		return &url.Error{Op: "Get", URL: "https://" + addr + "/v1/info", Err: &net.OpError{Op: "dial", Net: "tcp", Err: err}}
	}
	for _, c := range []struct {
		nome    string
		err     error
		frase   string
		detalhe string
	}{
		{"timeout do dial", op(erroTimeout{}), "Não foi possível conectar a 172.0.0.1:8443. Confira o endereço, a porta e a rede (VPN).", ""},
		{"timeout do cliente", &url.Error{Op: "Get", URL: "https://" + addr, Err: context.DeadlineExceeded},
			"Não foi possível conectar a 172.0.0.1:8443. Confira o endereço, a porta e a rede (VPN).", ""},
		{"sem rota", op(os.NewSyscallError("connect", syscall.ENETUNREACH)),
			"Não foi possível conectar a 172.0.0.1:8443. Confira o endereço, a porta e a rede (VPN).", ""},
		{"recusada", op(os.NewSyscallError("connect", syscall.ECONNREFUSED)), "172.0.0.1:8443 recusou a conexão. O servidor está no ar?", ""},
		{"dns", op(&net.DNSError{Err: "no such host", Name: "servidor.invalido", IsNotFound: true}), "Endereço 172.0.0.1 não encontrado.", ""},
		{"winsock", op(os.NewSyscallError("connect", syscall.Errno(10061))), "172.0.0.1:8443 recusou a conexão. O servidor está no ar?", ""},
		{"tls", &url.Error{Op: "Get", URL: "https://" + addr, Err: tls.RecordHeaderError{Msg: "first record does not look like a TLS handshake"}},
			"A conexão com 172.0.0.1:8443 falhou.", "tls: first record does not look like a TLS handshake"},
	} {
		frase, det, ok := ErroRede(c.err, addr)
		if !ok || frase != c.frase || det != c.detalhe {
			t.Errorf("%s: ErroRede = %q, %q, %v; want %q, %q", c.nome, frase, det, ok, c.frase, c.detalhe)
		}
	}
	if frase, _, ok := ErroRede(op(os.NewSyscallError("connect", syscall.ECONNREFUSED)), ""); !ok || !strings.HasPrefix(frase, "o servidor recusou") {
		t.Errorf("sem endereço: %q", frase)
	}
	for _, err := range []error{nil, errors.New("boom"), &url.Error{Op: "Get", Err: client.ErrFingerprintChanged}} {
		if frase, _, ok := ErroRede(err, addr); ok {
			t.Errorf("ErroRede(%v) tratou como rede: %q", err, frase)
		}
	}
}

func TestTitulosAviso(t *testing.T) {
	for k := core.NoticeRequest; k <= core.NoticeChanged; k++ {
		n := core.Notice{Kind: k, Actor: "bob", State: domain.Completed}
		if TituloAviso(n) == NomeApp || TituloCurto(n) == NomeApp {
			t.Errorf("aviso %d sem título", k)
		}
		if c := TituloCurto(n); strings.Contains(c, "bob") {
			t.Errorf("o título curto do aviso %d leva o nome: %q", k, c)
		}
	}
	if got := TituloAviso(core.Notice{Kind: core.NoticeInputRequired, Actor: "bob"}); got != "bob pede mais contexto" {
		t.Errorf("pede contexto = %q", got)
	}
	if got := TituloAviso(core.Notice{Kind: core.NoticeChanged}); got != "Um pedido mudou; a pré-avaliação foi refeita" {
		t.Errorf("mudou = %q", got)
	}
	if got := TituloAviso(core.Notice{Kind: core.NoticeAnswered, Actor: "bob", State: domain.Rejected}); got != "bob recusou seu pedido" {
		t.Errorf("recusou = %q", got)
	}
	if got := TituloAviso(core.Notice{Kind: core.NoticeAnswered, Actor: "bob", State: domain.Failed}); got != "bob não conseguiu atender seu pedido" {
		t.Errorf("falhou = %q", got)
	}
	for n, want := range map[core.Notice]Tom{
		{Kind: core.NoticeAccepted}: TomOk, {Kind: core.NoticeAnswered, State: domain.Rejected}: TomRuim,
		{Kind: core.NoticeCanceled}: TomNeutro, {Kind: core.NoticeInputRequired}: TomAviso, {Kind: core.NoticeRequest}: TomAzul,
	} {
		if got := TomDoAviso(n); got != want {
			t.Errorf("TomDoAviso(%+v) = %v, quero %v", n, got, want)
		}
	}
}

func TestNomeRegra(t *testing.T) {
	for regra, want := range map[string]string{
		"local-path":     "caminho local",
		"sensitive-file": "arquivo de credencial",
		"jwt":            "jwt",
	} {
		if got := NomeRegra(regra); got != want {
			t.Errorf("NomeRegra(%q) = %q, quero %q", regra, got, want)
		}
	}
}
