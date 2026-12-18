// Package web is the local web interface of asterism: a server embedded in
// the binary, only on 127.0.0.1, on a fixed port. Pages are rendered here
// (html/template) and the rules stay in Go; the JS is small and has no logic.
// It shows the list with states and filters, one thread, the safe markdown of
// messages, the stream of events and the notices, and runs the actions of the
// person by POST under /api, behind the guard of acaoValida: of whoever executes
// (accept, run, review, send, refuse, fail, answer myself) and of whoever asks
// (new request, continue a thread, outbox, context, cancel, mode, release).
// It also has the agents grid (/agentes), the profile (/perfil: commands of the
// agents, Testar, logon, notice switches), the name gate (/nome) and, in a home
// with no registration, the registration wizard (/cadastro), which is the only
// thing served until the person registers.
package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"asterism/internal/core"
	"asterism/internal/desktop"
	"asterism/internal/home"
)

// DefaultPort is the port of the interface when neither --port nor web_port
// of profile.json says another. It is outside the ephemeral ranges of Linux
// and Windows and away from the usual ports of development tools.
const DefaultPort = 27471

const (
	tokenTTL = 60 * time.Second

	csp = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'self'; " +
		"font-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"
)

// Server is the web interface of one session.
type Server struct {
	s       *core.Session
	h       home.Home
	version string
	log     *slog.Logger

	now  func() time.Time // time.Now; tests move it to expire tokens
	port int              // the port to listen on (DefaultPort); after Start, the one listened on
	ln   net.Listener     // tests give a listener already open instead of port

	m         *motor // the poller, the stream and the notices
	semPoller bool   // tests: no poller; the events are fed by hand

	// pronto is true when s is set: from then on the pages of a registered person
	// answer. s and m.s are written before it, so whoever reads it true sees them.
	pronto atomic.Bool
	ctx    context.Context // of Start: the poller of a person who registers later runs under it
	cad    cadastro        // the wizard of registration (cadastro.go)
	nomeOk atomic.Bool     // the agent has a person name (the gate of the name is past)

	// The shutdown waits for a registration under way (regs) to save the
	// identity; after encerrando nothing new starts (entrar, ativar).
	fim        sync.Mutex
	encerrando bool
	regs       sync.WaitGroup

	// peerUser and selfUser are the same-user check (sameuser.go): the user of
	// the process at the other end of a connection and the user of this one.
	// Both nil means a system without the check.
	peerUser func(local, remote netip.AddrPort) (string, error)
	selfUser func() (string, error)

	// set by Start, before any request
	base, hostPort, cookie string
	secret                 string // the launch secret of web.json; it never crosses the wire
	done                   chan struct{}
	onListen               func() error // after Listen, before the first Accept (Run writes web.json)

	mu       sync.Mutex
	nonces   map[string]time.Time // nonces of /api/launch/nonce -> expiry
	tokens   map[string]time.Time // sha256 hex of the token -> expiry
	sessions map[string]struct{}  // sha256 hex of the session cookie
}

// New makes the server of s. It listens only after Start. A nil s is a home
// with no registration: the server serves only the wizard (cadastro.go), and the
// poller and the pages start when the person registers (ativar).
func New(s *core.Session, h home.Home, version string, log *slog.Logger) *Server {
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	w := &Server{
		s: s, h: h, version: version, log: log,
		now: time.Now, port: DefaultPort,
		nonces: map[string]time.Time{}, tokens: map[string]time.Time{}, sessions: map[string]struct{}{},
	}
	w.peerUser, w.selfUser = platformUsers()
	w.m = newMotor(s, h, log)
	w.pronto.Store(s != nil)
	return w
}

// Start listens on 127.0.0.1 at the port of the server, serves until ctx ends
// (Shutdown of 2 s) and returns the base "http://127.0.0.1:PORT". A busy port
// is an error: there is no other port to fall back to.
func (w *Server) Start(ctx context.Context) (base string, err error) {
	ln := w.ln
	if ln == nil {
		if ln, err = net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(w.port))); err != nil {
			return "", fmt.Errorf("não consegui abrir 127.0.0.1:%d (a porta está ocupada?): %w; escolha outra com --port ou com web_port no profile.json", w.port, err)
		}
	}
	if w.secret, err = newSecret(); err != nil {
		ln.Close()
		return "", err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	w.port = port
	w.hostPort = net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	w.base = "http://" + w.hostPort
	w.cookie = "asterism_" + strconv.Itoa(port)
	// Whoever connects from now on is served only after this: `open` must never
	// find a server that is not in web.json yet.
	if w.onListen != nil {
		if err := w.onListen(); err != nil {
			ln.Close()
			return "", err
		}
	}
	w.done = make(chan struct{})
	srv := &http.Server{
		Handler:           w.handler(),
		ReadHeaderTimeout: 10 * time.Second,
		MaxHeaderBytes:    32 << 10,
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			return context.WithValue(ctx, peerKey{}, &peer{conn: c})
		},
		ErrorLog: slog.NewLogLogger(w.log.Handler(), slog.LevelWarn),
	}
	w.ctx = ctx
	if w.s != nil {
		w.m.iniciar(ctx, w.semPoller)
	}
	go func() { _ = srv.Serve(ln) }()
	go func() {
		defer close(w.done)
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
		w.encerrar()
		w.m.esperar()
	}()
	return w.base, nil
}

// bandeja shows the notification-area icon until ctx ends (a variable so
// tests do not touch the desktop). onOpen is "Abrir" and the left click; onQuit
// is "Sair".
var bandeja = desktop.Tray

// novoNotificador and novoSom are the system notification and the chime that Run
// gives to the server; tests replace them (no test fires a real notification).
var (
	novoNotificador = desktop.NovoNotificador
	novoSom         = desktop.NovoSom
)

// MsgSemNavegador is what the person is told, on the desktop, when the app is up
// but the browser did not open.
const MsgSemNavegador = "O app está no ar, mas o navegador não abriu. Rode `asterism open` num terminal."

// Run is `asterism` (also `app` and `web`): it serves the home h until ctx ends, with the
// notification-area icon and the web.json that `asterism open` reads. port is
// the --port flag; with 0 the port comes from web_port of profile.json and then
// from DefaultPort. hidden does not open the browser. stderr gets the messages
// for the person.
//
// With the home already served (web.lock taken), Run is `asterism open`: it
// opens the browser on the running instance, or does nothing when hidden.
func Run(ctx context.Context, h home.Home, version string, port int, hidden bool, stderr io.Writer) error {
	release, running, err := lockWeb(ctx, h)
	if err != nil {
		return err
	}
	if running {
		if hidden {
			return nil // the autostart of an interface that is already there
		}
		return Open(ctx, h, "", stderr)
	}
	defer release()
	// The poller and (later) the execution run here, so the home is the web's
	// alone: with an older app (Fyne) open the same task could run twice.
	relApp, err := h.Lock()
	if errors.Is(err, home.ErrLocked) {
		return errAppAberto
	}
	if err != nil {
		return err
	}
	defer relApp()
	sess, err := core.Open(h)
	if errors.Is(err, home.ErrNotRegistered) {
		// No registration yet: the page is the wizard, and the session is made when it ends.
		sess, err = nil, nil
		fmt.Fprintln(stderr, "sem cadastro nesta pasta: o navegador abre o assistente de cadastro")
	}
	if err != nil {
		return err
	}
	if sess != nil {
		sess.API.Version = version
	}
	if port == 0 {
		prof, err := h.LoadProfile()
		if err != nil {
			return err
		}
		if port = prof.WebPort; port == 0 {
			port = DefaultPort
		}
	}
	if port < 1 || port > 65535 {
		return fmt.Errorf("porta %d inválida (use de 1 a 65535)", port)
	}
	// The log has no query string (it carries the token), no title and no body.
	lf, err := os.OpenFile(filepath.Join(h.Dir, "web.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer lf.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	w := New(sess, h, version, slog.New(slog.NewTextHandler(lf, nil)))
	w.port = port
	w.onListen = func() error {
		return writeInstance(h, instance{PID: os.Getpid(), Port: w.port, Launch: w.secret})
	}
	defer removeInstance(h)
	w.m.som = novoSom()
	if w.m.notif = novoNotificador(w.abrirThread); w.m.notif != nil {
		if c, ok := w.m.notif.(io.Closer); ok {
			defer c.Close()
		}
	}
	base, err := w.Start(ctx)
	if err != nil {
		return err
	}
	w.log.Info("listening", "base", base)

	trayDone := make(chan struct{})
	go func() {
		defer close(trayDone)
		if err := bandeja(ctx, func() { w.abrir("/") }, cancel); err != nil {
			w.log.Warn("tray", "err", err.Error())
		}
	}()

	fmt.Fprintf(stderr, "interface web em %s (Ctrl+C para sair)\n", base)
	if !hidden {
		link, err := w.LaunchURL("/")
		if err != nil {
			return err
		}
		if err := abrirNavegador(link); err != nil {
			// The link is single-use and lives 60 s; it is for the person's own terminal.
			fmt.Fprintf(stderr, "não consegui abrir o navegador (%v); abra este link em até 60 s:\n%s\n", err, link)
			// Started from the menu or at logon nobody sees stderr: say it on the desktop
			// (without the link, which is a token).
			if w.m.notif != nil {
				nctx, ncancel := context.WithTimeout(ctx, 5*time.Second)
				_ = w.m.notif.Notificar(nctx, desktop.Notificacao{Titulo: "asterism", Corpo: MsgSemNavegador})
				ncancel()
			}
		}
	}
	<-ctx.Done()
	// Before the shutdown, and while web.lock is still ours: nobody should find a
	// server that is leaving, and the next instance writes web.json only after the lock.
	removeInstance(h)
	<-w.done
	select {
	case <-trayDone:
	case <-time.After(2 * time.Second):
	}
	return nil
}

// errAppAberto: someone else holds app.lock. The web takes it too, so that two
// never follow the feed and run tasks of the same home together; since the
// window app (Fyne) is gone, who holds it without web.lock is an older asterism
// that was left running across an update.
var errAppAberto = errors.New("outro asterism (o app de uma versão anterior, com janela) está aberto nesta pasta: feche-o antes, para os dois não executarem o mesmo pedido")

// appLivre checks that no older app holds app.lock, without keeping it. A web
// interface holds app.lock too, and an interface that is leaving has already
// removed web.json but still holds both locks (Run lets app.lock go only after
// the poller stopped, so that an app never overlaps with a poller that is
// ending); app.lock held with web.lock also held is that web, starting or
// leaving, not an app: `open` goes on and waits for it (iniciarEEsperar).
func appLivre(h home.Home) error {
	rel, err := h.Lock()
	if errors.Is(err, home.ErrLocked) {
		switch relWeb, werr := h.LockName("web.lock"); {
		case errors.Is(werr, home.ErrLocked):
			return nil
		case werr == nil:
			relWeb()
		}
		return errAppAberto
	}
	if err != nil {
		return err
	}
	rel()
	return nil
}

// lockWait is how long Run waits for a web.lock that is held by an interface
// that is leaving (web.json already gone) or still starting.
var lockWait = 5 * time.Second

// lockWeb takes web.lock. With the lock held by an interface that is running
// (web.json there) it returns running; one that is leaving has no web.json yet
// and is waited for, so that "Sair" followed by `open` starts a new one.
func lockWeb(ctx context.Context, h home.Home) (release func(), running bool, err error) {
	deadline := time.Now().Add(lockWait)
	for {
		release, err := h.LockName("web.lock")
		if !errors.Is(err, home.ErrLocked) {
			return release, false, err
		}
		if _, ok := readInstance(h); ok || !time.Now().Before(deadline) {
			return nil, true, nil
		}
		select {
		case <-ctx.Done():
			return nil, false, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// abrir mints a link to next and opens it. It is the tray: the server is this
// process, so there is no identity to check.
func (w *Server) abrir(next string) {
	link, err := w.LaunchURL(next)
	if err == nil {
		err = abrirNavegador(link)
	}
	if err != nil {
		w.log.Warn("abrir", "err", err.Error())
	}
}

// abrirThread is the click on a system notification: it opens the thread (or
// the list, if the id is not one) in the browser, with a single-use link.
func (w *Server) abrirThread(id string) {
	next := "/"
	if idRe.MatchString(id) {
		next = "/t/" + id
	}
	w.abrir(next)
}

// handler is the mux behind the guards. Until a person is registered (pronto)
// it is the mux of the wizard; then it is the full one.
func (w *Server) handler() http.Handler {
	comum := func(mux *http.ServeMux) {
		mux.HandleFunc("GET /auth", w.auth)
		mux.HandleFunc("POST /api/launch/nonce", w.launchNonce)
		mux.HandleFunc("POST /api/launch", w.launch)
		mux.HandleFunc("GET /static/{arquivo}", w.static)
		mux.HandleFunc("GET /cadastro", w.cadastroPagina)
		mux.HandleFunc("POST /api/cadastro/sondar", w.cadastroSondar)
		mux.HandleFunc("POST /api/cadastro/confirmar", w.cadastroConfirmar)
		mux.HandleFunc("POST /api/cadastro/cadastrar", w.cadastroCadastrar)
	}
	semCadastro := http.NewServeMux()
	comum(semCadastro)
	semCadastro.HandleFunc("/", func(rw http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && !isAcao(r.URL.Path) && r.URL.Path != "/api/stream" {
			http.Redirect(rw, r, "/cadastro", http.StatusSeeOther)
			return
		}
		w.erro(rw, http.StatusNotFound, "Não encontrado.", "")
	})
	mux := http.NewServeMux()
	comum(mux)
	mux.HandleFunc("GET /{$}", w.exigeNome(w.inicio))
	mux.HandleFunc("GET /pedidos", w.exigeNome(w.pedidos))
	mux.HandleFunc("GET /t/{id}", w.exigeNome(w.thread))
	mux.HandleFunc("GET /agentes", w.exigeNome(w.agentes))
	mux.HandleFunc("GET /memorias", w.exigeNome(w.memorias))
	mux.HandleFunc("GET /memorias/nova", w.exigeNome(w.memoriaNova))
	mux.HandleFunc("GET /memorias/{id}", w.exigeNome(w.memoria))
	mux.HandleFunc("GET /perfil", w.exigeNome(w.perfil))
	mux.HandleFunc("GET /nome", w.nomePagina)
	mux.HandleFunc("GET /novo", w.exigeNome(w.novo))
	mux.HandleFunc("GET /api/stream", w.stream)
	mux.HandleFunc("POST /api/aba", w.aba)
	mux.HandleFunc("POST /api/nome", w.nomeEnviar)
	mux.HandleFunc("POST /api/perfil", w.perfilSalvar)
	mux.HandleFunc("POST /api/perfil/conferir", w.perfilConferir)
	mux.HandleFunc("POST /api/perfil/testar", w.perfilTestar)
	mux.HandleFunc("POST /api/perfil/interruptor", w.perfilInterruptor)
	mux.HandleFunc("POST /api/tasks/{id}/aceitar", w.aceitar)
	mux.HandleFunc("POST /api/tasks/{id}/parecer", w.parecer)
	mux.HandleFunc("POST /api/tasks/{id}/rodar", w.rodar)
	mux.HandleFunc("POST /api/tasks/{id}/interromper", w.interromper)
	mux.HandleFunc("POST /api/tasks/{id}/enviar", w.enviar)
	mux.HandleFunc("POST /api/tasks/{id}/recusar", w.recusar)
	mux.HandleFunc("POST /api/tasks/{id}/falhar", w.falhar)
	mux.HandleFunc("POST /api/tasks/{id}/descartar", w.descartar)
	mux.HandleFunc("POST /api/tasks/{id}/responder", w.responder)
	mux.HandleFunc("POST /api/tasks/{id}/contexto", w.contexto)
	mux.HandleFunc("POST /api/tasks/{id}/aprovar", w.aprovar)
	mux.HandleFunc("POST /api/tasks/{id}/descartar-caixa", w.descartarCaixa)
	mux.HandleFunc("POST /api/tasks/{id}/cancelar", w.cancelar)
	mux.HandleFunc("POST /api/tasks/{id}/modo", w.modo)
	mux.HandleFunc("POST /api/threads/{id}/continuar", w.continuar)
	mux.HandleFunc("POST /api/threads/{id}/soltar", w.soltar)
	mux.HandleFunc("POST /api/threads/{id}/arquivar", w.arquivar(true))
	mux.HandleFunc("POST /api/threads/{id}/desarquivar", w.arquivar(false))
	mux.HandleFunc("POST /api/pedidos", w.novoPedido)
	mux.HandleFunc("POST /api/segredos", w.segredos)
	mux.HandleFunc("POST /api/memorias", w.memoriaPublicar)
	mux.HandleFunc("POST /api/memorias/{id}", w.memoriaEditar)
	mux.HandleFunc("POST /api/memorias/{id}/retirar", w.memoriaRetirar)
	mux.HandleFunc("/", func(rw http.ResponseWriter, r *http.Request) {
		w.erro(rw, http.StatusNotFound, "Não encontrado.", "")
	})
	escolha := http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if w.pronto.Load() {
			mux.ServeHTTP(rw, r)
		} else {
			semCadastro.ServeHTTP(rw, r)
		}
	})
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		sw := &statusWriter{ResponseWriter: rw, status: http.StatusOK}
		w.guard(sw, r, escolha)
		// Only the path: the query of /auth is the token.
		w.log.Info("request", "method", r.Method, "path", r.URL.Path, "status", sw.status)
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (s *statusWriter) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

// Unwrap lets http.ResponseController reach the Flusher of the stream.
func (s *statusWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// guard is the middleware of every route, in this order: security headers
// (also on errors), same user, Host, Sec-Fetch-Site, Origin, method and
// session. /api/launch and /api/launch/nonce have no cookie (the HMAC proof
// of launch.go stands in for it) and take no Origin.
func (w *Server) guard(rw http.ResponseWriter, r *http.Request, next http.Handler) {
	h := rw.Header()
	h.Set("Content-Security-Policy", csp)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Cache-Control", "no-store")

	// Another user of the machine gets nothing, not even /auth and /api/launch.
	if err := w.peerErr(r); err != nil {
		w.log.Warn("peer refused", "err", err.Error())
		w.erro(rw, http.StatusForbidden, "Acesso negado.", "")
		return
	}
	launch := r.URL.Path == "/api/launch" || r.URL.Path == "/api/launch/nonce"
	acao := isAcao(r.URL.Path) // the POSTs of the page: they take the guard of acaoValida
	if r.Host != w.hostPort {  // DNS rebinding
		w.erro(rw, http.StatusForbidden, "Acesso negado.", "")
		return
	}
	// A page on another port of 127.0.0.1 is same-site: SameSite=Strict does not
	// stop it, this check does.
	if v, ok := r.Header["Sec-Fetch-Site"]; ok && (len(v) != 1 || (v[0] != "same-origin" && v[0] != "none")) {
		w.erro(rw, http.StatusForbidden, "Acesso negado.", "")
		return
	}
	if v, ok := r.Header["Origin"]; ok && (launch || len(v) != 1 || v[0] != w.base) {
		w.erro(rw, http.StatusForbidden, "Acesso negado.", "")
		return
	}
	if launch || acao {
		if r.Method != http.MethodPost {
			h.Set("Allow", "POST")
			w.erro(rw, http.StatusMethodNotAllowed, "Método não permitido.", "")
			return
		}
	} else if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.Set("Allow", "GET, HEAD")
		w.erro(rw, http.StatusMethodNotAllowed, "Método não permitido.", "")
		return
	}
	if r.URL.Path != "/auth" && !launch {
		if !w.hasSession(r) {
			w.erro(rw, http.StatusUnauthorized, "Sessão não encontrada.", "Rode `asterism open`.")
			return
		}
		if acao && !w.acaoValida(rw, r) {
			return
		}
		if p := r.URL.Path; p != path.Clean(p) { // no redirect by the mux, no "../"
			w.erro(rw, http.StatusNotFound, "Não encontrado.", "")
			return
		}
	}
	next.ServeHTTP(rw, r)
}

// isAcao says whether the path is one of the actions of the page (POST with a
// session, the exact Origin, X-Asterism and JSON), as opposed to the reads and
// to /api/launch.
func isAcao(p string) bool {
	return p == "/api/aba" || p == "/api/segredos" || p == "/api/pedidos" || p == "/api/memorias" || strings.HasPrefix(p, "/api/memorias/") || p == "/api/nome" || strings.HasPrefix(p, "/api/perfil") ||
		strings.HasPrefix(p, "/api/cadastro/") || strings.HasPrefix(p, "/api/tasks/") || strings.HasPrefix(p, "/api/threads/")
}

// acaoValida is what a POST of the page takes beyond the session: the exact
// Origin (it must be there; a form or a fetch of another origin is 403), the
// header X-Asterism (which forces a preflight, and CORS is never answered),
// Content-Type JSON (a form cannot send it) and a body of at most 1 MiB.
func (w *Server) acaoValida(rw http.ResponseWriter, r *http.Request) bool {
	if v, ok := r.Header["Origin"]; !ok || len(v) != 1 || v[0] != w.base || r.Header.Get("X-Asterism") != "1" {
		w.erro(rw, http.StatusForbidden, "Acesso negado.", "")
		return false
	}
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		w.erro(rw, http.StatusUnsupportedMediaType, "Tipo de conteúdo não aceito.", "")
		return false
	}
	r.Body = http.MaxBytesReader(rw, r.Body, 1<<20)
	return true
}

func (w *Server) hasSession(r *http.Request) bool {
	c, err := r.Cookie(w.cookie)
	if err != nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	_, ok := w.sessions[hash(c.Value)]
	return ok
}

func hash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// render writes the page name with the header and data, and status.
func (w *Server) render(rw http.ResponseWriter, status int, name string, topo topoView, data any) {
	var buf bytes.Buffer
	if err := paginas[name].ExecuteTemplate(&buf, "base", quadro{Topo: topo, D: data}); err != nil {
		w.log.Error("template", "page", name, "err", err.Error())
		http.Error(rw, "erro interno", http.StatusInternalServerError)
		return
	}
	rw.Header().Set("Content-Type", "text/html; charset=utf-8")
	rw.WriteHeader(status)
	_, _ = rw.Write(buf.Bytes())
}

// erroView is the page of an error; Repetir adds the "Tentar de novo" link.
type erroView struct {
	Titulo, Detalhe string
	Repetir         bool
}

// erro writes the error page, with a header with no state (it may be a person
// with no session).
func (w *Server) erro(rw http.ResponseWriter, status int, titulo, detalhe string) {
	w.render(rw, status, "erro", topoView{}, erroView{titulo, detalhe, false})
}
