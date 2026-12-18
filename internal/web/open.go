package web

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	"asterism/internal/desktop"
	"asterism/internal/home"
)

// ErrNavegador: the interface is up but the browser did not open.
var ErrNavegador = errors.New("não consegui abrir o navegador")

// instance is web.json: who serves the home and the secret that proves it.
// The file is 0600, written atomically after the server listens and removed on
// exit.
type instance struct {
	PID    int    `json:"pid"`
	Port   int    `json:"port"`
	Launch string `json:"launch"`
}

func instancePath(h home.Home) string { return filepath.Join(h.Dir, "web.json") }

func writeInstance(h home.Home, in instance) error {
	data, err := json.Marshal(in)
	if err != nil {
		return err
	}
	return home.WriteFileAtomic(instancePath(h), append(data, '\n'), 0o600)
}

func removeInstance(h home.Home) { _ = os.Remove(instancePath(h)) }

// readInstance reads web.json. A missing or unreadable file is "no instance".
func readInstance(h home.Home) (instance, bool) {
	data, err := os.ReadFile(instancePath(h))
	if err != nil {
		return instance{}, false
	}
	var in instance
	if json.Unmarshal(data, &in) != nil || in.Port < 1 || in.Port > 65535 || in.Launch == "" {
		return instance{}, false
	}
	return in, true
}

// errFechado means nothing answers where web.json says: the app is closed
// (or died and left the file behind).
var errFechado = errors.New("a interface web não está aberta")

// iniciarApp starts `asterism app --hidden` for the home h, detached, and
// returns a channel that receives its exit. A variable so tests do not spawn
// processes.
var iniciarApp = func(h home.Home) (<-chan error, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(exe, "--home", h.Dir, "app", "--hidden")
	detach(cmd) // no stdio: a pipe would kill it with SIGPIPE when this process leaves
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	return exited, nil
}

// How long `open` waits for the app it started, and how often it asks.
var (
	esperaApp = 15 * time.Second
	intervalo = 100 * time.Millisecond
)

// Open is `asterism open [--thread ID]`: it asks the running interface for a
// single-use link and opens it in the browser. The server is recognised by the
// secret of web.json at /api/launch before anything is opened; a port that
// answers without it is another process and an error. With the interface
// closed, it starts `asterism app --hidden` in the background and opens.
func Open(ctx context.Context, h home.Home, thread string, stderr io.Writer) error {
	next := "/"
	if thread != "" {
		// A thread id only: the URI of a toast click is read by `asterism protocol`.
		if !desktop.ValidThreadID(thread) {
			return fmt.Errorf("id de thread inválido: %q", thread)
		}
		next = "/t/" + thread
	}
	link, err := launchLink(ctx, h, next)
	if errors.Is(err, errFechado) {
		if err := appLivre(h); err != nil {
			return err
		}
		link, err = iniciarEEsperar(ctx, h, next)
	}
	if err != nil {
		return err
	}
	if err := abrirNavegador(link); err != nil {
		fmt.Fprintf(stderr, "não consegui abrir o navegador (%v); abra este link em até 60 s:\n%s\n", err, link)
		return fmt.Errorf("%w: %w", ErrNavegador, err)
	}
	return nil
}

func iniciarEEsperar(ctx context.Context, h home.Home, next string) (string, error) {
	exited, err := iniciarApp(h)
	if err != nil {
		return "", fmt.Errorf("não consegui iniciar o app em segundo plano: %w", err)
	}
	timeout := time.After(esperaApp)
	tick := time.NewTicker(intervalo)
	defer tick.Stop()
	for {
		link, err := launchLink(ctx, h, next)
		if !errors.Is(err, errFechado) {
			return link, err
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case err := <-exited:
			// Exit 0 is an instance that won the race for the lock: keep asking.
			if err != nil {
				return "", fmt.Errorf("o app terminou antes de abrir a interface (%v); rode `asterism app` num terminal para ver o motivo", err)
			}
			exited = nil
		case <-timeout:
			return "", errors.New("o app iniciado em segundo plano não respondeu a tempo; rode `asterism app` num terminal para ver o motivo")
		case <-tick.C:
		}
	}
}

// The user check of the server's socket before anything is sent (a variable so
// tests inject the lookup); both nil is a system without the check.
var clientPeerUser, clientSelfUser = platformUsers()

// dialSameUser connects and checks that the server on the port is a process of
// this user, before the first byte goes out: another user (or a process that
// took the port) must not even be told what is asked. The row of the server's
// socket may take an instant to show up, so a failure is retried briefly.
func dialSameUser(ctx context.Context, network, addr string) (net.Conn, error) {
	c, err := (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	for i := 0; ; i++ {
		// The call is the same as the server's, with the ends as this side sees them.
		if err = sameUserConn(clientPeerUser, clientSelfUser, c); err == nil {
			return c, nil
		}
		if i == 4 {
			break
		}
		select {
		case <-ctx.Done():
			c.Close()
			return nil, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
	c.Close()
	return nil, fmt.Errorf("o servidor da porta não é um processo deste usuário: %w", err)
}

// launchClient never follows a redirect nor uses a proxy, and only talks to a
// server of the same user.
var launchClient = &http.Client{
	Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: true, DialContext: dialSameUser},
	Timeout:       5 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// errNaoConfere: the port answered, but not as the server of web.json.
var errNaoConfere = errors.New("a identidade do servidor não confere")

// postLaunch posts in (JSON) to path and decodes the 200 answer into out.
// errFechado when nothing listens; errNaoConfere for any other failure.
func postLaunch(ctx context.Context, hostPort, path string, in, out any) error {
	body, _ := json.Marshal(in)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+hostPort+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := launchClient.Do(req)
	if err != nil {
		var oe *net.OpError
		if errors.As(err, &oe) && oe.Op == "dial" {
			return errFechado
		}
		return errNaoConfere
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(res.Body, 4<<10)).Decode(out) != nil {
		return errNaoConfere
	}
	return nil
}

// launchLink asks the instance of web.json for a link to next. errFechado
// when there is no web.json or nothing listens on its port; any other failure
// is a server that is not the one that wrote the file. The secret is never
// sent: the server gets a MAC over its own nonce, and its answer is only
// believed if the MAC over our nonce and the url checks.
func launchLink(ctx context.Context, h home.Home, next string) (string, error) {
	in, ok := readInstance(h)
	if !ok {
		return "", errFechado
	}
	hostPort := net.JoinHostPort("127.0.0.1", strconv.Itoa(in.Port))
	link, err := func() (string, error) {
		var n struct {
			Nonce string `json:"nonce"`
		}
		if err := postLaunch(ctx, hostPort, "/api/launch/nonce", struct{}{}, &n); err != nil || n.Nonce == "" {
			return "", cmp.Or(err, errNaoConfere)
		}
		cnonce, err := newSecret()
		if err != nil {
			return "", err
		}
		var out launchResp
		err = postLaunch(ctx, hostPort, "/api/launch", launchReq{
			Nonce: n.Nonce, CNonce: cnonce, Next: next, MAC: launchMAC(in.Launch, labelReq, n.Nonce, cnonce, next),
		}, &out)
		if err != nil {
			return "", err
		}
		if !hmac.Equal([]byte(out.MAC), []byte(launchMAC(in.Launch, labelResp, cnonce, out.URL))) {
			return "", errNaoConfere
		}
		// The browser goes to what the server said: it has to be this server's /auth.
		u, err := url.Parse(out.URL)
		if err != nil || u.Scheme != "http" || u.Host != hostPort || u.Path != "/auth" || u.Query().Get("t") == "" {
			return "", errNaoConfere
		}
		return out.URL, nil
	}()
	if errors.Is(err, errNaoConfere) {
		return "", fmt.Errorf("outro processo está na porta %d: a identidade do servidor não confere; feche-o ou escolha outra porta para o asterism (--port ou web_port no profile.json)", in.Port)
	}
	return link, err
}
