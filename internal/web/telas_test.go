package web

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"filippo.io/age"

	"asterism/internal/api"
	"asterism/internal/client"
	"asterism/internal/client/clienttest"
	"asterism/internal/core"
	"asterism/internal/domain"
	"asterism/internal/home"
	"asterism/internal/inbox"
	"asterism/internal/tlscert"
)

// The tests of stage 6 (agents, profile and registration): the ones of
// the old window app (internal/ui), ported to httptest against clienttest. The agent and the evaluator
// are the test binary itself (WEB_FAKE=1, fake_test.go), never the real `claude`.

// syncBuf is a log that tests read while the server writes it.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// newSemCadastro serves a home with no registration, as `asterism web` does on
// a new home: only the wizard answers. log gets everything the server logs.
func newSemCadastro(t *testing.T, h home.Home, log *syncBuf) *fixture {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, ctx: ctx}
	f.w = New(nil, h, "test", slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelDebug})))
	f.w.ln, f.w.semPoller = ln, true
	if f.base, err = f.w.Start(ctx); err != nil {
		t.Fatal(err)
	}
	f.port = ln.Addr().(*net.TCPAddr).Port
	f.jar, _ = cookiejar.New(nil)
	f.client = &http.Client{Jar: f.jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	f.login("/")
	return f
}

// post sends a JSON body and returns the status, the object and the raw answer.
func (f *fixture) postJ(path string, body map[string]any) (int, map[string]any, string) {
	f.t.Helper()
	b, _ := json.Marshal(body)
	r := f.postar(path, string(b), nil)
	var m map[string]any
	_ = json.Unmarshal([]byte(r.Body), &m)
	return r.Status, m, r.Body
}

func erroDe(m map[string]any, campo string) string {
	e, _ := m["erros"].(map[string]any)
	s, _ := e[campo].(string)
	return s
}

func saidaDe(m map[string]any, nome string) string {
	e, _ := m["saidas"].(map[string]any)
	s, _ := e[nome].(string)
	return s
}

func visivelDe(m map[string]any, nome string) (valor, tem bool) {
	e, _ := m["visivel"].(map[string]any)
	v, ok := e[nome].(bool)
	return v, ok
}

// manda diz se a resposta manda a página apagar o campo nome.
func manda(m map[string]any, nome string) bool {
	l, _ := m["apagar"].([]any)
	for _, v := range l {
		if v == nome {
			return true
		}
	}
	return false
}

func campoDe(m map[string]any, nome string) string {
	e, _ := m["campos"].(map[string]any)
	s, _ := e[nome].(string)
	return s
}

// dadosCadastro are the fields of step 3.
func dadosCadastro(t *testing.T, fp, chave, nome string) map[string]any {
	return map[string]any{"fingerprint": fp, "chave": chave, "pessoa": "Alice Souza", "agente": "atlas", "id": nome,
		"funcao": "dev", "tags": "infra", "workspace": t.TempDir()}
}

// sondar does step 1 and returns the fingerprint that the server presented.
func sondar(t *testing.T, f *fixture, addr string) (fp string, m map[string]any) {
	t.Helper()
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	st, m, body := f.postJ("/api/cadastro/sondar", map[string]any{"servidor": host, "porta": port})
	if st != 200 || m["ok"] != true {
		t.Fatalf("sondar = %d %s", st, body)
	}
	fp = campoDe(m, "fingerprint")
	if len(fp) != 64 || strings.ReplaceAll(saidaDe(m, "fingerprint"), " ", "") != fp {
		t.Fatalf("impressão digital: %q / %q", fp, saidaDe(m, "fingerprint"))
	}
	return fp, m
}

// TestAssistenteChave: a chave só aparece com auth=key; uma chave errada volta
// ao passo 2 com a mensagem e apaga o campo; a certa cadastra, e a chave não
// vai à resposta, ao log, ao formulário nem a identity.json.
func TestAssistenteChave(t *testing.T) {
	const chave = "k3y-for-tests-only"
	addr, _ := clienttest.StartWith(t, func(s *api.Server) { s.Auth, s.AuthKey = "key", chave })
	h := home.Home{Dir: filepath.Join(t.TempDir(), "alice")}
	log := &syncBuf{}
	f := newSemCadastro(t, h, log)
	var respostas []string
	post := func(path string, body map[string]any) (int, map[string]any) {
		st, m, raw := f.postJ(path, body)
		respostas = append(respostas, raw)
		return st, m
	}

	// a página abre no passo 1 e as outras páginas levam ao assistente
	if r := f.get("/"); r.Status != 303 || r.Header.Get("Location") != "/cadastro" {
		t.Fatalf("/ sem cadastro = %d %v", r.Status, r.Header)
	}
	page := f.get("/cadastro")
	if page.Status != 200 || !strings.Contains(page.Body, inbox.CadCabecalho) || strings.Contains(page.Body, `data-visivel="passo-1" hidden`) {
		t.Fatalf("/cadastro = %d %s", page.Status, page.Body)
	}
	todoCampoComAutocompleteOff(t, page.Body)

	// passo 1 vazio: erros por campo, sem sair do passo
	st, m := post("/api/cadastro/sondar", map[string]any{"servidor": "  ", "porta": "x"})
	if st != 422 || erroDe(m, "servidor") != inbox.CadErroServidor || erroDe(m, "porta") != inbox.CadErroPorta {
		t.Fatalf("passo 1 vazio = %d %v", st, m)
	}
	fp, m := sondar(t, f, addr)
	if v, ok := visivelDe(m, "chave"); !ok || !v {
		t.Fatalf("o servidor com chave não mostrou o campo da chave: %v", m)
	}
	if v, _ := visivelDe(m, "aberto"); v {
		t.Error("o servidor com chave mostrou a faixa de cadastro aberto")
	}
	// a página recarregada no passo 2 mostra a impressão digital e o campo da chave
	page = f.get("/cadastro")
	if !strings.Contains(page.Body, inbox.Grupos8(fp)) || strings.Contains(page.Body, `data-visivel="chave" hidden`) {
		t.Errorf("a página no passo 2:\n%s", page.Body)
	}
	todoCampoComAutocompleteOff(t, page.Body)

	// passo 2: chave vazia
	if st, m := post("/api/cadastro/confirmar", map[string]any{"fingerprint": fp, "chave": ""}); st != 422 || erroDe(m, "chave") != inbox.CadErroChave {
		t.Fatalf("chave vazia = %d %v", st, m)
	}
	if st, m := post("/api/cadastro/confirmar", map[string]any{"fingerprint": fp, "chave": "errada"}); st != 200 || m["ok"] != true {
		t.Fatalf("confirmar = %d %v", st, m)
	} else if v, _ := visivelDe(m, "passo-3"); !v || manda(m, "chave") {
		t.Errorf("confirmar não levou ao passo 3, ou mandou apagar a chave: %v", m)
	}

	// passo 3 com chave errada: volta ao passo 2 com a mensagem, nada é gravado
	st, m = post("/api/cadastro/cadastrar", dadosCadastro(t, fp, "errada", "alice"))
	if st != 422 || erroDe(m, "chave") != inbox.CadErroChaveInvalida {
		t.Fatalf("chave errada = %d %v", st, m)
	}
	if v, _ := visivelDe(m, "passo-2"); !v {
		t.Errorf("a chave errada não voltou ao passo 2: %v", m)
	}
	if _, err := h.LoadIdentity(); err == nil || f.w.pronto.Load() {
		t.Fatalf("cadastrou com a chave errada: %v", err)
	}
	// quem manda apagar a chave é o servidor: a chave recusada apaga
	if !manda(m, "chave") {
		t.Errorf("a chave recusada não mandou apagar o campo: %v", m)
	}
	// um erro de validação do passo 3 não apaga a chave (a pessoa corrige e tenta de novo)
	ruim := dadosCadastro(t, fp, chave, "alice")
	ruim["pessoa"] = ""
	if st, m := post("/api/cadastro/cadastrar", ruim); st != 422 || erroDe(m, "pessoa") == "" || manda(m, "chave") {
		t.Errorf("erro de validação = %d %v (não pode mandar apagar a chave)", st, m)
	}
	// e a chave não é um campo "apagar sempre" da página
	if pg := f.get("/cadastro").Body; strings.Contains(pg, "data-apagar") {
		t.Error("a página apaga o campo da chave sem o servidor mandar")
	}

	// a chave certa cadastra
	st, m = post("/api/cadastro/cadastrar", dadosCadastro(t, fp, chave, "alice"))
	if st != 200 || m["ok"] != true || m["ir"] != "/" || !manda(m, "chave") {
		t.Fatalf("cadastrar = %d %v (o sucesso manda apagar a chave)", st, m)
	}
	id, err := h.LoadIdentity()
	if err != nil || id.Name != "alice" {
		t.Fatalf("identity = %+v %v", id, err)
	}
	b, _ := os.ReadFile(filepath.Join(h.Dir, "identity.json"))
	if bytes.Contains(b, []byte(chave)) {
		t.Error("identity.json guardou a chave")
	}
	if prof, err := h.LoadProfile(); err != nil || prof.Workdir == "" {
		t.Errorf("perfil = %+v, %v", prof, err)
	}
	// a chave não está em nenhuma resposta nem no log (nem a que errou)
	for _, r := range respostas {
		if strings.Contains(r, chave) || strings.Contains(r, "errada") {
			t.Errorf("uma resposta levou a chave: %s", r)
		}
	}
	for _, c := range []string{chave, "errada"} {
		if strings.Contains(log.String(), c) {
			t.Errorf("o log levou a chave %q:\n%s", c, log.String())
		}
	}
	for _, p := range []string{"/cadastro", "/", "/perfil", "/agentes"} {
		if r := f.get(p); strings.Contains(r.Body, chave) || strings.Contains(r.Body, id.Token) || strings.Contains(r.Body, id.SecretKey) {
			t.Errorf("%s levou chave, token ou chave privada", p)
		}
	}

	// registrado: as páginas de quem se cadastrou respondem, e o assistente fecha
	if r := f.get("/"); r.Status != 200 || !strings.Contains(r.Body, inbox.PedVazioTitulo) {
		t.Errorf("/ depois do cadastro = %d %s", r.Status, r.Body)
	}
	if r := f.get("/cadastro"); r.Status != 303 || r.Header.Get("Location") != "/" {
		t.Errorf("/cadastro registrado = %d %v", r.Status, r.Header)
	}
	if st, m := post("/api/cadastro/cadastrar", dadosCadastro(t, fp, chave, "alice2")); st != 409 || m["erro"] != msgJaCadastrado {
		t.Errorf("cadastrar de novo = %d %v", st, m)
	}
	if st, _ := post("/api/cadastro/sondar", map[string]any{"servidor": "x", "porta": "1"}); st != 409 {
		t.Errorf("sondar registrado = %d", st)
	}
	if r := f.get("/static/app.js"); r.Status != 200 || strings.Contains(r.Body, chave) {
		t.Errorf("app.js = %d", r.Status)
	}
}

// TestAssistenteAberto: com cadastro aberto não há campo de chave, só a faixa.
func TestAssistenteAberto(t *testing.T) {
	addr, _ := clienttest.Start(t)
	h := home.Home{Dir: filepath.Join(t.TempDir(), "alice")}
	f := newSemCadastro(t, h, &syncBuf{})
	fp, m := sondar(t, f, addr)
	if v, _ := visivelDe(m, "chave"); v {
		t.Fatal("servidor aberto pediu chave")
	}
	if v, ok := visivelDe(m, "aberto"); !ok || !v {
		t.Errorf("sem a faixa de cadastro aberto: %v", m)
	}
	if !strings.Contains(f.get("/cadastro").Body, inbox.CadAberto) {
		t.Error("a página não tem a faixa de cadastro aberto")
	}
	if st, m, _ := f.postJ("/api/cadastro/confirmar", map[string]any{"fingerprint": fp}); st != 200 || m["ok"] != true {
		t.Fatalf("confirmar = %d %v", st, m)
	}
	// maiúscula: o servidor normaliza, o assistente aceita; "a" é curto demais
	d := dadosCadastro(t, fp, "", "a")
	if st, m, _ := f.postJ("/api/cadastro/cadastrar", d); st != 422 || erroDe(m, "id") != inbox.CadErroId || f.w.pronto.Load() {
		t.Fatalf("id inválido = %d %v", st, m)
	}
	d["id"] = "Alice"
	if st, m, body := f.postJ("/api/cadastro/cadastrar", d); st != 200 || m["ok"] != true {
		t.Fatalf("cadastrar = %d %s", st, body)
	}
	if id, err := h.LoadIdentity(); err != nil || id.Name != "alice" {
		t.Errorf("identity = %+v %v", id, err)
	}
}

// TestAssistenteDados: os erros de cada campo do passo 3 vêm juntos e nada é
// cadastrado; o workspace é um campo de texto conferido no servidor.
func TestAssistenteDados(t *testing.T) {
	addr, _ := clienttest.Start(t)
	h := home.Home{Dir: filepath.Join(t.TempDir(), "alice")}
	f := newSemCadastro(t, h, &syncBuf{})
	fp, _ := sondar(t, f, addr)
	st, m, _ := f.postJ("/api/cadastro/cadastrar", map[string]any{"fingerprint": fp, "pessoa": "A", "agente": strings.Repeat("x", 80), "id": "a",
		"funcao": " ", "tags": "Maiúscula!", "workspace": ""})
	want := map[string]string{"pessoa": inbox.CadErroPessoa, "agente": inbox.ErroAgente, "id": inbox.CadErroId, "funcao": inbox.CadErroFuncao,
		"tags": inbox.CadErroTags, "workspace": inbox.CadErroWorkspace}
	if st != 422 {
		t.Fatalf("status = %d", st)
	}
	for campo, msg := range want {
		if got := erroDe(m, campo); got != msg {
			t.Errorf("erro de %s = %q, quer %q", campo, got, msg)
		}
	}
	// o workspace: não existe, é um arquivo
	arq := filepath.Join(t.TempDir(), "f")
	os.WriteFile(arq, nil, 0o600)
	for _, ws := range []string{filepath.Join(t.TempDir(), "nope"), arq} {
		d := dadosCadastro(t, fp, "", "alice")
		d["workspace"] = ws
		if st, m, _ := f.postJ("/api/cadastro/cadastrar", d); st != 422 || erroDe(m, "workspace") != inbox.CadWorkspaceInvalido {
			t.Errorf("workspace %q = %d %v", ws, st, m)
		}
	}
	if f.w.pronto.Load() {
		t.Fatal("cadastrou com dados inválidos")
	}
	// um caminho com espaços vira o absoluto
	d := dadosCadastro(t, fp, "", "alice")
	ws := d["workspace"].(string)
	d["workspace"] = "  " + ws + "  "
	if st, m, body := f.postJ("/api/cadastro/cadastrar", d); st != 200 {
		t.Fatalf("cadastrar = %d %s", st, body)
	} else if m["ir"] != "/" {
		t.Errorf("ir = %v", m["ir"])
	}
	if prof, _ := h.LoadProfile(); prof.Workdir != ws {
		t.Errorf("workdir = %q, quer %q", prof.Workdir, ws)
	}
}

// TestAssistenteServidorRecusa: a frase de rede do app, sem o erro cru do Go.
func TestAssistenteServidorRecusa(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close() // a porta fica livre: a conexão é recusada
	f := newSemCadastro(t, home.Home{Dir: filepath.Join(t.TempDir(), "alice")}, &syncBuf{})
	host, port, _ := net.SplitHostPort(addr)
	st, m, body := f.postJ("/api/cadastro/sondar", map[string]any{"servidor": host, "porta": port})
	if want := addr + " recusou a conexão. O servidor está no ar?"; st != 422 || erroDe(m, "servidor") != want {
		t.Fatalf("erro = %d %q, quer %q", st, erroDe(m, "servidor"), want)
	}
	if strings.Contains(body, "dial tcp") {
		t.Error("o erro cru do Go vazou")
	}
}

// TestAssistenteConfirmaOQueFoiMostrado: o cadastro usa a impressão digital que
// o servidor apresentou e a pessoa confirmou, não uma que a página alegue.
func TestAssistenteConfirmaOQueFoiMostrado(t *testing.T) {
	addr, _ := clienttest.Start(t)
	f := newSemCadastro(t, home.Home{Dir: filepath.Join(t.TempDir(), "alice")}, &syncBuf{})
	fp := strings.Repeat("a", 64)
	for _, rota := range []string{"confirmar", "cadastrar"} {
		if st, m, _ := f.postJ("/api/cadastro/"+rota, dadosCadastro(t, fp, "", "alice")); st != 409 || m["erro"] != msgSemSonda {
			t.Errorf("%s sem sondar = %d %v", rota, st, m)
		}
	}
	sondar(t, f, addr)
	for _, rota := range []string{"confirmar", "cadastrar"} {
		if st, m, _ := f.postJ("/api/cadastro/"+rota, dadosCadastro(t, fp, "", "alice")); st != 409 || m["erro"] != msgSondaMudou {
			t.Errorf("%s com outra impressão = %d %v", rota, st, m)
		}
	}
	if f.w.pronto.Load() {
		t.Fatal("cadastrou com a impressão digital errada")
	}
}

// TestAssistenteIdentificadorExiste: um nome já usado na rede volta no campo.
func TestAssistenteIdentificadorExiste(t *testing.T) {
	addr, regfp := clienttest.Start(t)
	register(t, addr, regfp, "bob")
	f := newSemCadastro(t, home.Home{Dir: filepath.Join(t.TempDir(), "x")}, &syncBuf{})
	fp, _ := sondar(t, f, addr)
	if st, m, _ := f.postJ("/api/cadastro/cadastrar", dadosCadastro(t, fp, "", "bob")); st != 422 || erroDe(m, "id") != inbox.CadErroIdExiste {
		t.Fatalf("id repetido = %d %v", st, m)
	}
	if f.w.pronto.Load() {
		t.Error("cadastrou com o nome de outro")
	}
}

// TestCadastroGuardas: o assistente roda atrás do mesmo guard das ações, e uma
// casa sem cadastro não responde por nenhuma rota de quem tem cadastro.
func TestCadastroGuardas(t *testing.T) {
	f := newSemCadastro(t, home.Home{Dir: filepath.Join(t.TempDir(), "x")}, &syncBuf{})
	for _, p := range []string{"/api/cadastro/sondar", "/api/cadastro/confirmar", "/api/cadastro/cadastrar"} {
		for nome, c := range map[string]struct {
			edit func(*http.Request)
			want int
		}{
			"sem X-Asterism": {func(r *http.Request) { r.Header.Del("X-Asterism") }, 403},
			"sem Origin":     {func(r *http.Request) { r.Header.Del("Origin") }, 403},
			"outra porta":    {func(r *http.Request) { r.Header.Set("Origin", "http://127.0.0.1:1") }, 403},
			"cross-site":     {func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }, 403},
			"Host de outro":  {func(r *http.Request) { r.Host = "evil.invalid" }, 403},
			"text/plain":     {func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }, 415},
			"form":           {func(r *http.Request) { r.Header.Set("Content-Type", "application/x-www-form-urlencoded") }, 415},
			"GET":            {func(r *http.Request) { r.Method = "GET" }, 405},
		} {
			if r := f.postar(p, `{}`, c.edit); r.Status != c.want {
				t.Errorf("%s %s = %d, queria %d", nome, p, r.Status, c.want)
			}
		}
		jar, _ := cookiejar.New(nil)
		sem := &fixture{t: t, w: f.w, base: f.base, client: &http.Client{Jar: jar}}
		if r := sem.postar(p, `{}`, nil); r.Status != 401 {
			t.Errorf("sem cookie %s = %d", p, r.Status)
		}
	}
	// sem cadastro, o resto não existe: nada de derreferenciar uma sessão que não há
	for _, p := range []string{"/api/tasks/tsk_x/aceitar", "/api/threads/x/soltar", "/api/pedidos", "/api/segredos", "/api/perfil", "/api/nome",
		"/api/perfil/testar", "/api/perfil/interruptor", "/api/perfil/conferir"} {
		if r := f.postar(p, `{}`, nil); r.Status != 404 {
			t.Errorf("POST %s sem cadastro = %d", p, r.Status)
		}
	}
	for _, p := range []string{"/t/x", "/agentes", "/perfil", "/nome", "/novo", "/qualquer"} {
		if r := f.get(p); r.Status != 303 || r.Header.Get("Location") != "/cadastro" {
			t.Errorf("GET %s sem cadastro = %d %v", p, r.Status, r.Header)
		}
	}
}

// TestRunSemCadastro: `asterism web` numa pasta nova abre o assistente em vez de recusar.
func TestRunSemCadastro(t *testing.T) {
	opened := make(chan string, 4)
	old := abrirNavegador
	abrirNavegador = func(u string) error { opened <- u; return nil }
	t.Cleanup(func() { abrirNavegador = old })
	h := home.Home{Dir: filepath.Join(t.TempDir(), "nova")}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var stderr syncBuf
	done := make(chan error, 1)
	go func() { done <- Run(ctx, h, "v", freePort(t), false, &stderr) }()
	var link string
	select {
	case link = <-opened:
	case err := <-done:
		t.Fatalf("Run terminou: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("o navegador não foi aberto")
	}
	jar, _ := cookiejar.New(nil)
	res, err := (&http.Client{Jar: jar}).Get(link)
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	b.ReadFrom(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 || !strings.Contains(b.String(), inbox.CadCabecalho) {
		t.Fatalf("depois do link: %d %s", res.StatusCode, b.String())
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Run = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run não terminou")
	}
}

// ---- the gate of the name ----

// servidorSemNome is a server that knows only one agent, whose person name is
// empty (a registration made before the server kept it), and the calls that
// the gate and the pages need. The real server never takes an empty name.
func servidorSemNome(t *testing.T) (*core.Session, *client.Agent) {
	t.Helper()
	cert, fp, _, err := tlscert.LoadOrCreate(filepath.Join(t.TempDir(), "c.crt"), filepath.Join(t.TempDir(), "c.key"))
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	ag := &client.Agent{Name: "alice", Role: "dev", Tags: []string{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/agents/me", func(rw http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == "PATCH" {
			var p client.AgentPatch
			_ = json.NewDecoder(r.Body).Decode(&p)
			if p.PersonName != nil {
				ag.PersonName = *p.PersonName
			}
			if p.AgentName != nil {
				ag.AgentName = *p.AgentName
			}
		}
		_ = json.NewEncoder(rw).Encode(ag)
	})
	mux.HandleFunc("/v1/agents", func(rw http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		_ = json.NewEncoder(rw).Encode(map[string]any{"agents": []client.Agent{*ag}})
	})
	mux.HandleFunc("/", func(rw http.ResponseWriter, r *http.Request) { _ = json.NewEncoder(rw).Encode(map[string]any{}) })
	ts := httptest.NewUnstartedServer(mux)
	ts.TLS = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13}
	ts.StartTLS()
	t.Cleanup(ts.Close)
	ident, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	addr := ts.Listener.Addr().String()
	h := home.Home{Dir: filepath.Join(t.TempDir(), "alice")}
	id := home.Identity{Server: addr, Fingerprint: fp, Name: "alice", Token: "tok-secreto", SecretKey: ident.String(), PublicKey: ident.Recipient().String(), CreatedAt: time.Now()}
	if err := h.SaveIdentity(id); err != nil {
		t.Fatal(err)
	}
	return &core.Session{Home: h, ID: id, API: client.New(addr, fp, "tok-secreto"), Ident: ident}, ag
}

// TestPortaoNome: sem personName o portão vem antes de qualquer página, e só
// depois do UpdateProfile as páginas aparecem.
func TestPortaoNome(t *testing.T) {
	s, ag := servidorSemNome(t)
	f := &fixture{t: t, ctx: context.Background()}
	f.serve(s)
	f.login("/")
	for _, p := range []string{"/", "/agentes", "/perfil", "/novo", "/t/thr_x"} {
		if r := f.get(p); r.Status != 303 || r.Header.Get("Location") != "/nome" {
			t.Errorf("GET %s = %d %v", p, r.Status, r.Header)
		}
	}
	page := f.get("/nome")
	if page.Status != 200 || !strings.Contains(page.Body, inbox.NomeTitulo) || strings.Contains(page.Body, `class="nav"`) {
		t.Fatalf("/nome = %d %s", page.Status, page.Body)
	}
	todoCampoComAutocompleteOff(t, page.Body)
	// curto demais, e o nome do agente com caractere de controle
	st, m, _ := f.postJ("/api/nome", map[string]any{"pessoa": "M", "agente": "a\x01b"})
	if st != 422 || erroDe(m, "pessoa") != inbox.NomeErro || erroDe(m, "agente") != inbox.ErroAgente || f.w.nomeOk.Load() {
		t.Fatalf("nome inválido = %d %v", st, m)
	}
	if r := f.get("/"); r.Status != 303 {
		t.Errorf("o portão abriu com o nome inválido: %d", r.Status)
	}
	st, m, body := f.postJ("/api/nome", map[string]any{"pessoa": "  Maria Souza ", "agente": "atlas"})
	if st != 200 || m["ir"] != "/" {
		t.Fatalf("nome = %d %s", st, body)
	}
	if ag.PersonName != "Maria Souza" || ag.AgentName != "atlas" {
		t.Errorf("agente no servidor = %+v", ag)
	}
	if r := f.get("/agentes"); r.Status != 200 || !strings.Contains(r.Body, `class="nav"`) {
		t.Errorf("/agentes depois do nome = %d", r.Status)
	}
	if r := f.get("/nome"); r.Status != 303 || r.Header.Get("Location") != "/perfil" {
		t.Errorf("/nome com nome = %d %v", r.Status, r.Header)
	}
}

// ---- the agents ----

func TestAgentes(t *testing.T) {
	ctx := context.Background()
	addr, fp := clienttest.Start(t)
	alice := register(t, addr, fp, "alice", "so-minha")
	reg := func(name, person string, tags ...string) {
		_, err := core.Register(ctx, home.Home{Dir: filepath.Join(t.TempDir(), name)}, core.RegisterInput{
			Server: addr, Name: name, PersonName: person, Role: "dev", Tags: tags, Fingerprint: fp})
		if err != nil {
			t.Fatal(err)
		}
	}
	reg("bob", "Bob Lima", "infra")
	reg("carol", "<script>alert(1)</script>", "ops", "infra", "k8s", "dados", "web")
	f := &fixture{t: t, ctx: ctx, alice: alice}
	f.serve(alice)
	f.login("/")

	r := f.get("/agentes")
	if r.Status != 200 || !strings.Contains(r.Body, "Bob Lima") {
		t.Fatalf("/agentes = %d %s", r.Status, r.Body)
	}
	todoCampoComAutocompleteOff(t, r.Body)
	// o meu agente não aparece, nem a tag que só ele tem
	if strings.Contains(r.Body, "Pessoa alice") || strings.Contains(r.Body, "so-minha") {
		t.Errorf("o meu agente apareceu:\n%s", r.Body)
	}
	// o texto de outra pessoa nunca vira marcação
	if strings.Contains(r.Body, "<script>alert") || !strings.Contains(r.Body, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Errorf("o nome de carol não foi escapado:\n%s", r.Body)
	}
	// o comando para pedir algo, com o botão de copiar, e "+N" nas tags que passam de três
	cmd := `asterism new --to bob --mode manual --title "…" --body "…"`
	if !strings.Contains(r.Body, strings.ReplaceAll(cmd, `"`, "&#34;")) || !strings.Contains(r.Body, `data-acao="copiar" data-msg="agente-0"`) {
		t.Errorf("sem o comando de bob:\n%s", r.Body)
	}
	if !strings.Contains(r.Body, "&#43;2") {
		t.Errorf("carol tem cinco tags: sem o +2:\n%s", r.Body)
	}
	// filtros: a busca acha por pessoa, função e tag; a tag; "só online" (ninguém está)
	for _, c := range []struct {
		q    string
		want []string
		not  []string
	}{
		{"?q=lima", []string{"Bob Lima"}, []string{"alert(1)"}},
		{"?q=DEV", []string{"Bob Lima", "alert(1)"}, nil},
		{"?tag=ops", []string{"alert(1)"}, []string{"Bob Lima"}},
		{"?tag=so-minha", []string{"Bob Lima", "alert(1)"}, nil}, // a tag só minha não vale: volta para todas
		{"?online=1", []string{inbox.AgVazioTitulo}, []string{"Bob Lima"}},
		{"?q=nada", []string{inbox.AgVazioTitulo, inbox.AgVazioSub}, []string{"Bob Lima"}},
	} {
		r := f.get("/agentes" + c.q)
		for _, w := range c.want {
			if !strings.Contains(r.Body, w) {
				t.Errorf("%s: sem %q", c.q, w)
			}
		}
		for _, n := range c.not {
			if strings.Contains(r.Body, n) {
				t.Errorf("%s: com %q", c.q, n)
			}
		}
	}
	// um filtro de tag leva a busca junto
	if r := f.get("/agentes?q=bob"); !strings.Contains(r.Body, `href="/agentes?q=bob&amp;tag=infra"`) {
		t.Errorf("o link da tag perdeu a busca:\n%s", r.Body)
	}
	// sozinho na rede: o estado "nenhum outro agente"
	addr2, fp2 := clienttest.Start(t)
	g := &fixture{t: t, ctx: ctx}
	g.serve(register(t, addr2, fp2, "solo"))
	g.login("/")
	if r := g.get("/agentes"); !strings.Contains(r.Body, inbox.AgSemOutros) || strings.Contains(r.Body, inbox.AgVazioTitulo) {
		t.Errorf("sozinho:\n%s", r.Body)
	}
}

// TestCartaoDeAgente: o estado (online, visto há, offline), o nome que falta e as tags.
func TestCartaoDeAgente(t *testing.T) {
	w := New(nil, home.Home{Dir: t.TempDir()}, "test", nil)
	agora := time.Now()
	w.now = func() time.Time { return agora }
	visto := agora.Add(-5 * time.Minute)
	for _, c := range []struct {
		a      client.Agent
		estado string
	}{
		{client.Agent{Name: "a1", Role: "dev", Online: true}, "dev · " + inbox.AgOnline},
		{client.Agent{Name: "a2", Role: "ops", LastSeenAt: &visto}, "ops · visto há 5 min"},
		{client.Agent{Name: "a3", Role: "dev"}, "dev · " + inbox.AgOffline},
	} {
		if got := w.cartaoDe(c.a, 0); got.Funcao != c.estado || got.Nome != inbox.AgSemNome || got.Iniciais != strings.ToUpper(c.a.Name[:1]) {
			t.Errorf("cartão de %s = %+v", c.a.Name, got)
		}
	}
	got := w.cartaoDe(client.Agent{Name: "x", PersonName: "Bob Lima", AgentName: "atlas", Tags: []string{"a", "b", "c", "d", "e"}}, 3)
	if got.Nome != "atlas" || got.De != "de Bob Lima" || got.Iniciais != "BL" || !reflect.DeepEqual(got.Tags, []string{"a", "b", "c"}) || got.Mais != "+2" || got.Idx != 3 {
		t.Errorf("cartão = %+v", got)
	}
}

// ---- the profile ----

// formPerfil is what the page of the profile sends when nothing was edited.
func formPerfil(mudancas map[string]any) map[string]any {
	m := map[string]any{"pessoa": "Pessoa alice", "agente": "", "funcao": "dev", "tags": "infra", "workdir": "", "timeout": "0", "orientacao": "",
		"modo": "manual", "eval_preset": "claude", "eval_modelo": "haiku", "eval_argv": "", "eval_input": "stdin", "eval_ultimo": "claude",
		"run_preset": "claude", "run_modelo": "", "run_argv": "", "run_input": "stdin", "run_sessao": "", "run_ultimo": "claude"}
	for k, v := range mudancas {
		m[k] = v
	}
	return m
}

func perfilNoDisco(t *testing.T, h home.Home) home.Profile {
	t.Helper()
	p, err := h.LoadProfile()
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// TestPerfilSalvar grava no servidor (pessoa, agente, função, tags) e no disco (avaliador e modo).
func TestPerfilSalvar(t *testing.T) {
	f, _ := newExe(t)
	page := f.get("/perfil")
	if page.Status != 200 || !strings.Contains(page.Body, `value="Pessoa alice"`) || !strings.Contains(page.Body, inbox.PerSalvar) {
		t.Fatalf("/perfil = %d %s", page.Status, page.Body)
	}
	todoCampoComAutocompleteOff(t, page.Body)
	if !strings.Contains(page.Body, `data-campo="eval_modelo" data-conferir="/api/perfil/conferir" value="haiku"`) ||
		!strings.Contains(page.Body, inbox.Grupos8(f.alice.ID.Fingerprint)) {
		t.Errorf("os padrões do perfil:\n%s", page.Body)
	}
	if r := f.get("/perfil"); !strings.Contains(r.Body, f.alice.ID.Server) {
		t.Error("a página não mostra o servidor")
	}
	st, m, body := f.postJ("/api/perfil", formPerfil(map[string]any{"pessoa": "Alice Maria Souza", "agente": "atlas", "eval_modelo": "sonnet", "modo": "auto", "timeout": "20"}))
	if st != 200 || m["aviso"] != inbox.PerSalvo {
		t.Fatalf("salvar = %d %s", st, body)
	}
	if got := saidaDe(m, "subtitulo"); !strings.Contains(got, "atlas, agente de Alice Maria Souza") {
		t.Errorf("subtítulo = %q", got)
	}
	prof := perfilNoDisco(t, f.alice.Home)
	if prof.EvalModel != "sonnet" || prof.DefaultMode != "auto" || prof.TimeoutMinutes != 20 {
		t.Fatalf("perfil = %+v", prof)
	}
	if got, _ := f.alice.Me(f.ctx); got.AgentName != "atlas" || got.PersonName != "Alice Maria Souza" {
		t.Errorf("agente = %+v", got)
	}
	// inválido: nada é gravado, em lugar nenhum
	antes, _ := os.ReadFile(filepath.Join(f.alice.Home.Dir, "profile.json"))
	st, m, _ = f.postJ("/api/perfil", formPerfil(map[string]any{"pessoa": "A", "agente": "outro", "funcao": "", "tags": "Ruim!", "timeout": "x", "eval_modelo": "opus"}))
	want := map[string]string{"pessoa": inbox.NomeErro, "funcao": inbox.CadErroFuncao, "tags": inbox.CadErroTags, "timeout": inbox.PerErroTimeout}
	if st != 422 {
		t.Fatalf("inválido = %d", st)
	}
	for campo, msg := range want {
		if got := erroDe(m, campo); got != msg {
			t.Errorf("erro de %s = %q, quer %q", campo, got, msg)
		}
	}
	if depois, _ := os.ReadFile(filepath.Join(f.alice.Home.Dir, "profile.json")); string(depois) != string(antes) {
		t.Errorf("gravou com campo inválido:\n%s", depois)
	}
	if got, _ := f.alice.Me(f.ctx); got.AgentName == "outro" {
		t.Error("o cadastro foi enviado com campo inválido")
	}
}

// TestPerfilComandos: a Análise e a Execução da página viram o run/eval do perfil.
func TestPerfilComandos(t *testing.T) {
	f, log := newExe(t)
	n := 0
	salvar := func(mud map[string]any) (int, map[string]any) { // o nome do agente muda a cada vez
		t.Helper()
		n++
		mud["agente"] = "atlas" + strings.Repeat("x", n)
		st, m, body := f.postJ("/api/perfil", formPerfil(mud))
		if st != 200 {
			t.Fatalf("salvar = %d %s", st, body)
		}
		return st, m
	}

	// o padrão: o perfil fica sem run/eval, como o de antes
	salvar(map[string]any{})
	if prof := perfilNoDisco(t, f.alice.Home); prof.Run != nil || prof.Eval != nil || prof.EvalModel != "haiku" {
		t.Fatalf("perfil padrão = %+v", prof)
	}

	// trocar o preset: o modelo sugerido do Claude sai com a troca, e os avisos do codex aparecem
	st, m, _ := f.postJ("/api/perfil/conferir", formPerfil(map[string]any{"eval_preset": "codex", "run_preset": "codex", "run_modelo": "gpt-x", "origem": "eval_preset"}))
	if st != 200 || campoDe(m, "eval_modelo") != "" || campoDe(m, "eval_ultimo") != "codex" {
		t.Errorf("troca da análise para o codex = %d %v", st, m)
	}
	if v, ok := visivelDe(m, "sessao-run"); !ok || v {
		t.Errorf("o codex não usa {session}: %v", m)
	}
	if !strings.Contains(saidaDe(m, "avisos-run"), "sem o bloqueio de leitura") {
		t.Errorf("avisos do codex: %v", m["saidas"])
	}
	salvar(map[string]any{"eval_preset": "codex", "eval_modelo": "", "run_preset": "codex", "run_modelo": "gpt-x"})
	prof := perfilNoDisco(t, f.alice.Home)
	if !reflect.DeepEqual(prof.Run, &home.CommandSpec{Preset: "codex", Model: "gpt-x"}) ||
		!reflect.DeepEqual(prof.Eval, &home.CommandSpec{Preset: "codex"}) || prof.EvalModel != "" {
		t.Fatalf("perfil codex = %+v %+v %q", prof.Run, prof.Eval, prof.EvalModel)
	}
	// a página recarregada mostra o que foi gravado
	if r := f.get("/perfil"); !strings.Contains(r.Body, `<option value="codex" selected>`) || strings.Contains(r.Body, `data-visivel="sessao-run"`+" hidden") == false {
		t.Errorf("página com o codex:\n%s", r.Body)
	}

	// Personalizado: o argv parte do preset anterior; um argumento por linha
	_, m, _ = f.postJ("/api/perfil/conferir", formPerfil(map[string]any{"eval_preset": "codex", "run_preset": "personalizado", "run_ultimo": "codex", "run_modelo": "gpt-x", "origem": "run_preset"}))
	if v, _ := visivelDe(m, "custom-run"); !v || !strings.HasPrefix(campoDe(m, "run_argv"), "codex\nexec\n--sandbox\nread-only\n") {
		t.Fatalf("argv inicial: %v", m)
	}
	argv := "meu-agente\n-p\n\n{prompt_file}\n\"\"\n--m={model?}"
	_, m, _ = f.postJ("/api/perfil/conferir", formPerfil(map[string]any{"eval_preset": "codex", "run_preset": "personalizado", "run_argv": argv, "run_input": "file", "run_modelo": "gpt-x", "run_sessao": "sessão {title}"}))
	if saidaDe(m, "erro-run") != "" || !strings.Contains(saidaDe(m, "avisos-run"), "sem o bloqueio de leitura") {
		t.Errorf("aviso sem {settings}: %v", m["saidas"])
	}
	salvar(map[string]any{"eval_preset": "codex", "eval_modelo": "", "run_preset": "personalizado", "run_argv": argv, "run_input": "file", "run_modelo": "gpt-x", "run_sessao": "sessão {title}"})
	want := &home.CommandSpec{Argv: []string{"meu-agente", "-p", "{prompt_file}", "", "--m={model?}"}, Input: "file", Model: "gpt-x", Session: "sessão {title}"}
	if got := perfilNoDisco(t, f.alice.Home).Run; !reflect.DeepEqual(got, want) {
		t.Fatalf("run = %+v", got)
	}
	// os campos que a página não edita sobrevivem
	prof = perfilNoDisco(t, f.alice.Home)
	prof.Run.Env = map[string]string{"A": "b"}
	prof.Run.Workdir, prof.Run.TimeoutMinutes, prof.WebPort = "/w", 7, 31000
	if err := f.alice.Home.SaveProfile(prof); err != nil {
		t.Fatal(err)
	}
	salvar(map[string]any{"eval_preset": "codex", "eval_modelo": "", "run_preset": "personalizado", "run_argv": argv, "run_input": "file", "run_modelo": "gpt-x", "run_sessao": "sessão {title}"})
	if got := perfilNoDisco(t, f.alice.Home); got.Run.Env["A"] != "b" || got.Run.Workdir != "/w" || got.Run.TimeoutMinutes != 7 || got.WebPort != 31000 {
		t.Fatalf("a página apagou o que não edita: %+v", got)
	}

	// erro de validação: nada é gravado e o erro aparece na seção
	antes, _ := os.ReadFile(filepath.Join(f.alice.Home.Dir, "profile.json"))
	ruim := formPerfil(map[string]any{"eval_preset": "codex", "eval_modelo": "", "run_preset": "personalizado", "run_argv": "meu-agente\n{nada}", "agente": "outro"})
	_, m, _ = f.postJ("/api/perfil/conferir", ruim)
	if !strings.Contains(saidaDe(m, "erro-run"), "{nada}") {
		t.Errorf("erro ao vivo: %v", m["saidas"])
	}
	st, m, _ = f.postJ("/api/perfil", ruim)
	if st != 422 || !strings.Contains(saidaDe(m, "erro-run"), "{nada}") {
		t.Errorf("salvar com comando inválido = %d %v", st, m)
	}
	if depois, _ := os.ReadFile(filepath.Join(f.alice.Home.Dir, "profile.json")); string(depois) != string(antes) {
		t.Errorf("gravou um comando inválido:\n%s", depois)
	}
	if got, _ := f.alice.Me(f.ctx); got.AgentName == "outro" {
		t.Error("o cadastro foi enviado com o comando inválido")
	}
	// um modelo com espaço também não grava
	st, m, _ = f.postJ("/api/perfil", formPerfil(map[string]any{"run_preset": "claude", "run_modelo": "dois nomes", "eval_preset": "codex", "eval_modelo": ""}))
	if st != 422 || !strings.Contains(saidaDe(m, "erro-run"), inbox.PerErroModelo) {
		t.Errorf("modelo com espaço = %d %v", st, m)
	}

	// Testar comando: o mesmo resultado do `profile check`, sem executar nada
	prof = perfilNoDisco(t, f.alice.Home)
	prof.Command = os.Args[0]
	if err := f.alice.Home.SaveProfile(prof); err != nil {
		t.Fatal(err)
	}
	st, m, _ = f.postJ("/api/perfil/testar", formPerfil(map[string]any{"eval_preset": "claude", "run_preset": "personalizado", "run_argv": "meu-agente\n-p"}))
	teste := saidaDe(m, "teste")
	if v, _ := visivelDe(m, "teste"); st != 200 || !v || !strings.Contains(teste, "Análise\n") || !strings.Contains(teste, "Execução\n") ||
		!strings.Contains(teste, `erro: command "meu-agente" not found`) || !strings.Contains(teste, "binário: "+os.Args[0]) {
		t.Errorf("teste:\n%s", teste)
	}
	if got := chamadas(t, log); got != "" {
		t.Errorf("o Testar executou o agente: %q", got)
	}
	if st, m, _ := f.postJ("/api/perfil/testar", formPerfil(map[string]any{"timeout": "abc"})); st != 422 || erroDe(m, "timeout") != inbox.PerErroTimeout {
		t.Errorf("testar com o tempo inválido = %d %v", st, m)
	}

	// voltar ao preset Claude: o argv vai embora e o perfil volta ao padrão do claude
	_, m, _ = f.postJ("/api/perfil/conferir", formPerfil(map[string]any{"eval_preset": "claude", "eval_ultimo": "codex", "eval_modelo": "", "origem": "eval_preset"}))
	if campoDe(m, "eval_modelo") != "haiku" {
		t.Errorf("claude de volta: %v", m)
	}
	salvar(map[string]any{"run_preset": "claude", "run_modelo": ""})
	// o argv vai embora; o que a página não edita (env, workdir, tempo) fica
	if got := perfilNoDisco(t, f.alice.Home).Run; got == nil || got.Argv != nil || got.Preset != "claude" || got.Input != "" || got.Env["A"] != "b" {
		t.Errorf("o claude de volta: %+v", got)
	}
}

// TestPerfilAntigoRecarrega: um perfil sem run/eval aparece como Claude, com o
// modelo da análise de antes, e salva sem acrescentar nada.
func TestPerfilAntigoRecarrega(t *testing.T) {
	f, _ := newExe(t)
	dir := t.TempDir()
	if err := f.alice.Home.SaveProfile(home.Profile{Workdir: dir, Command: "/opt/claude", EvalModel: "same", TimeoutMinutes: 9}); err != nil {
		t.Fatal(err)
	}
	page := f.get("/perfil").Body
	if !strings.Contains(page, `value="`+inbox.PerModelos[2]+`"`) || !strings.Contains(page, `value="9"`) || !strings.Contains(page, `value="`+dir+`"`) ||
		!strings.Contains(page, `<option value="claude" selected>`) {
		t.Fatalf("página:\n%s", page)
	}
	if st, _, body := f.postJ("/api/perfil", formPerfil(map[string]any{"agente": "atlas", "workdir": dir, "timeout": "9", "eval_modelo": inbox.PerModelos[2]})); st != 200 {
		t.Fatalf("salvar = %d %s", st, body)
	}
	prof := perfilNoDisco(t, f.alice.Home)
	if prof.Run != nil || prof.Eval != nil || prof.EvalModel != "same" || prof.Command != "/opt/claude" || prof.TimeoutMinutes != 9 || prof.Workdir != dir {
		t.Fatalf("perfil = %+v", prof)
	}
}

// TestPerfilWorkspace: o workspace é um campo de texto, conferido no servidor,
// mas um valor antigo que a pessoa não mexeu não trava o resto.
func TestPerfilWorkspace(t *testing.T) {
	f, _ := newExe(t)
	arq := filepath.Join(t.TempDir(), "f")
	os.WriteFile(arq, nil, 0o600)
	for _, ws := range []string{filepath.Join(t.TempDir(), "nope"), arq} {
		if st, m, _ := f.postJ("/api/perfil", formPerfil(map[string]any{"workdir": ws})); st != 422 || erroDe(m, "workdir") != inbox.PerErroWorkdir {
			t.Errorf("workspace %q = %d %v", ws, st, m)
		}
	}
	if err := f.alice.Home.SaveProfile(home.Profile{Workdir: "/sumiu/do/disco"}); err != nil {
		t.Fatal(err)
	}
	if st, _, body := f.postJ("/api/perfil", formPerfil(map[string]any{"workdir": "/sumiu/do/disco", "agente": "a2"})); st != 200 {
		t.Errorf("um workspace que a pessoa não mexeu travou o perfil: %d %s", st, body)
	}
	dir := t.TempDir()
	if st, _, _ := f.postJ("/api/perfil", formPerfil(map[string]any{"workdir": " " + dir + " "})); st != 200 || perfilNoDisco(t, f.alice.Home).Workdir != dir {
		t.Errorf("workspace válido: %q", perfilNoDisco(t, f.alice.Home).Workdir)
	}
	if st, _, _ := f.postJ("/api/perfil", formPerfil(map[string]any{"workdir": ""})); st != 200 || perfilNoDisco(t, f.alice.Home).Workdir != "" {
		t.Errorf("workspace vazio: %q", perfilNoDisco(t, f.alice.Home).Workdir)
	}
}

// TestPerfilInterruptores: som, avisos do sistema e início no logon são
// gravados na hora, sem esperar o "Salvar".
func TestPerfilInterruptores(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()) // o início no logon grava aqui, nunca na pasta de verdade
	f, _ := newExe(t)
	if err := f.alice.Home.SaveProfile(home.Profile{Command: "/opt/claude", WebPort: 31000}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		nome   string
		ligado bool
		campo  func(home.Profile) bool
	}{
		{"som", false, func(p home.Profile) bool { return p.SoundOff }},
		{"desktop", false, func(p home.Profile) bool { return p.DesktopOff }},
	} {
		if st, m, _ := f.postJ("/api/perfil/interruptor", map[string]any{"nome": c.nome, "ligado": c.ligado}); st != 200 || m["ok"] != true {
			t.Fatalf("%s = %d %v", c.nome, st, m)
		}
		if p := perfilNoDisco(t, f.alice.Home); !c.campo(p) || p.Command != "/opt/claude" || p.WebPort != 31000 {
			t.Errorf("%s desligado: %+v", c.nome, p)
		}
	}
	page := f.get("/perfil").Body
	if strings.Count(page, `aria-pressed="true"`) != 0 || !strings.Contains(page, `data-corpo='{"nome":"som","ligado":true}'`) {
		t.Errorf("os interruptores depois de desligar:\n%s", page)
	}
	if st, _, _ := f.postJ("/api/perfil/interruptor", map[string]any{"nome": "som", "ligado": true}); st != 200 || perfilNoDisco(t, f.alice.Home).SoundOff {
		t.Error("religar o som")
	}
	if st, m, _ := f.postJ("/api/perfil/interruptor", map[string]any{"nome": "outro", "ligado": true}); st != 400 || m["erro"] != msgSemInterr {
		t.Errorf("interruptor desconhecido = %d %v", st, m)
	}
	if runtime.GOOS != "linux" {
		return
	}
	entrada := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "autostart", "asterism.desktop")
	if st, m, _ := f.postJ("/api/perfil/interruptor", map[string]any{"nome": "logon", "ligado": true}); st != 200 {
		t.Fatalf("logon = %d %v", st, m)
	}
	b, err := os.ReadFile(entrada)
	if err != nil || !strings.Contains(string(b), "app --hidden") || !strings.Contains(string(b), f.alice.Home.Dir) {
		t.Fatalf("entrada de logon: %v\n%s", err, b)
	}
	if r := f.get("/perfil"); !strings.Contains(r.Body, `data-corpo='{"nome":"logon","ligado":false}'`) {
		t.Errorf("o logon ligado não aparece na página:\n%s", r.Body)
	}
	if st, _, _ := f.postJ("/api/perfil/interruptor", map[string]any{"nome": "logon", "ligado": false}); st != 200 {
		t.Fatal("desligar o logon")
	}
	if _, err := os.Stat(entrada); !os.IsNotExist(err) {
		t.Errorf("a entrada de logon continua: %v", err)
	}
}

// TestTelasNaoVazam: nenhuma página nem resposta da etapa leva o token, a chave
// privada ou o log; o `<title>` é sempre asterism.
func TestTelasNaoVazam(t *testing.T) {
	f, _ := newExe(t)
	id, err := f.alice.Home.LoadIdentity()
	if err != nil {
		t.Fatal(err)
	}
	g := f.comoBob()
	for _, p := range []string{"/agentes", "/perfil", "/cadastro", "/nome", "/agentes?q=bob", "/static/app.js"} {
		for nome, s := range map[string]*fixture{"alice": f, "bob": g} {
			r := s.get(p)
			if strings.Contains(r.Body, id.Token) || strings.Contains(r.Body, id.SecretKey) || strings.Contains(r.Body, id.PublicKey+"x") {
				t.Errorf("%s %s levou token ou chave privada", nome, p)
			}
			if r.Status == 200 && strings.HasSuffix(p, "agentes") {
				if !strings.Contains(r.Body, "<title>asterism</title>") {
					t.Errorf("%s %s: título", nome, p)
				}
				todoCampoComAutocompleteOff(t, r.Body)
			}
		}
	}
	for _, rota := range []string{"/api/perfil", "/api/perfil/testar", "/api/perfil/conferir", "/api/perfil/interruptor", "/api/nome", "/api/cadastro/confirmar"} {
		r := f.postar(rota, `{}`, nil)
		if strings.Contains(r.Body, id.Token) || strings.Contains(r.Body, id.SecretKey) {
			t.Errorf("%s levou token ou chave", rota)
		}
	}
	// o Testar mostra o comando, nunca o token nem a chave
	_, _, teste := f.postJ("/api/perfil/testar", formPerfil(nil))
	if strings.Contains(teste, id.Token) || strings.Contains(teste, id.SecretKey) {
		t.Error("o Testar levou token ou chave")
	}
	_ = domain.Manual
}

// TestSondarNaoSeguraAPagina: uma sondagem que demora não pendura GET /cadastro.
func TestSondarNaoSeguraAPagina(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() { // aceita e não responde
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close()
		}
	}()
	f := newSemCadastro(t, home.Home{Dir: filepath.Join(t.TempDir(), "a")}, &syncBuf{})
	host, port, _ := net.SplitHostPort(ln.Addr().String())
	feito := make(chan struct{})
	go func() {
		defer close(feito)
		f.postJ("/api/cadastro/sondar", map[string]any{"servidor": host, "porta": port})
	}()
	time.Sleep(200 * time.Millisecond) // a sondagem já está na rede
	pagina := make(chan int, 1)
	go func() { pagina <- f.get("/cadastro").Status }()
	select {
	case st := <-pagina:
		if st != 200 {
			t.Errorf("/cadastro = %d", st)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("/cadastro ficou pendurado esperando a sondagem")
	}
	ln.Close()
	<-feito
}

// TestEncerrarFechaACadastro: depois que o encerramento começa, um cadastro novo
// não entra e o motor não é iniciado.
func TestEncerrarFechaACadastro(t *testing.T) {
	f := newSemCadastro(t, home.Home{Dir: filepath.Join(t.TempDir(), "a")}, &syncBuf{})
	if !f.w.entrar() {
		t.Fatal("entrar antes do encerramento")
	}
	feito := make(chan struct{})
	go func() { f.w.encerrar(); close(feito) }()
	select {
	case <-feito:
		t.Fatal("encerrar não esperou o cadastro em andamento")
	case <-time.After(100 * time.Millisecond):
	}
	f.w.regs.Done()
	<-feito
	if f.w.entrar() {
		t.Error("entrou depois do encerramento")
	}
}
