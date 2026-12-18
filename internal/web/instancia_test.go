package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"asterism/internal/client/clienttest"
	"asterism/internal/desktop"
	"asterism/internal/home"
)

// post sends a JSON body to path as the open client would (no cookie).
func (f *fixture) post(path, body string, edit func(*http.Request)) resp {
	f.t.Helper()
	return f.do("POST", path, func(r *http.Request) {
		r.Body = io.NopCloser(strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if edit != nil {
			edit(r)
		}
	})
}

// nonce asks for a challenge.
func (f *fixture) nonce() string {
	f.t.Helper()
	var out struct{ Nonce string }
	r := f.post("/api/launch/nonce", "{}", nil)
	if r.Status != 200 || json.Unmarshal([]byte(r.Body), &out) != nil || out.Nonce == "" {
		f.t.Fatalf("nonce = %d %s", r.Status, r.Body)
	}
	return out.Nonce
}

// launchBody is the body of a valid request for next with the given nonces.
func (f *fixture) launchBody(next, nonce, cnonce string) string {
	b, _ := json.Marshal(launchReq{Nonce: nonce, CNonce: cnonce, Next: next, MAC: launchMAC(f.w.secret, labelReq, nonce, cnonce, next)})
	return string(b)
}

// launch does the two steps with a fresh nonce; edit changes the second request.
func (f *fixture) launch(next string, edit func(*http.Request)) (r resp, cnonce string) {
	f.t.Helper()
	cnonce = "cliente-" + next
	return f.post("/api/launch", f.launchBody(next, f.nonce(), cnonce), edit), cnonce
}

func linkOf(t *testing.T, r resp, secret, cnonce string) string {
	t.Helper()
	var out launchResp
	if r.Status != 200 || json.Unmarshal([]byte(r.Body), &out) != nil || out.URL == "" {
		t.Fatalf("launch = %d %s", r.Status, r.Body)
	}
	if out.MAC != launchMAC(secret, labelResp, cnonce, out.URL) {
		t.Errorf("mac da resposta não confere")
	}
	return out.URL
}

func TestLaunch(t *testing.T) {
	f := newFixture(t)

	// sem prova nenhuma, prova errada ou de outro segredo: 401
	for name, body := range map[string]string{
		"sem corpo":            "",
		"vazio":                "{}",
		"sem mac":              `{"nonce":"` + f.nonce() + `","cnonce":"c"}`,
		"mac errado":           `{"nonce":"` + f.nonce() + `","cnonce":"c","mac":"x"}`,
		"nonce que não existe": f.launchBody("/", "inventado", "c"),
		"outro segredo": func() string {
			n := f.nonce()
			b, _ := json.Marshal(launchReq{Nonce: n, CNonce: "c", MAC: launchMAC("outro", labelReq, n, "c", "")})
			return string(b)
		}(),
		"sem cnonce":         func() string { n := f.nonce(); return f.launchBody("/", n, "") }(),
		"o segredo em claro": `{"nonce":"` + f.nonce() + `","cnonce":"c","mac":"` + f.w.secret + `"}`,
	} {
		if r := f.post("/api/launch", body, nil); r.Status != 401 || strings.Contains(r.Body, f.w.secret) {
			t.Errorf("%s = %d", name, r.Status)
		}
	}
	// Bearer não é mais prova nenhuma
	if r := f.post("/api/launch", "", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+f.w.secret) }); r.Status != 401 {
		t.Errorf("Bearer = %d", r.Status)
	}
	// a prova adulterada (next trocado depois de assinado) não vale
	n := f.nonce()
	if r := f.post("/api/launch", strings.Replace(f.launchBody("/", n, "c"), `"next":"/"`, `"next":"/t/`+f.clean+`"`, 1), nil); r.Status != 401 {
		t.Errorf("next adulterado = %d", r.Status)
	}
	// Origin, mesmo o da própria origem, e Host errado: 403 mesmo com a prova certa
	for _, origin := range []string{f.base, "http://127.0.0.1:1", "null"} {
		if r, _ := f.launch("/", func(r *http.Request) { r.Header.Set("Origin", origin) }); r.Status != 403 {
			t.Errorf("Origin %q = %d", origin, r.Status)
		}
	}
	for _, host := range []string{"localhost:" + strconv.Itoa(f.port), "evil.invalid", "127.0.0.1:1"} {
		if r, _ := f.launch("/", func(r *http.Request) { r.Host = host }); r.Status != 403 {
			t.Errorf("Host %q = %d", host, r.Status)
		}
		if r := f.post("/api/launch/nonce", "{}", func(r *http.Request) { r.Host = host }); r.Status != 403 {
			t.Errorf("nonce, Host %q = %d", host, r.Status)
		}
	}
	if r := f.post("/api/launch/nonce", "{}", func(r *http.Request) { r.Header.Set("Origin", f.base) }); r.Status != 403 {
		t.Errorf("nonce com Origin = %d", r.Status)
	}
	if r, _ := f.launch("/", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }); r.Status != 403 {
		t.Errorf("cross-site = %d", r.Status)
	}
	// só POST
	for _, path := range []string{"/api/launch", "/api/launch/nonce"} {
		if r := f.get(path); r.Status != 405 || r.Header.Get("Allow") != "POST" {
			t.Errorf("GET %s = %d %q", path, r.Status, r.Header.Get("Allow"))
		}
	}
	// next inválido (assinado, mas não é uma página nossa)
	for _, next := range []string{"//evil.invalid", "https://evil.invalid", "/t/ABC", "x"} {
		if r, _ := f.launch(next, nil); r.Status != 400 {
			t.Errorf("next %q = %d", next, r.Status)
		}
	}
	if r := f.post("/api/launch", "{", nil); r.Status != 400 {
		t.Errorf("corpo inválido = %d", r.Status)
	}
	// os cabeçalhos de segurança valem nas respostas do launch
	if r := f.post("/api/launch", "", nil); r.Header.Get("Content-Security-Policy") != wantCSP || r.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("cabeçalhos do 401: %v", r.Header)
	}

	// o que funciona: sem cookie, resposta provada, URL de uso único, com e sem next
	r, cn := f.launch("/", nil)
	link := linkOf(t, r, f.w.secret, cn)
	if !strings.HasPrefix(link, f.base+"/auth?t=") {
		t.Fatalf("url = %q", link)
	}
	if r := f.get(strings.TrimPrefix(link, f.base)); r.Status != 303 || r.Header.Get("Location") != "/" {
		t.Errorf("usar a URL = %d %q", r.Status, r.Header.Get("Location"))
	}
	if r := f.get(strings.TrimPrefix(link, f.base)); r.Status != 403 {
		t.Errorf("a URL funcionou duas vezes: %d", r.Status)
	}
	if r := f.get("/"); r.Status != 200 {
		t.Errorf("com a sessão, / = %d", r.Status)
	}
	r, cn = f.launch("/t/"+f.clean, nil)
	link = linkOf(t, r, f.w.secret, cn)
	if r := f.get(strings.TrimPrefix(link, f.base)); r.Status != 303 || r.Header.Get("Location") != "/t/"+f.clean {
		t.Errorf("com next = %d %q", r.Status, r.Header.Get("Location"))
	}
	// o token do launch vale 60 s, como o do app
	r, cn = f.launch("/", nil)
	link = linkOf(t, r, f.w.secret, cn)
	f.setNow(time.Now().Add(61 * time.Second))
	if r := f.get(strings.TrimPrefix(link, f.base)); r.Status != 403 {
		t.Errorf("link expirado = %d", r.Status)
	}
}

// TestLaunchReplay: o que um observador captura não serve para nada.
func TestLaunchReplay(t *testing.T) {
	f := newFixture(t)
	n := f.nonce()
	body := f.launchBody("/", n, "c1")
	if r := f.post("/api/launch", body, nil); r.Status != 200 {
		t.Fatalf("primeira = %d", r.Status)
	}
	if r := f.post("/api/launch", body, nil); r.Status != 401 {
		t.Errorf("replay = %d", r.Status)
	}
	// o desafio some mesmo quando a prova está errada: não dá para tentar de novo
	n = f.nonce()
	if r := f.post("/api/launch", strings.Replace(f.launchBody("/", n, "c"), `"mac":"`, `"mac":"x`, 1), nil); r.Status != 401 {
		t.Fatalf("prova errada = %d", r.Status)
	}
	if r := f.post("/api/launch", f.launchBody("/", n, "c"), nil); r.Status != 401 {
		t.Errorf("o desafio sobreviveu à prova errada: %d", r.Status)
	}
	// o desafio vale 10 s
	n = f.nonce()
	f.setNow(time.Now().Add(11 * time.Second))
	if r := f.post("/api/launch", f.launchBody("/", n, "c"), nil); r.Status != 401 {
		t.Errorf("desafio vencido = %d", r.Status)
	}
	// e há um teto de desafios abertos
	f.setNow(time.Now())
	for i := 0; i < maxNonces; i++ {
		f.nonce()
	}
	if r := f.post("/api/launch/nonce", "{}", nil); r.Status != 429 {
		t.Errorf("desafio %d = %d", maxNonces+1, r.Status)
	}
}

func TestInstanciaArquivo(t *testing.T) {
	h := home.Home{Dir: t.TempDir()}
	if _, ok := readInstance(h); ok {
		t.Error("web.json inexistente lido")
	}
	if err := writeInstance(h, instance{PID: 7, Port: 27471, Launch: "seg"}); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(instancePath(h)); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("modo: %v %v", st, err)
	}
	raw, _ := os.ReadFile(instancePath(h))
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil || len(m) != 3 || m["pid"] != 7.0 || m["port"] != 27471.0 || m["launch"] != "seg" {
		t.Errorf("web.json = %s", raw)
	}
	if in, ok := readInstance(h); !ok || in != (instance{7, 27471, "seg"}) {
		t.Errorf("leitura = %+v %v", in, ok)
	}
	for _, bad := range []string{"", "{", `{"pid":1,"port":0,"launch":"x"}`, `{"pid":1,"port":70000,"launch":"x"}`, `{"pid":1,"port":9}`} {
		os.WriteFile(instancePath(h), []byte(bad), 0o600)
		if _, ok := readInstance(h); ok {
			t.Errorf("web.json %q aceito", bad)
		}
	}
	removeInstance(h)
	if _, err := os.Stat(instancePath(h)); !os.IsNotExist(err) {
		t.Errorf("removeInstance: %v", err)
	}
}

// openFixture trades the browser for a channel and the starter for the given function.
func openFixture(t *testing.T, starter func(home.Home) (<-chan error, error)) (opened chan string, started *int) {
	t.Helper()
	opened = make(chan string, 4)
	started = new(int)
	oldB, oldS, oldE, oldI := abrirNavegador, iniciarApp, esperaApp, intervalo
	abrirNavegador = func(u string) error { opened <- u; return nil }
	iniciarApp = func(h home.Home) (<-chan error, error) {
		*started++
		if starter == nil {
			t.Error("o app não devia ser iniciado")
			return nil, errors.New("não esperado")
		}
		return starter(h)
	}
	esperaApp, intervalo = 2*time.Second, 10*time.Millisecond
	t.Cleanup(func() { abrirNavegador, iniciarApp, esperaApp, intervalo = oldB, oldS, oldE, oldI })
	return opened, started
}

func TestOpen(t *testing.T) {
	f := newFixture(t)
	h := f.alice.Home
	opened, _ := openFixture(t, nil)
	if err := writeInstance(h, instance{PID: os.Getpid(), Port: f.port, Launch: f.w.secret}); err != nil {
		t.Fatal(err)
	}

	if err := Open(f.ctx, h, "", io.Discard); err != nil {
		t.Fatal(err)
	}
	link := <-opened
	if !strings.HasPrefix(link, f.base+"/auth?t=") {
		t.Fatalf("link = %q", link)
	}
	if r := f.get(strings.TrimPrefix(link, f.base)); r.Status != 303 || r.Header.Get("Location") != "/" {
		t.Errorf("link = %d %q", r.Status, r.Header.Get("Location"))
	}
	// --thread
	if err := Open(f.ctx, h, f.clean, io.Discard); err != nil {
		t.Fatal(err)
	}
	if r := f.get(strings.TrimPrefix(<-opened, f.base)); r.Status != 303 || r.Header.Get("Location") != "/t/"+f.clean {
		t.Errorf("--thread = %d %q", r.Status, r.Header.Get("Location"))
	}
	if r := f.get("/t/" + f.clean); r.Status != 200 {
		t.Errorf("thread = %d", r.Status)
	}
	// id que não é de thread: erro sem abrir nada
	for _, id := range []string{"../x", "ABC", "a b", strings.Repeat("a", 81), "x?y=1"} {
		if err := Open(f.ctx, h, id, io.Discard); err == nil {
			t.Errorf("thread %q aceita", id)
		}
	}
	// o navegador que falha: o link vai ao stderr e o erro volta
	abrirNavegador = func(string) error { return errors.New("sem navegador") }
	var stderr bytes.Buffer
	if err := Open(f.ctx, h, "", &stderr); err == nil || !strings.Contains(stderr.String(), "/auth?t=") {
		t.Errorf("navegador que falha: %v %q", err, stderr.String())
	}
	if len(opened) != 0 {
		t.Errorf("abriu o que não devia: %d", len(opened))
	}
}

// impostor is a process on the port that records everything it receives.
type impostor struct {
	srv  *httptest.Server
	port int
	mu   sync.Mutex
	got  []string // method, path, headers and body of each request
	n    int
}

func newImpostor(t *testing.T, handler func(w http.ResponseWriter, r *http.Request)) *impostor {
	t.Helper()
	im := &impostor{}
	im.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		im.mu.Lock()
		im.n++
		im.got = append(im.got, r.Method+" "+r.URL.Path+" "+fmt.Sprint(r.Header)+" "+string(b))
		im.mu.Unlock()
		r.Body = io.NopCloser(bytes.NewReader(b))
		handler(w, r)
	}))
	t.Cleanup(im.srv.Close)
	_, port, _ := net.SplitHostPort(im.srv.Listener.Addr().String())
	im.port, _ = strconv.Atoi(port)
	return im
}

func (im *impostor) seen() (n int, all string) {
	im.mu.Lock()
	defer im.mu.Unlock()
	return im.n, strings.Join(im.got, "\n")
}

func TestOpenIdentidade(t *testing.T) {
	f := newFixture(t)
	h := f.alice.Home
	opened, _ := openFixture(t, nil)
	check := func(name string) {
		t.Helper()
		err := Open(f.ctx, h, "", io.Discard)
		if err == nil || !strings.Contains(err.Error(), "outro processo está na porta") {
			t.Errorf("%s: %v", name, err)
		}
		if len(opened) != 0 {
			t.Errorf("%s: abriu o navegador", name)
		}
	}
	// o servidor é o do asterism, mas o segredo do web.json não confere
	writeInstance(h, instance{PID: 1, Port: f.port, Launch: "outro-segredo"})
	check("segredo errado")

	// outros processos na porta: respondem o que quiserem, e nenhum é seguido.
	// Todos conhecem o web.json (um velho, depois de um crash), menos o segredo
	// que ele diz, que nunca chega a eles.
	secret := f.w.secret
	nonce := func(w http.ResponseWriter) { io.WriteString(w, `{"nonce":"n0nce"}`) }
	for name, handler := range map[string]http.HandlerFunc{
		"404":          func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) },
		"200 sem json": func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "olá") },
		"url certa, mac inventado": func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/nonce") {
				nonce(w)
				return
			}
			io.WriteString(w, `{"url":"http://`+r.Host+`/auth?t=x","mac":"AAAA"}`)
		},
		"url certa, sem mac": func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/nonce") {
				nonce(w)
				return
			}
			io.WriteString(w, `{"url":"http://`+r.Host+`/auth?t=x"}`)
		},
		"url de fora": func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/nonce") {
				nonce(w)
				return
			}
			io.WriteString(w, `{"url":"http://evil.invalid/auth?t=x","mac":"AAAA"}`)
		},
		"esquema file": func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"url":"file:///etc/passwd"}`) },
		"redireciona":  func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "http://evil.invalid/", 302) },
		"repete o que recebe": func(w http.ResponseWriter, r *http.Request) { // um espelho
			if strings.HasSuffix(r.URL.Path, "/nonce") {
				nonce(w)
				return
			}
			var req launchReq
			json.NewDecoder(r.Body).Decode(&req)
			io.WriteString(w, `{"url":"http://`+r.Host+`/auth?t=x","mac":"`+req.MAC+`"}`)
		},
	} {
		im := newImpostor(t, handler)
		writeInstance(h, instance{PID: 1, Port: im.port, Launch: secret})
		check(name)
		if _, all := im.seen(); strings.Contains(all, secret) {
			t.Errorf("%s: o segredo chegou ao impostor", name)
		}
	}

	// o que o impostor guardou não serve contra o servidor de verdade
	im := newImpostor(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/nonce") {
			nonce(w)
			return
		}
		http.NotFound(w, r)
	})
	writeInstance(h, instance{PID: 1, Port: im.port, Launch: secret})
	check("impostor que guarda a prova")
	_, all := im.seen()
	i := strings.Index(all, "POST /api/launch ")
	if i < 0 {
		t.Fatalf("o impostor não recebeu a prova: %s", all)
	}
	captured := all[i:]
	captured = captured[strings.Index(captured, "{"):]
	if r := f.post("/api/launch", captured, nil); r.Status != 401 {
		t.Errorf("a prova capturada valeu no servidor de verdade: %d %s", r.Status, r.Body)
	}

	// um servidor que nunca responde também não é o nosso (e não trava o open)
	release := make(chan struct{})
	slow := newImpostor(t, func(w http.ResponseWriter, r *http.Request) { <-release })
	defer close(release) // before the Close of the cleanup, or it waits for the handler
	old := launchClient.Timeout
	launchClient.Timeout = 200 * time.Millisecond
	defer func() { launchClient.Timeout = old }()
	writeInstance(h, instance{PID: 1, Port: slow.port, Launch: secret})
	check("sem resposta")
}

// TestOpenUsuario: um servidor que não é do mesmo usuário (ou que não se
// consegue identificar) não recebe nem a primeira requisição.
func TestOpenUsuario(t *testing.T) {
	f := newFixture(t)
	h := f.alice.Home
	opened, _ := openFixture(t, nil)
	oldP, oldS := clientPeerUser, clientSelfUser
	t.Cleanup(func() { clientPeerUser, clientSelfUser = oldP, oldS })
	im := newImpostor(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"nonce":"n"}`) })
	writeInstance(h, instance{PID: 1, Port: im.port, Launch: "s"})

	var local, remote netip.AddrPort
	clientSelfUser = func() (string, error) { return "1000", nil }
	for name, peer := range map[string]func(l, r netip.AddrPort) (string, error){
		"outro uid":     func(l, r netip.AddrPort) (string, error) { local, remote = l, r; return "1001", nil },
		"erro no /proc": func(l, r netip.AddrPort) (string, error) { return "", errors.New("sem /proc") },
	} {
		clientPeerUser = peer
		if err := Open(f.ctx, h, "", io.Discard); err == nil || !strings.Contains(err.Error(), "outro processo está na porta") {
			t.Errorf("%s: %v", name, err)
		}
		if n, _ := im.seen(); n != 0 {
			t.Errorf("%s: o servidor recebeu %d requisições", name, n)
		}
	}
	// as pontas chegam como este lado as vê: local é o cliente, remoto a porta do servidor
	if remote.Port() != uint16(im.port) || local.Port() == 0 || local.Port() == uint16(im.port) {
		t.Errorf("lookup(local=%v, remote=%v)", local, remote)
	}
	// o mesmo uid passa à primeira requisição
	clientPeerUser = func(l, r netip.AddrPort) (string, error) { return "1000", nil }
	Open(f.ctx, h, "", io.Discard)
	if n, _ := im.seen(); n == 0 {
		t.Error("mesmo uid: o servidor não recebeu nada")
	}
	if len(opened) != 0 {
		t.Error("abriu o navegador")
	}
}

func TestOpenAppFechado(t *testing.T) {
	f := newFixture(t)
	h := f.alice.Home
	never := make(chan error)

	// sem web.json: inicia o app e abre quando ele responde
	opened, started := openFixture(t, func(h home.Home) (<-chan error, error) {
		go func() { // o app demora um pouco para escutar
			time.Sleep(100 * time.Millisecond)
			writeInstance(h, instance{PID: 1, Port: f.port, Launch: f.w.secret})
		}()
		return never, nil
	})
	if err := Open(f.ctx, h, f.clean, io.Discard); err != nil {
		t.Fatal(err)
	}
	if *started != 1 {
		t.Errorf("iniciou %d vezes", *started)
	}
	if r := f.get(strings.TrimPrefix(<-opened, f.base)); r.Status != 303 || r.Header.Get("Location") != "/t/"+f.clean {
		t.Errorf("depois de iniciar = %d %q", r.Status, r.Header.Get("Location"))
	}

	// web.json de um app que morreu (nada na porta): também inicia
	stale := freePort(t)
	writeInstance(h, instance{PID: 1, Port: stale, Launch: "velho"})
	opened, started = openFixture(t, func(h home.Home) (<-chan error, error) {
		writeInstance(h, instance{PID: 1, Port: f.port, Launch: f.w.secret})
		return never, nil
	})
	if err := Open(f.ctx, h, "", io.Discard); err != nil || *started != 1 || len(opened) != 1 {
		t.Errorf("web.json velho: %v, iniciou %d, abriu %d", err, *started, len(opened))
	}

	// o iniciador falha, o app sai com erro, ou não responde a tempo
	removeInstance(h)
	openFixture(t, func(home.Home) (<-chan error, error) { return nil, errors.New("sem executável") })
	if err := Open(f.ctx, h, "", io.Discard); err == nil || !strings.Contains(err.Error(), "sem executável") {
		t.Errorf("iniciador que falha: %v", err)
	}
	exited := make(chan error, 1)
	exited <- errors.New("exit status 1")
	openFixture(t, func(home.Home) (<-chan error, error) { return exited, nil })
	if err := Open(f.ctx, h, "", io.Discard); err == nil || !strings.Contains(err.Error(), "terminou antes") {
		t.Errorf("app que sai com erro: %v", err)
	}
	openFixture(t, func(home.Home) (<-chan error, error) { return never, nil })
	esperaApp = 150 * time.Millisecond
	if err := Open(f.ctx, h, "", io.Discard); err == nil || !strings.Contains(err.Error(), "a tempo") {
		t.Errorf("app que não responde: %v", err)
	}
	// sai 0 (outra instância ganhou o lock) e a instância aparece: abre
	ok := make(chan error, 1)
	ok <- nil
	opened, _ = openFixture(t, func(h home.Home) (<-chan error, error) {
		go func() {
			time.Sleep(100 * time.Millisecond)
			writeInstance(h, instance{PID: 1, Port: f.port, Launch: f.w.secret})
		}()
		return ok, nil
	})
	if err := Open(f.ctx, h, "", io.Discard); err != nil || len(opened) != 1 {
		t.Errorf("saída 0: %v, abriu %d", err, len(opened))
	}
}

// TestRunBandeja: o menu e o clique da bandeja abrem o navegador, "Sair" encerra,
// e --hidden não abre nada ao subir.
func TestRunBandeja(t *testing.T) {
	addr, fp := clienttest.Start(t)
	alice := register(t, addr, fp, "alice")
	opened := make(chan string, 4)
	clicks := make(chan func(), 1)
	quit := make(chan func(), 1)
	oldB, oldT := abrirNavegador, bandeja
	abrirNavegador = func(u string) error { opened <- u; return nil }
	bandeja = func(ctx context.Context, onOpen, onQuit func()) error {
		clicks <- onOpen
		quit <- onQuit
		<-ctx.Done()
		return nil
	}
	t.Cleanup(func() { abrirNavegador, bandeja = oldB, oldT })

	port := freePort(t)
	done := make(chan error, 1)
	go func() { done <- Run(context.Background(), alice.Home, "v", port, true, io.Discard) }()
	onOpen := <-clicks
	select {
	case u := <-opened:
		t.Fatalf("--hidden abriu %q", u)
	case <-time.After(200 * time.Millisecond):
	}
	onOpen()
	base := "http://127.0.0.1:" + strconv.Itoa(port)
	select {
	case u := <-opened:
		if !strings.HasPrefix(u, base+"/auth?t=") {
			t.Errorf("Abrir = %q", u)
		}
		if res, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Get(u); err != nil || res.StatusCode != 303 {
			t.Errorf("link da bandeja: %v %v", res, err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Abrir não abriu o navegador")
	}
	if _, ok := readInstance(alice.Home); !ok {
		t.Error("sem web.json")
	}
	(<-quit)() // Sair
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Run = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Sair não encerrou o Run")
	}
	if _, ok := readInstance(alice.Home); ok {
		t.Error("web.json ficou")
	}
}

// TestOnListen: nada é servido antes de o web.json estar gravado, e um erro ao
// gravar desfaz o Listen.
func TestOnListen(t *testing.T) {
	f := newFixture(t)
	port := freePort(t)
	w := New(f.alice, f.alice.Home, "t", nil)
	w.port = port
	listening, proceed := make(chan struct{}), make(chan struct{})
	w.onListen = func() error { close(listening); <-proceed; return nil }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan error, 1)
	go func() { _, err := w.Start(ctx); started <- err }()
	<-listening
	url := "http://127.0.0.1:" + strconv.Itoa(port) + "/api/launch/nonce"
	if res, err := (&http.Client{Timeout: 300 * time.Millisecond}).Post(url, "application/json", strings.NewReader("{}")); err == nil {
		res.Body.Close()
		t.Fatalf("serviu antes do onListen terminar: %d", res.StatusCode)
	}
	close(proceed)
	if err := <-started; err != nil {
		t.Fatal(err)
	}
	res, err := http.Post(url, "application/json", strings.NewReader("{}"))
	if err != nil || res.StatusCode != 200 {
		t.Fatalf("depois do onListen: %v %v", res, err)
	}
	res.Body.Close()

	w2 := New(f.alice, f.alice.Home, "t", nil)
	w2.port = freePort(t)
	w2.onListen = func() error { return errors.New("disco cheio") }
	if _, err := w2.Start(ctx); err == nil || !strings.Contains(err.Error(), "disco cheio") {
		t.Errorf("onListen que falha: %v", err)
	}
	if ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(w2.port))); err != nil {
		t.Errorf("a porta ficou presa: %v", err)
	} else {
		ln.Close()
	}
}

// TestSairDepoisOpen: "Sair" seguido de `open`. A instância que sai apaga o
// web.json antes de soltar o web.lock; o app que o `open` inicia espera o lock
// em vez de achar que há outra instância e sair.
func TestSairDepoisOpen(t *testing.T) {
	addr, fp := clienttest.Start(t)
	alice := register(t, addr, fp, "alice")
	h := alice.Home
	quit := make(chan func(), 1)
	oldT := bandeja
	bandeja = func(ctx context.Context, _, onQuit func()) error { quit <- onQuit; <-ctx.Done(); return nil }
	t.Cleanup(func() { bandeja = oldT })

	// Sair: o web.json some e o lock é solto
	done := make(chan error, 1)
	go func() { done <- Run(context.Background(), h, "v", freePort(t), true, io.Discard) }()
	onQuit := <-quit
	for i := 0; ; i++ {
		if _, ok := readInstance(h); ok {
			break
		}
		if i > 500 {
			t.Fatal("sem web.json")
		}
		time.Sleep(10 * time.Millisecond)
	}
	onQuit()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, ok := readInstance(h); ok {
		t.Error("web.json ficou")
	}

	// os DOIS locks ainda são de quem está saindo (já sem web.json) quando o open inicia
	// o app: o app.lock só solta depois que o poller parou, e o open não pode tomar isso
	// por "o app está aberto"
	rel, err := h.LockName("web.lock")
	if err != nil {
		t.Fatal(err)
	}
	relApp, err := h.Lock()
	if err != nil {
		t.Fatal(err)
	}
	port2 := freePort(t)
	ctx, cancel := context.WithCancel(context.Background())
	run2 := make(chan error, 1)
	opened, _ := openFixture(t, func(h home.Home) (<-chan error, error) {
		go func() { run2 <- Run(ctx, h, "v", port2, true, io.Discard) }()   // o que `asterism app --hidden` faz
		go func() { time.Sleep(300 * time.Millisecond); relApp(); rel() }() // na ordem do Run
		return make(chan error), nil
	})
	esperaApp = 5 * time.Second
	if err := Open(context.Background(), h, "", io.Discard); err != nil {
		t.Fatal(err)
	}
	if u := <-opened; !strings.HasPrefix(u, "http://127.0.0.1:"+strconv.Itoa(port2)+"/auth?t=") {
		t.Errorf("abriu %q", u)
	}
	cancel()
	if err := <-run2; err != nil {
		t.Errorf("Run: %v", err)
	}
}

// Com o app.lock preso e o web.lock livre, quem está aberto é o app: o open recusa.
// Com os dois presos é a interface web saindo (ou entrando): o open segue e espera.
func TestAppLivre(t *testing.T) {
	h := home.Home{Dir: t.TempDir()}
	if err := appLivre(h); err != nil {
		t.Fatalf("tudo livre = %v", err)
	}
	relApp, err := h.Lock()
	if err != nil {
		t.Fatal(err)
	}
	if err := appLivre(h); !errors.Is(err, errAppAberto) {
		t.Errorf("só o app.lock = %v", err)
	}
	relWeb, err := h.LockName("web.lock")
	if err != nil {
		t.Fatal(err)
	}
	if err := appLivre(h); err != nil {
		t.Errorf("os dois locks = %v", err)
	}
	relApp()
	relWeb()
	if err := appLivre(h); err != nil {
		t.Errorf("depois de soltar = %v", err)
	}
}

// With the browser that does not open, the app says so on the desktop (nobody
// sees stderr when it starts from the menu or at logon), without the link.
func TestRunNavegadorNaoAbreNotifica(t *testing.T) {
	addr, fp := clienttest.Start(t)
	alice := register(t, addr, fp, "alice")
	notif := newFakeNotif()
	oldB, oldT, oldN := abrirNavegador, bandeja, novoNotificador
	abrirNavegador = func(string) error { return errors.New("sem navegador") }
	bandeja = func(ctx context.Context, _, _ func()) error { <-ctx.Done(); return nil }
	novoNotificador = func(func(string)) desktop.Notificador { return notif }
	t.Cleanup(func() { abrirNavegador, bandeja, novoNotificador = oldB, oldT, oldN })

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, alice.Home, "v", freePort(t), false, io.Discard) }()
	n, ok := notif.espera(5 * time.Second)
	if !ok || !strings.Contains(n.Corpo, "asterism open") || strings.Contains(n.Corpo, "t=") {
		t.Errorf("notificação = %+v (%v)", n, ok)
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("Run = %v", err)
	}
}
