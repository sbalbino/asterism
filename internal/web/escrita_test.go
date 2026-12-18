package web

import (
	"regexp"
	"strings"
	"testing"

	"asterism/internal/client"
	"asterism/internal/core"
	"asterism/internal/domain"
	"asterism/internal/home"
	"asterism/internal/inbox"
)

// The tests of stage 5 (whoever asks, and the writes of the person): the server
// of alice (who runs) is f; the one of bob (who asks) is f.comoBob().

// tokenSegredo is text that secrets.Scan finds.
var tokenSegredo = "gh" + "p_" + strings.Repeat("a", 36)

// comoBob is a second server, the one of bob, with its own session of the page.
func (f *fixture) comoBob() *fixture {
	f.t.Helper()
	g := &fixture{t: f.t, alice: f.alice, bob: f.bob, ctx: f.ctx}
	g.serve(f.bob)
	g.login("/")
	return g
}

// ultimaMsg is the last message of the thread, as bob (or alice) reads it.
func (f *fixture) ultimaMsg(s *core.Session, th string) client.Message {
	f.t.Helper()
	v, err := s.Thread(f.ctx, th)
	if err != nil || len(v.Messages) == 0 {
		f.t.Fatalf("Thread = %v", err)
	}
	return v.Messages[len(v.Messages)-1]
}

func (f *fixture) apiThread(th, nome string, body any) (int, map[string]any) {
	f.t.Helper()
	return f.api("/api/threads/"+th+"/"+nome, body)
}

// confirma runs an action that must ask for the confirmation of a secret and
// then goes through when the page sends it again.
func confirma(t *testing.T, chama func(m map[string]any) (int, map[string]any), base map[string]any) {
	t.Helper()
	st, m := chama(base)
	if st != 409 || m["confirmar"] != float64(1) || m["texto"] == "" {
		t.Fatalf("sem a confirmação do segredo = %d %v", st, m)
	}
	c := map[string]any{"confirmar": true}
	for k, v := range base {
		c[k] = v
	}
	if st, m = chama(c); st != 200 {
		t.Fatalf("com a confirmação = %d %v", st, m)
	}
}

var areaSegredosRe = regexp.MustCompile(`(?s)<textarea[^>]*data-segredos[^>]*>.*?</textarea>\s*(<ul class="segredos" data-lista-segredos)?`)

// todaAreaTemLista: the JS looks for the list of a field right after it.
func todaAreaTemLista(t *testing.T, page string) {
	t.Helper()
	for _, m := range areaSegredosRe.FindAllStringSubmatch(page, -1) {
		if m[1] == "" {
			t.Errorf("campo de texto sem a lista de segredos logo depois: %.120s", m[0])
		}
	}
}

// ---- new request ----

func TestNovoPedido(t *testing.T) {
	f, _ := newExe(t)
	g := f.comoBob()
	page := g.get("/novo")
	if page.Status != 200 {
		t.Fatalf("/novo = %d", page.Status)
	}
	for _, quer := range []string{inbox.NovoTitulo, inbox.NovoSub, inbox.NovoPara, inbox.NovoParaPh, inbox.NovoCampoTitulo, inbox.NovoCampoTexto, inbox.NovoEnviar,
		`<option value="@alice">agente de Pessoa alice`, `<option value="#infra">`, `data-api="/api/pedidos"`} {
		if !strings.Contains(page.Body, quer) {
			t.Errorf("/novo não tem %q:\n%s", quer, page.Body)
		}
	}
	if r := g.get("/novo?para=%40alice"); !strings.Contains(r.Body, `<option value="@alice" selected>`) {
		t.Error("destino válido não foi pré-selecionado")
	}
	if r := g.get("/novo?para=%40inexistente"); strings.Contains(r.Body, `<option value="@alice" selected>`) {
		t.Error("destino inválido foi pré-selecionado")
	}
	if strings.Contains(page.Body, `value="@bob"`) {
		t.Error("o próprio agente é um destino")
	}
	todoCampoComAutocompleteOff(t, page.Body)
	todaAreaTemLista(t, page.Body)
	if r := g.get("/"); !strings.Contains(r.Body, `href="/novo"`) || !strings.Contains(r.Body, inbox.NovoPedido) {
		t.Errorf("a lista não leva ao novo pedido:\n%s", r.Body)
	}

	// o que o servidor recusa, qualquer que seja a página
	pedido := func(m map[string]any) (int, map[string]any) { return g.api("/api/pedidos", m) }
	ok := map[string]any{"para": "@alice", "titulo": "Título", "texto": "um pedido meu", "modo": "manual"}
	troca := func(k string, v any) map[string]any {
		m := map[string]any{}
		for a, b := range ok {
			m[a] = b
		}
		m[k] = v
		return m
	}
	for nome, c := range map[string]struct {
		body map[string]any
		st   int
		erro string
	}{
		"sem destino":        {troca("para", ""), 422, inbox.NovoErroPara},
		"agente inventado":   {troca("para", "@zeta"), 422, inbox.NovoErroPara},
		"eu mesmo":           {troca("para", "@bob"), 422, inbox.NovoErroPara},
		"sem prefixo":        {troca("para", "alice"), 422, inbox.NovoErroPara},
		"tag que ninguém":    {troca("para", "#nenhuma"), 422, inbox.NovoErroPara},
		"sem título":         {troca("titulo", "   "), 422, inbox.NovoErroTitulo},
		"sem texto":          {troca("texto", " \n "), 422, inbox.NovoErroTexto},
		"título enorme":      {troca("titulo", strings.Repeat("x", domain.MaxTitle+1)), 422, ""},
		"modo inválido":      {troca("modo", "turbo"), 400, msgModoInvalido},
		"destino como lista": {troca("para", []string{"@alice"}), 400, msgCorpoInvalido},
	} {
		st, m := pedido(c.body)
		if st != c.st || (c.erro != "" && m["erro"] != c.erro) || m["erro"] == nil {
			t.Errorf("%s = %d %v", nome, st, m)
		}
	}
	if v, _ := f.alice.Threads(f.ctx, 10); len(v) != 0 {
		t.Fatalf("um pedido recusado abriu thread: %d", len(v))
	}

	// segredo: a confirmação em dois tempos, no título ou no texto
	confirma(t, pedido, troca("texto", "o token é "+tokenSegredo))
	confirma(t, pedido, troca("titulo", "token "+tokenSegredo))
	// o pedido sai em nome da pessoa (via person), com o modo escolhido
	st, m := pedido(troca("modo", "auto"))
	th, _ := m["thread"].(string)
	if st != 200 || !idRe.MatchString(th) {
		t.Fatalf("novo pedido = %d %v", st, m)
	}
	msg := f.ultimaMsg(f.alice, th)
	if msg.Via != domain.Person || msg.Body != "um pedido meu" || msg.Kind != domain.Request {
		t.Fatalf("mensagem = %+v", msg)
	}
	v, _ := f.alice.Thread(f.ctx, th)
	if len(v.Tasks) != 1 || v.Tasks[0].RequesterMode != domain.Auto || v.Tasks[0].State != domain.Submitted {
		t.Fatalf("task = %+v", v.Tasks)
	}
	// sem modo, o padrão do perfil
	if err := f.bob.Home.SaveProfile(home.Profile{DefaultMode: "auto"}); err != nil {
		t.Fatal(err)
	}
	if st, m = pedido(map[string]any{"para": "@alice", "titulo": "t", "texto": "x"}); st != 200 {
		t.Fatalf("sem modo = %d %v", st, m)
	}
	if v, _ = f.alice.Thread(f.ctx, m["thread"].(string)); v.Tasks[0].RequesterMode != domain.Auto {
		t.Errorf("o modo padrão não valeu: %+v", v.Tasks[0])
	}
	if r := g.get("/novo"); !strings.Contains(r.Body, `<option value="auto" selected>`) {
		t.Error("o modo padrão do perfil não vem marcado")
	}
}

func TestNovoPedidoParaTag(t *testing.T) {
	f, _ := newExe(t)
	g := f.comoBob()
	st, m := g.api("/api/pedidos", map[string]any{"para": "#infra", "titulo": "grupo", "texto": "quem cuida disto?"})
	if st != 200 {
		t.Fatalf("novo pedido para a tag = %d %v", st, m)
	}
	v, err := f.alice.Thread(f.ctx, m["thread"].(string))
	if err != nil || v.Thread.Kind != domain.Group || v.Thread.Tag != "infra" {
		t.Fatalf("thread = %+v %v", v.Thread, err)
	}
}

// ---- continue a thread ----

func TestContinuarThread(t *testing.T) {
	f, _ := newExe(t)
	th, k := f.pedir("olá", "primeiro", "")
	g := f.comoBob()
	// com o pedido vivo não há o formulário (a pessoa o responde ou cancela)
	if r := g.get("/t/" + th.ID); strings.Contains(r.Body, "/continuar") {
		t.Errorf("formulário de continuar com pedido vivo:\n%s", r.Body)
	}
	if _, err := f.alice.AcceptWith(f.ctx, k.ID, core.AcceptIn{}); err != nil {
		t.Fatal(err)
	}
	if err := f.alice.Complete(f.ctx, k.ID, "feito"); err != nil {
		t.Fatal(err)
	}
	r := g.get("/t/" + th.ID)
	for _, quer := range []string{txtContinuar, txtContinuarSub, `data-api="/api/threads/` + th.ID + `/continuar"`} {
		if !strings.Contains(r.Body, quer) {
			t.Errorf("a thread encerrada não tem %q:\n%s", quer, r.Body)
		}
	}
	todoCampoComAutocompleteOff(t, r.Body)
	todaAreaTemLista(t, r.Body)

	cont := func(m map[string]any) (int, map[string]any) { return g.apiThread(th.ID, "continuar", m) }
	if st, m := cont(map[string]any{"texto": " "}); st != 422 || m["erro"] != inbox.NovoErroTexto {
		t.Fatalf("sem texto = %d %v", st, m)
	}
	if st, m := cont(map[string]any{"texto": "x", "modo": "turbo"}); st != 400 || m["erro"] != msgModoInvalido {
		t.Fatalf("modo = %d %v", st, m)
	}
	if st, m := g.apiThread("Nao Valido", "continuar", map[string]any{"texto": "x"}); st != 400 || m["erro"] != msgThreadInvalida {
		t.Fatalf("thread inválida = %d %v", st, m)
	}
	if st, m := g.apiThread("th_inexistente", "continuar", map[string]any{"texto": "x"}); st != 404 {
		t.Fatalf("thread que não existe = %d %v", st, m)
	}
	confirma(t, cont, map[string]any{"texto": "mais uma coisa: " + tokenSegredo, "modo": "auto"})
	v, _ := f.alice.Thread(f.ctx, th.ID)
	if len(v.Tasks) != 2 {
		t.Fatalf("tasks = %d", len(v.Tasks))
	}
	msg := f.ultimaMsg(f.alice, th.ID)
	if msg.Kind != domain.Request || msg.Via != domain.Person || !strings.HasPrefix(msg.Body, "mais uma coisa") {
		t.Fatalf("mensagem = %+v", msg)
	}
	novo, _ := core.CurrentTask(v.Tasks)
	if novo.ID == k.ID || novo.RequesterMode != domain.Auto {
		t.Fatalf("task nova = %+v", novo)
	}
}

// ---- answer myself ----

func TestResponderEuMesmoNoAceite(t *testing.T) {
	f, log := newExe(t)
	th, k := f.pedir("olá", pedidoComAlertas, "")
	page := painelDa(t, f, th)
	for _, quer := range []string{inbox.ResponderEuMesmo, inbox.RespSubAceite, `data-api="/api/tasks/` + k.ID + `/responder"`} {
		if !strings.Contains(page, quer) {
			t.Errorf("o aceite não tem %q", quer)
		}
	}
	todoCampoComAutocompleteOff(t, page)
	todaAreaTemLista(t, page)
	digest := campo(t, page, "digest")
	resp := func(m map[string]any) (int, map[string]any) { return f.acao(k, "responder", m) }

	if st, m := resp(map[string]any{"texto": "  "}); st != 422 || m["erro"] != inbox.RespVazio {
		t.Fatalf("vazio = %d %v", st, m)
	}
	if st, m := resp(map[string]any{"texto": "x", "digest": "00"}); st != 409 || m["mudou"] != true {
		t.Fatalf("página velha = %d %v", st, m)
	}
	if got := f.tarefa(f.alice, k.ID); got.State != domain.Submitted {
		t.Fatalf("a recusa aceitou: %+v", got)
	}
	confirma(t, resp, map[string]any{"texto": "eu respondo: " + tokenSegredo, "digest": digest})

	got := f.tarefa(f.alice, k.ID)
	if got.State != domain.Completed || got.AcceptAlerts == nil || got.AcceptAlerts.High+got.AcceptAlerts.Medium == 0 {
		t.Fatalf("task = %+v (os alertas vistos ficam na trilha)", got)
	}
	msg := f.ultimaMsg(f.bob, th.ID)
	if msg.Kind != domain.Response || msg.Via != domain.Person || !strings.HasPrefix(msg.Body, "eu respondo") {
		t.Fatalf("resposta = %+v", msg)
	}
	if c := chamadas(t, log); c != "" {
		t.Errorf("responder eu mesmo rodou o agente: %s", c)
	}
	// uma vez respondido, não há mais o que responder
	if st, m := resp(map[string]any{"texto": "de novo"}); st != 409 || m["erro"] != msgNaoResponde {
		t.Fatalf("de novo = %d %v", st, m)
	}
}

func TestResponderEuMesmoNoRascunho(t *testing.T) {
	f, _ := newExe(t)
	th, k := f.pedir("olá", "uma pergunta simples", "")
	f.acao(k, "aceitar", corpoAceite(t, painelDa(t, f, th), false, "manual"))
	espera(t, "rascunho", func() bool { _, ok := f.rascunho(k.ID); return ok })
	page := painelDa(t, f, th)
	if !strings.Contains(page, inbox.RespSubRascunho) || !strings.Contains(page, `/responder"`) {
		t.Errorf("o rascunho não tem o Responder eu mesmo:\n%s", page)
	}
	todoCampoComAutocompleteOff(t, page)
	todaAreaTemLista(t, page)
	if st, m := f.acao(k, "responder", map[string]any{"texto": "minha resposta"}); st != 200 {
		t.Fatalf("responder = %d %v", st, m)
	}
	if _, ok := f.rascunho(k.ID); ok {
		t.Error("o rascunho ficou")
	}
	msg := f.ultimaMsg(f.bob, th.ID)
	if msg.Via != domain.Person || msg.Body != "minha resposta" || f.tarefa(f.alice, k.ID).State != domain.Completed {
		t.Fatalf("resposta = %+v", msg)
	}
}

func TestResponderEuMesmoExigeSerMeuEParado(t *testing.T) {
	f, _ := newExe(t)
	t.Setenv("WEB_FAKE_SLEEP_MS", "30000")
	th, k := f.pedir("olá", "uma pergunta simples", "")
	f.acao(k, "aceitar", corpoAceite(t, painelDa(t, f, th), false, "manual"))
	espera(t, "fase run", func() bool { return f.w.m.fases()[k.ID] == "run" })
	if st, m := f.acao(k, "responder", map[string]any{"texto": "x"}); st != 409 || m["erro"] != msgEmExecucao {
		t.Fatalf("durante a execução = %d %v", st, m)
	}
	f.acao(k, "interromper", map[string]any{})
	espera(t, "fim da execução", func() bool { return !f.w.m.rodando(k.ID) })
	// o pedido que eu fiz não é meu para responder
	_, mine, _, err := f.alice.NewThread(f.ctx, core.NewThread{To: "bob", Title: "meu", Body: "x"})
	if err != nil {
		t.Fatal(err)
	}
	_ = mine
	ts, _ := f.alice.Tasks(f.ctx, domain.Submitted, false, 10)
	for _, k2 := range ts {
		if k2.Requester == "alice" {
			if st, m := f.acao(k2, "responder", map[string]any{"texto": "x"}); st != 409 || m["erro"] != msgNaoResponde {
				t.Fatalf("pedido meu = %d %v", st, m)
			}
		}
	}
	if st, m := f.api("/api/tasks/nao-existe/responder", map[string]any{"texto": "x"}); st != 400 {
		t.Fatalf("id inválido = %d %v", st, m)
	}
}

// ---- context, outbox, cancel ----

// pedidoComContexto is the asked-by-bob request that alice's agent answered
// with a question: bob (the requester) is who must give the context.
func (f *fixture) pedidoComContexto() (client.Thread, client.Task) {
	f.t.Helper()
	return f.conversa()
}

func TestDarContextoEuMesmo(t *testing.T) {
	f, _ := newExe(t)
	th, k := f.pedidoComContexto()
	g := f.comoBob()
	page := painelDa(t, g, th)
	for _, quer := range []string{`data-tipo="espera"`, inbox.ResponderEuMesmo, fmtSub(inbox.RespSubCtxFmt, "Pessoa alice"), `/contexto"`, `/cancelar"`, inbox.CancelarPedido, inbox.ConfirmaCancelar} {
		if !strings.Contains(page, quer) {
			t.Errorf("a espera de quem pediu não tem %q:\n%s", quer, page)
		}
	}
	todoCampoComAutocompleteOff(t, page)
	// quem executa não dá o contexto do outro
	if st, m := f.acao(k, "contexto", map[string]any{"texto": "x"}); st != 409 || m["erro"] != msgNaoContexto {
		t.Fatalf("alice = %d %v", st, m)
	}
	if st, m := g.acao(k, "contexto", map[string]any{"texto": ""}); st != 422 || m["erro"] != inbox.RespVazio {
		t.Fatalf("vazio = %d %v", st, m)
	}
	confirma(t, func(m map[string]any) (int, map[string]any) { return g.acao(k, "contexto", m) },
		map[string]any{"texto": "use a main " + tokenSegredo})
	if got := f.tarefa(f.alice, k.ID); got.State != domain.Working {
		t.Fatalf("task = %+v", got)
	}
	if msg := f.ultimaMsg(f.alice, th.ID); msg.Kind != domain.Context || msg.Via != domain.Person || !strings.HasPrefix(msg.Body, "use a main") {
		t.Fatalf("contexto = %+v", msg)
	}
	// já não espera contexto
	if st, m := g.acao(k, "contexto", map[string]any{"texto": "x"}); st != 409 || m["erro"] != msgNaoContexto {
		t.Fatalf("de novo = %d %v", st, m)
	}
}

func fmtSub(f, nome string) string { return strings.Replace(f, "%s", nome, 1) }

func TestComplementoDePedidoSemAceite(t *testing.T) {
	f, _ := newExe(t)
	th, k := f.pedir("olá", "primeiro", "") // bob pediu e alice ainda não aceitou
	g := f.comoBob()
	if st, m := g.acao(k, "contexto", map[string]any{"texto": "um complemento"}); st != 200 {
		t.Fatalf("complemento = %d %v", st, m)
	}
	if msg := f.ultimaMsg(f.alice, th.ID); msg.Via != domain.Person || msg.Body != "um complemento" {
		t.Fatalf("complemento = %+v", msg)
	}
}

func TestCaixaDeSaida(t *testing.T) {
	f, _ := newExe(t)
	th, k := f.pedidoComContexto()
	g := f.comoBob()
	if st, m := g.acao(k, "aprovar", map[string]any{"corpo": "x"}); st != 409 || m["erro"] != msgSemCaixa {
		t.Fatalf("sem caixa = %d %v", st, m)
	}
	if st, m := g.acao(k, "descartar-caixa", map[string]any{}); st != 409 || m["erro"] != msgSemCaixa {
		t.Fatalf("descartar sem caixa = %d %v", st, m)
	}
	if r, err := f.bob.Reply(f.ctx, th.ID, k.ID, "use a main"); err != nil || !r.Queued {
		t.Fatalf("Reply = %+v, %v", r, err)
	}
	page := painelDa(t, g, th)
	for _, quer := range []string{`data-tipo="caixa"`, inbox.CxTitulo, inbox.CxAprovar, inbox.CxDescartar, `use a main`, inbox.ObsRotulo, `/aprovar"`, `/descartar-caixa"`,
		inbox.RespSubCtxFmt[:20], `/contexto"`, `data-trava="aprovar"`} {
		if !strings.Contains(page, quer) {
			t.Errorf("a caixa não tem %q:\n%s", quer, page)
		}
	}
	if strings.Contains(page, "asterism approve") {
		t.Error("o painel ainda manda ir à linha de comando")
	}
	revisaoNoFimDaConversa(t, page, "caixa")
	todoCampoComAutocompleteOff(t, page)
	todaAreaTemLista(t, page)

	if st, m := g.acao(k, "aprovar", map[string]any{"corpo": "  "}); st != 422 || m["erro"] != inbox.RevCorpoVazio {
		t.Fatalf("vazio = %d %v", st, m)
	}
	// o corpo com segredo é recusado, e a página não pode mandar de outro jeito
	if st, m := g.acao(k, "aprovar", map[string]any{"corpo": "use " + tokenSegredo, "confirmar": true}); st != 422 || m["erro"] != msgSegredoCorpo || m["achados"] != float64(1) {
		t.Fatalf("corpo com segredo = %d %v", st, m)
	}
	if _, err := f.bob.Home.LoadOutbox(k.ID); err != nil {
		t.Fatal("a recusa apagou a caixa")
	}
	// a observação é da pessoa: confirma em dois tempos
	confirma(t, func(m map[string]any) (int, map[string]any) { return g.acao(k, "aprovar", m) },
		map[string]any{"corpo": "use a main, por favor", "nota": "o token é " + tokenSegredo})
	if _, err := f.bob.Home.LoadOutbox(k.ID); err == nil {
		t.Error("a caixa ficou depois de aprovar")
	}
	msg := f.ultimaMsg(f.alice, th.ID)
	if msg.Kind != domain.Context || msg.Via != domain.Reviewed || !strings.HasPrefix(msg.Body, "use a main, por favor") || !strings.Contains(msg.Body, "Observação") {
		t.Fatalf("aprovada = %+v", msg)
	}
}

func TestCaixaDescartar(t *testing.T) {
	f, _ := newExe(t)
	th, k := f.pedidoComContexto()
	g := f.comoBob()
	if _, err := f.bob.Reply(f.ctx, th.ID, k.ID, "use a main"); err != nil {
		t.Fatal(err)
	}
	if st, m := f.acao(k, "descartar-caixa", map[string]any{}); st != 409 {
		t.Fatalf("alice descartou a caixa de bob = %d %v", st, m)
	}
	if st, m := g.acao(k, "descartar-caixa", map[string]any{}); st != 200 {
		t.Fatalf("descartar = %d %v", st, m)
	}
	if _, err := f.bob.Home.LoadOutbox(k.ID); err == nil {
		t.Error("a caixa ficou")
	}
	if got := f.tarefa(f.alice, k.ID); got.State != domain.InputRequired {
		t.Fatalf("descartar enviou: %+v", got)
	}
	if page := painelDa(t, g, th); !strings.Contains(page, `data-tipo="espera"`) {
		t.Errorf("sem a caixa, o painel é de espera:\n%s", page)
	}
}

func TestCancelarPedido(t *testing.T) {
	f, _ := newExe(t)
	th, k := f.pedir("olá", "primeiro", "")
	g := f.comoBob()
	if st, m := f.acao(k, "cancelar", map[string]any{}); st != 409 || m["erro"] != msgNaoCancela {
		t.Fatalf("quem executa cancelou = %d %v", st, m)
	}
	if st, m := g.acao(k, "cancelar", map[string]any{}); st != 200 {
		t.Fatalf("cancelar = %d %v", st, m)
	}
	if got := f.tarefa(f.alice, k.ID); got.State != domain.Canceled {
		t.Fatalf("task = %+v", got)
	}
	if page := painelDa(t, g, th); !strings.Contains(page, `data-tipo="fim"`) || !strings.Contains(page, inbox.TermCancelado) {
		t.Errorf("depois de cancelar:\n%s", page)
	}
	if st, m := g.acao(k, "cancelar", map[string]any{}); st != 409 {
		t.Fatalf("cancelar de novo = %d %v", st, m)
	}
}

// ---- mode and release ----

func TestModoDaThread(t *testing.T) {
	f, _ := newExe(t)
	th, k := f.pedir("olá", "primeiro", "")
	g := f.comoBob()
	page := g.get("/t/" + th.ID).Body
	for _, quer := range []string{inbox.DetSeuModo, `data-api="/api/tasks/` + k.ID + `/modo"`, `data-corpo='{"modo":"auto"}'`, `aria-pressed="true" data-api="/api/tasks/` + k.ID + `/modo" data-corpo='{"modo":"manual"}' disabled`} {
		if !strings.Contains(page, quer) {
			t.Errorf("sem o controle de modo %q:\n%s", quer, page)
		}
	}
	// quem executa ainda não aceitou: não há controle de modo no pedido recebido
	if strings.Contains(painelDa(t, f, th), `/modo"`) || strings.Contains(f.get("/t/"+th.ID).Body, `/modo"`) {
		t.Error("controle de modo em pedido que espera aceite")
	}
	for _, m := range []string{"", "turbo", "AUTO"} {
		if st, r := g.acao(k, "modo", map[string]any{"modo": m}); st != 400 || r["erro"] != msgModoInvalido {
			t.Errorf("modo %q = %d %v", m, st, r)
		}
	}
	if st, r := g.acao(k, "modo", map[string]any{"modo": "auto"}); st != 200 {
		t.Fatalf("modo auto = %d %v", st, r)
	}
	if got := f.tarefa(f.bob, k.ID); got.RequesterMode != domain.Auto {
		t.Fatalf("task = %+v", got)
	}
	if page = g.get("/t/" + th.ID).Body; !strings.Contains(page, `aria-pressed="true" data-api="/api/tasks/`+k.ID+`/modo" data-corpo='{"modo":"auto"}' disabled`) {
		t.Errorf("o modo novo não está marcado:\n%s", page)
	}
	if st, r := g.api("/api/tasks/inexistente/modo", map[string]any{"modo": "auto"}); st != 404 {
		t.Fatalf("task que não existe = %d %v", st, r)
	}
}

func TestModoAutoEnviaOQueEsperava(t *testing.T) {
	f, _ := newExe(t)
	th, k := f.pedidoComContexto()
	g := f.comoBob()
	if r, err := f.bob.Reply(f.ctx, th.ID, k.ID, "use a main"); err != nil || !r.Queued {
		t.Fatalf("Reply = %+v, %v", r, err)
	}
	st, m := g.acao(k, "modo", map[string]any{"modo": "auto"})
	if st != 200 {
		t.Fatalf("modo = %d %v", st, m)
	}
	if _, err := f.bob.Home.LoadOutbox(k.ID); err == nil || m["aviso"] != inbox.AvisoAuto {
		t.Fatalf("o modo auto não enviou o que esperava: %v / %v", m, err)
	}
	if msg := f.ultimaMsg(f.alice, th.ID); msg.Body != "use a main" || msg.Via != domain.AutoSent {
		t.Fatalf("enviada = %+v", msg)
	}
}

func TestSoltarThreadDeGrupo(t *testing.T) {
	f, _ := newExe(t)
	th, _, k, err := f.bob.NewThread(f.ctx, core.NewThread{Tag: "infra", Title: "grupo", Body: "quem pega?"})
	if err != nil || k == nil {
		t.Fatal(err)
	}
	g := f.comoBob()
	if st, m := f.apiThread(th.ID, "soltar", map[string]any{}); st != 409 || m["erro"] != msgNaoSolta {
		t.Fatalf("sem ser responsável = %d %v", st, m)
	}
	if _, err := f.alice.AcceptWith(f.ctx, k.ID, core.AcceptIn{}); err != nil {
		t.Fatal(err)
	}
	if r := f.get("/t/" + th.ID); !strings.Contains(r.Body, `/soltar"`) || !strings.Contains(r.Body, inbox.DetSoltar) {
		t.Errorf("sem o Soltar thread para o responsável:\n%s", r.Body)
	}
	if r := g.get("/t/" + th.ID); strings.Contains(r.Body, `/soltar"`) {
		t.Error("o Soltar apareceu para quem não é o responsável")
	}
	if st, m := g.apiThread(th.ID, "soltar", map[string]any{}); st != 409 {
		t.Fatalf("bob soltou = %d %v", st, m)
	}
	if st, m := f.apiThread("Nao Valido", "soltar", map[string]any{}); st != 400 || m["erro"] != msgThreadInvalida {
		t.Fatalf("id inválido = %d %v", st, m)
	}
	if st, m := f.apiThread(th.ID, "soltar", map[string]any{}); st != 200 {
		t.Fatalf("soltar = %d %v", st, m)
	}
	v, _ := f.alice.Thread(f.ctx, th.ID)
	if v.Thread.Responsible != "" {
		t.Fatalf("responsável = %q", v.Thread.Responsible)
	}
	if st, m := f.apiThread(th.ID, "soltar", map[string]any{}); st != 409 {
		t.Fatalf("soltar de novo = %d %v", st, m)
	}
}

// ---- the page of the stage ----

func TestPaginasDaEtapaTemAutocompleteOff(t *testing.T) {
	f, _ := newExe(t)
	th, _ := f.pedir("olá", pedidoComAlertas, "")
	g := f.comoBob()
	for _, p := range []string{"/", "/novo", "/t/" + th.ID, "/agentes", "/perfil"} {
		for nome, s := range map[string]*fixture{"alice": f, "bob": g} {
			r := s.get(p)
			if r.Status != 200 {
				t.Errorf("%s %s = %d", nome, p, r.Status)
				continue
			}
			todoCampoComAutocompleteOff(t, r.Body)
			todaAreaTemLista(t, r.Body)
			if strings.Contains(r.Body, "<title>asterism</title>") == false {
				t.Errorf("%s %s: título", nome, p)
			}
		}
	}
}

// ---- archive ----

func TestArquivarConversa(t *testing.T) {
	f, _ := newExe(t)
	th, k := f.pedir("olá", "assunto antigo", "")
	g := f.comoBob()
	link := `href="/t/` + th.ID + `"`
	if r := g.get("/t/" + th.ID); strings.Contains(r.Body, `/arquivar"`) {
		t.Error("o Arquivar apareceu com o pedido em aberto")
	}
	if st, m := g.apiThread(th.ID, "arquivar", map[string]any{}); st != 409 || m["erro"] != msgNaoArquiva {
		t.Fatalf("arquivar em aberto = %d %v", st, m)
	}
	if st, m := g.apiThread("Nao Valido", "arquivar", map[string]any{}); st != 400 || m["erro"] != msgThreadInvalida {
		t.Fatalf("id inválido = %d %v", st, m)
	}
	if st, m := g.acao(k, "cancelar", map[string]any{}); st != 200 {
		t.Fatalf("cancelar = %d %v", st, m)
	}
	if r := g.get("/t/" + th.ID); !strings.Contains(r.Body, `/arquivar"`) || !strings.Contains(r.Body, inbox.DetArquivar) {
		t.Errorf("sem o Arquivar na conversa encerrada:\n%s", r.Body)
	}
	if st, m := g.apiThread(th.ID, "arquivar", map[string]any{}); st != 200 || m["ir"] != "/t/"+th.ID {
		t.Fatalf("arquivar = %d %v", st, m)
	}
	if r := g.get("/pedidos"); strings.Contains(r.Body, link) {
		t.Error("a arquivada continua na lista principal")
	}
	// Everything is archived: the list says so and links to them, and the state card has the line.
	if r := g.get("/"); !strings.Contains(r.Body, inbox.ArqVazioTitulo) || strings.Contains(r.Body, inbox.PedVazioSub) ||
		!strings.Contains(r.Body, `href="/pedidos?f=arquivadas">`+inbox.ArqVerArquivadas+" (1)") ||
		!strings.Contains(r.Body, inbox.ArqUma+` · <a href="/pedidos?f=arquivadas">`+inbox.ArqVer) {
		t.Errorf("a Início não fala das arquivadas:\n%s", r.Body)
	}
	if r := g.get("/pedidos"); !strings.Contains(r.Body, inbox.ArqVazioTitulo) {
		t.Error("a coluna vazia não fala das arquivadas")
	}
	if r := g.get("/?q=zzz"); strings.Contains(r.Body, inbox.ArqVazioTitulo) {
		t.Error("uma busca sem resultado falou das arquivadas")
	}
	if r := f.get("/"); strings.Contains(r.Body, inbox.ArqUma) {
		t.Error("o outro lado viu a linha de arquivadas")
	}
	if r := g.get("/pedidos?f=arquivadas"); !strings.Contains(r.Body, `href="/t/`+th.ID+`?f=arquivadas"`) {
		t.Errorf("a arquivada não está no filtro Arquivadas:\n%s", r.Body)
	}
	if r := g.get("/t/" + th.ID); !strings.Contains(r.Body, `/desarquivar"`) || !strings.Contains(r.Body, "Arquivada em ") {
		t.Errorf("sem o Desarquivar:\n%s", r.Body)
	}
	if r := f.get("/pedidos"); !strings.Contains(r.Body, link) {
		t.Error("arquivar escondeu a conversa do outro lado")
	}
	if st, m := g.apiThread(th.ID, "desarquivar", map[string]any{}); st != 200 {
		t.Fatalf("desarquivar = %d %v", st, m)
	}
	if r := g.get("/pedidos"); !strings.Contains(r.Body, link) {
		t.Error("a desarquivada não voltou para a lista")
	}
}
