package web

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"asterism/internal/client"
	"asterism/internal/core"
	"asterism/internal/desktop"
	"asterism/internal/domain"
	"asterism/internal/home"
)

const abaTeste = "0123456789abcdef0123456789abcdef"

// fakeNotif records the notifications: none of them reaches the desktop.
type fakeNotif struct {
	mu  sync.Mutex
	got []desktop.Notificacao
	ch  chan desktop.Notificacao
}

func newFakeNotif() *fakeNotif { return &fakeNotif{ch: make(chan desktop.Notificacao, 16)} }

func (n *fakeNotif) Notificar(_ context.Context, x desktop.Notificacao) error {
	n.mu.Lock()
	n.got = append(n.got, x)
	n.mu.Unlock()
	n.ch <- x
	return nil
}

// espera returns the next notification, or false after a while with none.
func (n *fakeNotif) espera(d time.Duration) (desktop.Notificacao, bool) {
	select {
	case x := <-n.ch:
		return x, true
	case <-time.After(d):
		return desktop.Notificacao{}, false
	}
}

// evento is one server-sent event read from the stream.
type evento struct{ Nome, Dados string }

// fluxo is an open GET /api/stream.
type fluxo struct {
	t      *testing.T
	ch     chan evento
	cancel context.CancelFunc
	todo   bytes.Buffer // everything that came down the wire
	mu     sync.Mutex
}

// abrir opens the stream with the cookie of the fixture.
func (f *fixture) abrir(aba string, visivel bool) *fluxo {
	f.t.Helper()
	ctx, cancel := context.WithCancel(f.ctx)
	q := "?aba=" + aba
	if !visivel {
		q += "&visivel=0"
	}
	req, _ := http.NewRequestWithContext(ctx, "GET", f.base+"/api/stream"+q, nil)
	r, err := f.client.Do(req)
	if err != nil {
		cancel()
		f.t.Fatal(err)
	}
	if r.StatusCode != 200 || !strings.HasPrefix(r.Header.Get("Content-Type"), "text/event-stream") {
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		cancel()
		f.t.Fatalf("stream = %d %s %s", r.StatusCode, r.Header.Get("Content-Type"), b)
	}
	fl := &fluxo{t: f.t, ch: make(chan evento, 64), cancel: cancel}
	go func() {
		defer r.Body.Close()
		sc := bufio.NewScanner(r.Body)
		var ev evento
		for sc.Scan() {
			l := sc.Text()
			fl.mu.Lock()
			fl.todo.WriteString(l + "\n")
			fl.mu.Unlock()
			switch {
			case strings.HasPrefix(l, "event: "):
				ev.Nome = l[len("event: "):]
			case strings.HasPrefix(l, "data: "):
				ev.Dados = l[len("data: "):]
			case l == "" && ev.Nome != "":
				fl.ch <- ev
				ev = evento{}
			}
		}
	}()
	f.t.Cleanup(cancel)
	return fl
}

func (fl *fluxo) proximo(nome string) evento {
	fl.t.Helper()
	for {
		select {
		case ev := <-fl.ch:
			if ev.Nome == nome {
				return ev
			}
		case <-time.After(5 * time.Second):
			fl.t.Fatalf("o evento %q não veio", nome)
		}
	}
}

func (fl *fluxo) tudo() string {
	fl.mu.Lock()
	defer fl.mu.Unlock()
	return fl.todo.String()
}

func TestStreamGuardas(t *testing.T) {
	f := newFixture(t)
	url := "/api/stream?aba=" + abaTeste
	if r := f.get(url); r.Status != 401 {
		t.Errorf("sem cookie = %d", r.Status)
	}
	f.login("/")
	for nome, c := range map[string]struct {
		path string
		edit func(*http.Request)
		want int
	}{
		"host":         {url, func(r *http.Request) { r.Host = "evil.invalid" }, 403},
		"outra porta":  {url, func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "same-site") }, 403},
		"outra origem": {url, func(r *http.Request) { r.Header.Set("Origin", "http://evil.invalid") }, 403},
		"POST":         {url, func(r *http.Request) { r.Method = "POST" }, 405},
		"sem aba":      {"/api/stream", nil, 400},
		"aba inválida": {"/api/stream?aba=x", nil, 400},
	} {
		if r := f.do("GET", c.path, c.edit); r.Status != c.want {
			t.Errorf("%s = %d, queria %d: %s", nome, r.Status, c.want, r.Body)
		}
	}
}

func TestStreamEventosSemTitulos(t *testing.T) {
	f := newFixture(t)
	f.login("/")
	fl := f.abrir(abaTeste, true)
	c := fl.proximo("conn")
	if !strings.Contains(c.Dados, `"texto"`) || !strings.Contains(c.Dados, `"tom"`) {
		t.Errorf("conn = %s", c.Dados)
	}
	// the events of the poller go down as ids only
	f.w.m.onEvents([]client.Event{
		{ContextID: f.hostile, TaskID: "tsk_1"}, {ContextID: f.hostile, TaskID: "tsk_1"},
		{ContextID: "ABC não é id", TaskID: "x y"},
	})
	m := fl.proximo("mudou")
	if m.Dados != `{"threads":["`+f.hostile+`"],"tasks":["tsk_1"]}` {
		t.Errorf("mudou = %s", m.Dados)
	}
	// the notice of a direct thread: no title, in the card or in the notification
	f.w.m.notificar([]core.Notice{{Kind: core.NoticeRequest, Actor: "bob", ThreadID: f.hostile, State: domain.Submitted}})
	a := fl.proximo("aviso")
	if !strings.Contains(a.Dados, `"thread":"`+f.hostile+`"`) || strings.Contains(a.Dados, `"corpo"`) {
		t.Errorf("aviso = %s", a.Dados)
	}
	if !strings.Contains(a.Dados, "bob") {
		t.Errorf("aviso sem quem: %s", a.Dados)
	}
	for _, segredo := range []string{hostileTitle, "Pedido limpo", "Marcado", hostileBody, "evil.invalid"} {
		if strings.Contains(fl.tudo(), segredo) {
			t.Errorf("o stream levou %q:\n%s", segredo, fl.tudo())
		}
	}
}

func TestEventosDeNotaNaoQuebramOMotor(t *testing.T) {
	f := newFixture(t)
	f.login("/")
	fl := f.abrir(abaTeste, true)
	fl.proximo("conn")
	// note events carry no contextId and no taskId: nothing to point at
	f.w.m.onEvents([]client.Event{
		{Type: "note.published", Actor: "bob", NoteID: "note_1"},
		{Type: "note.updated", Actor: "bob", NoteID: "note_1"},
		{Type: "note.retired", Actor: "bob", NoteID: "note_1"},
	})
	if m := fl.proximo("mudou"); m.Dados != `{"threads":[],"tasks":[]}` {
		t.Errorf("mudou = %s", m.Dados)
	}
}

func TestAvisoDeGrupoLevaOTitulo(t *testing.T) {
	f := newFixture(t)
	f.login("/")
	th, _, _, err := f.bob.NewThread(f.ctx, core.NewThread{Tag: "infra", Title: "Fila de deploy", Body: "oi"})
	if err != nil {
		t.Fatal(err)
	}
	fl := f.abrir(abaTeste, true)
	fl.proximo("conn")
	f.w.m.notificar([]core.Notice{{Kind: core.NoticeRequest, Actor: "bob", ThreadID: th.ID, State: domain.Submitted}})
	a := fl.proximo("aviso")
	if !strings.Contains(a.Dados, "Fila de deploy") {
		t.Errorf("o aviso de grupo devia levar o título: %s", a.Dados)
	}
}

func TestNotificacaoNativa(t *testing.T) {
	var mu sync.Mutex
	novo := func(t *testing.T, _ func(*Server)) (*fixture, *fakeNotif, *int) {
		notif, toques := newFakeNotif(), new(int)
		fx := newFixtureWith(t, func(w *Server) {
			w.m.notif = notif
			w.m.som = &desktop.Som{Agora: time.Now, Tocar: func() { mu.Lock(); *toques++; mu.Unlock() }}
		})
		fx.login("/")
		return fx, notif, toques
	}
	aviso := func(f *fixture, thread string) {
		f.w.m.notificar([]core.Notice{{Kind: core.NoticeRequest, Actor: "bob", ThreadID: thread, State: domain.Submitted}})
	}

	t.Run("thread direta: o título nunca chega à notificação", func(t *testing.T) {
		f, n, _ := novo(t, nil)
		aviso(f, f.hostile)
		x, ok := n.espera(5 * time.Second)
		if !ok {
			t.Fatal("sem notificação")
		}
		if x.Corpo != "" || strings.Contains(x.Titulo+x.Corpo, hostileTitle) || x.Thread != f.hostile {
			t.Errorf("notificação = %+v", x)
		}
	})
	t.Run("thread de grupo: o título vai", func(t *testing.T) {
		f, n, _ := novo(t, nil)
		th, _, _, err := f.bob.NewThread(f.ctx, core.NewThread{Tag: "infra", Title: "Fila de deploy", Body: "oi"})
		if err != nil {
			t.Fatal(err)
		}
		aviso(f, th.ID)
		if x, ok := n.espera(5 * time.Second); !ok || x.Corpo != "Fila de deploy" {
			t.Errorf("notificação = %+v %v", x, ok)
		}
	})
	t.Run("mais de três viram um resumo", func(t *testing.T) {
		f, n, _ := novo(t, nil)
		var ns []core.Notice
		for _, id := range []string{f.hostile, f.clean, f.injected, f.pending} {
			ns = append(ns, core.Notice{Kind: core.NoticeRequest, Actor: "bob", ThreadID: id, State: domain.Submitted})
		}
		f.w.m.notificar(ns)
		x, ok := n.espera(5 * time.Second)
		if !ok || x.Corpo != "4 novidades" || x.Thread != "" {
			t.Errorf("resumo = %+v %v", x, ok)
		}
		if _, ok := n.espera(200 * time.Millisecond); ok {
			t.Error("mais de uma notificação")
		}
	})
	t.Run("aba visível: só o cartão", func(t *testing.T) {
		f, n, _ := novo(t, nil)
		fl := f.abrir(abaTeste, true)
		fl.proximo("conn")
		aviso(f, f.clean)
		fl.proximo("aviso")
		if x, ok := n.espera(300 * time.Millisecond); ok {
			t.Errorf("notificou com a aba visível: %+v", x)
		}
		// a aba some da tela (visibilitychange): agora a notificação vai
		if r := f.postar("/api/aba", `{"aba":"`+abaTeste+`","visivel":false}`, nil); r.Status != 204 {
			t.Fatalf("POST /api/aba = %d %s", r.Status, r.Body)
		}
		aviso(f, f.clean)
		if _, ok := n.espera(5 * time.Second); !ok {
			t.Error("sem notificação com a aba escondida")
		}
	})
	t.Run("SoundOff e DesktopOff", func(t *testing.T) {
		f, n, toques := novo(t, nil)
		if err := f.alice.Home.SaveProfile(home.Profile{SoundOff: true, DesktopOff: true}); err != nil {
			t.Fatal(err)
		}
		aviso(f, f.clean)
		if x, ok := n.espera(300 * time.Millisecond); ok || *toques != 0 {
			t.Errorf("com tudo desligado: %+v, %d toques", x, *toques)
		}
		if err := f.alice.Home.SaveProfile(home.Profile{}); err != nil {
			t.Fatal(err)
		}
		aviso(f, f.clean)
		if _, ok := n.espera(5 * time.Second); !ok {
			t.Error("sem notificação com tudo ligado")
		}
		mu.Lock()
		defer mu.Unlock()
		if *toques != 1 {
			t.Errorf("toques = %d", *toques)
		}
	})
}

func TestPostAba(t *testing.T) {
	f := newFixture(t)
	f.login("/")
	corpo := `{"aba":"` + abaTeste + `","visivel":false}`
	if r := f.do("POST", "/api/aba", nil); r.Status != 403 && r.Status != 415 {
		t.Errorf("sem nada = %d", r.Status)
	}
	f.abrir(abaTeste, true)
	ok := func(r *http.Request) {
		r.Header.Set("Origin", f.base)
		r.Header.Set("X-Asterism", "1")
		r.Header.Set("Content-Type", "application/json")
	}
	for nome, c := range map[string]struct {
		edit func(*http.Request)
		body string
		want int
	}{
		"ok":             {ok, corpo, 204},
		"sem Origin":     {func(r *http.Request) { ok(r); r.Header.Del("Origin") }, corpo, 403},
		"outra Origin":   {func(r *http.Request) { ok(r); r.Header.Set("Origin", "http://evil.invalid") }, corpo, 403},
		"sem X-Asterism": {func(r *http.Request) { ok(r); r.Header.Del("X-Asterism") }, corpo, 403},
		"form":           {func(r *http.Request) { ok(r); r.Header.Set("Content-Type", "application/x-www-form-urlencoded") }, corpo, 415},
		"aba estranha":   {ok, `{"aba":"ffffffffffffffffffffffff","visivel":true}`, 404},
		"JSON ruim":      {ok, `{`, 400},
		"GET":            {func(r *http.Request) { ok(r); r.Method = "GET" }, "", 405},
	} {
		r := f.postar("/api/aba", c.body, c.edit)
		if r.Status != c.want {
			t.Errorf("%s = %d, queria %d: %s", nome, r.Status, c.want, r.Body)
		}
	}
	if f.w.m.algumaVisivel() {
		t.Error("a aba devia estar escondida")
	}
}

func TestListaNaoLidoEFiltros(t *testing.T) {
	f := newFixture(t)
	f.login("/")
	r := f.get("/")
	if strings.Contains(r.Body, `class="ponto"`) {
		t.Errorf("a primeira leitura marcou tudo como não lido:\n%s", r.Body)
	}
	if !strings.Contains(r.Body, " para agir</span>") {
		t.Errorf("sem o selo de para agir: %s", r.Body)
	}
	// bob escreve de novo: aparece não lido; abrir a thread tira o ponto
	if _, _, _, err := f.bob.Continue(f.ctx, f.clean, core.NewThread{Body: "e então?"}); err != nil {
		t.Fatal(err)
	}
	r = f.get("/")
	if strings.Count(r.Body, `class="ponto"`) != 1 || !strings.Contains(r.Body, `<li class="naolido"><a href="/t/`+f.clean+`">`) {
		t.Errorf("devia haver só %s não lida:\n%s", f.clean, r.Body)
	}
	f.get("/t/" + f.clean)
	if r = f.get("/"); strings.Contains(r.Body, `class="ponto"`) {
		t.Errorf("a thread aberta continua não lida:\n%s", r.Body)
	}
	// filtros e busca
	r = f.get("/?f=enviados")
	if strings.Contains(r.Body, `class="titulo"`) || !strings.Contains(r.Body, "Nenhum pedido aqui") {
		t.Errorf("alice não enviou nada:\n%s", r.Body)
	}
	if r = f.get("/?f=recebidos"); !strings.Contains(r.Body, hostileTitle) {
		t.Error("recebidos sem a thread de bob")
	}
	r = f.get("/?q=" + "plano+secreto")
	if !strings.Contains(r.Body, hostileTitle) || strings.Contains(r.Body, "Pedido limpo") || !strings.Contains(r.Body, `value="plano secreto"`) {
		t.Errorf("busca:\n%s", r.Body)
	}
	if r = f.get("/?q=nada-combina-xyz"); !strings.Contains(r.Body, "Nada combina com “nada-combina-xyz”.") {
		t.Errorf("busca sem resultado:\n%s", r.Body)
	}
	if r = f.get("/?f=lixo"); r.Status != 200 || !strings.Contains(r.Body, hostileTitle) {
		t.Errorf("filtro desconhecido = %d", r.Status)
	}
}

func TestThreadTemPainelDecisao(t *testing.T) {
	f := newFixture(t)
	f.login("/")
	r := f.get("/t/" + f.pending)
	if !strings.Contains(r.Body, `data-tipo="aceite"`) || !strings.Contains(r.Body, `data-chave="aceite|`) || !strings.Contains(r.Body, "Pré-avaliação") {
		t.Errorf("painel de aceite:\n%s", r.Body)
	}
	// o único formulário da página é a busca da lista (GET); as ações são POST de JSON pelo JS
	if strings.Count(r.Body, "<form") != 1 || !strings.Contains(r.Body, `<form class="coluna-busca" method="get" `) || strings.Contains(r.Body, "<button type=\"submit\"") {
		t.Error("as ações são POST de JSON pelo JS: sem formulário além da busca")
	}
	r = f.get("/t/" + f.done)
	if !strings.Contains(r.Body, `data-tipo="fim"`) {
		t.Errorf("painel de fim:\n%s", r.Body)
	}
}

func TestVersaoNova(t *testing.T) {
	f := newFixture(t)
	f.login("/")
	f.alice.API.Version, f.bob.API.Version = "1.0.0", "2.0.0"
	if _, err := f.bob.Me(f.ctx); err != nil { // bob reports 2.0.0; the server announces it to others
		t.Fatal(err)
	}
	fl := f.abrir(abaTeste, true)
	fl.proximo("conn")
	if _, err := f.alice.Me(f.ctx); err != nil {
		t.Fatal(err)
	}
	f.w.m.checarVersao()
	v := fl.proximo("versao")
	if !strings.Contains(v.Dados, "2.0.0") || !strings.Contains(v.Dados, "1.0.0") {
		t.Errorf("versao = %s", v.Dados)
	}
	if r := f.get("/"); !strings.Contains(r.Body, "Versão 2.0.0 do asterism disponível") {
		t.Errorf("a página não leva o aviso:\n%s", r.Body)
	}
}

func TestConexaoComFalha(t *testing.T) {
	f := newFixture(t)
	f.login("/")
	fl := f.abrir(abaTeste, true)
	fl.proximo("conn")
	f.w.m.onStatus(errors.New("dial tcp 10.0.0.1:1: connection refused"))
	c := fl.proximo("conn")
	if !strings.Contains(c.Dados, `"erro"`) {
		t.Errorf("conn = %s", c.Dados)
	}
	f.w.m.onStatus(nil)
	if c = fl.proximo("conn"); strings.Contains(c.Dados, `"erro"`) {
		t.Errorf("a recuperação ainda traz erro: %s", c.Dados)
	}
	f.w.m.onConn(core.ConnLive, 1234)
	if c = fl.proximo("conn"); !strings.Contains(c.Dados, "tempo-real") {
		t.Errorf("conn = %s", c.Dados)
	}
}

// With an older app (Fyne) holding app.lock the web refuses to start, and the other way round.
func TestRunComAppAberto(t *testing.T) {
	f := newFixture(t)
	rel, err := f.alice.Home.Lock() // the app
	if err != nil {
		t.Fatal(err)
	}
	err = Run(context.Background(), f.alice.Home, "v", freePort(t), true, io.Discard)
	if !errors.Is(err, errAppAberto) || !strings.Contains(err.Error(), "app") {
		t.Errorf("Run com o app aberto = %v", err)
	}
	// web.lock was released: the web can start once the app leaves
	if r, err := f.alice.Home.LockName("web.lock"); err != nil {
		t.Errorf("web.lock ficou preso: %v", err)
	} else {
		r()
	}
	rel()
	if err := appLivre(f.alice.Home); err != nil {
		t.Errorf("appLivre = %v", err)
	}
}

// With the real poller: what bob does reaches the stream as ids, and the
// connection state arrives.
func TestPollerAlimentaOStream(t *testing.T) {
	f := newFixtureWith(t, func(w *Server) { w.semPoller = false })
	f.login("/")
	fl := f.abrir(abaTeste, true)
	fl.proximo("conn")
	th, _, _, err := f.bob.NewThread(f.ctx, core.NewThread{To: "alice", Title: "Chegou agora", Body: "oi"})
	if err != nil {
		t.Fatal(err)
	}
	for {
		m := fl.proximo("mudou")
		if strings.Contains(m.Dados, th.ID) {
			break
		}
	}
	if strings.Contains(fl.tudo(), "Chegou agora") {
		t.Errorf("o título foi para o stream:\n%s", fl.tudo())
	}
}
