package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"asterism/internal/desktop"
	"asterism/internal/home"
	"asterism/internal/web"
)

// webRun is web.Run; tests replace it so that no server, tray or browser starts.
var webRun = web.Run

// runApp is `asterism` with no command, `asterism app` and its alias
// `asterism web`: the app is the local web interface, with the tray and the
// notifications, and it opens the browser (or, with the home already served, the
// page of that instance). args is the command line without the program name:
// [--home DIR] [app|web] [--port N] [--hidden] [--home DIR].
func runApp(ctx context.Context, args []string) error {
	homeDir, port, hidden, err := parseAppArgs(args)
	if err != nil {
		return err
	}
	h, err := home.Resolve(homeDir, os.Getenv)
	if err != nil {
		return err
	}
	detachConsoleIfOwn()
	err = webRun(ctx, h, version, port, hidden, os.Stderr)
	if err != nil && !errors.Is(err, context.Canceled) {
		notificarFalha(textoFalha(err))
	}
	return err
}

// notificarFalha tells the desktop that the app did not start. Opened from the
// menu or at logon there is no terminal to see stderr, and a terminal cannot be
// told reliably (on Windows the console is released), so it always notifies. A
// variable so that tests do not touch the desktop.
var notificarFalha = func(msg string) {
	n := desktop.NovoNotificador(func(string) {})
	if c, ok := n.(io.Closer); ok {
		defer c.Close()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = n.Notificar(ctx, desktop.Notificacao{Titulo: "asterism não abriu", Corpo: msg})
}

// textoFalha is the text of the notification: the error (the errors of the app
// carry no token or link; those only go to stderr), and what to do when the
// browser is the problem.
func textoFalha(err error) string {
	msg := err.Error()
	if len(msg) > 300 {
		msg = msg[:300] + "…"
	}
	if errors.Is(err, web.ErrNavegador) {
		msg = web.MsgSemNavegador
	}
	return msg
}

// parseAppArgs reads [--home DIR] [app|web] [--port N] [--hidden] [--home DIR]:
// the order the person types it and the one autostart writes ("app --hidden
// --home DIR"). port 0 means "not given": web_port of profile.json, then the
// default.
func parseAppArgs(args []string) (homeDir string, port int, hidden bool, err error) {
	fs := flag.NewFlagSet("asterism app", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&homeDir, "home", "", "")
	fs.IntVar(&port, "port", 0, "")
	fs.BoolVar(&hidden, "hidden", false, "")
	if err = fs.Parse(args); err != nil {
		return
	}
	if rest := fs.Args(); len(rest) > 0 && (rest[0] == "app" || rest[0] == "web") {
		if err = fs.Parse(rest[1:]); err != nil {
			return
		}
	}
	if fs.NArg() > 0 {
		err = fmt.Errorf("unexpected argument %q", fs.Arg(0))
	} else if port < 0 || port > 65535 {
		err = fmt.Errorf("invalid --port %d (use 1 to 65535)", port)
	}
	return
}

// errProtocolo is the answer to a call of `asterism protocol` that is not exactly
// [--home DIR] protocol URI. It does not say what came, which is text of a web page.
var errProtocolo = errors.New("chamada do protocolo asterism: inválida")

// parseProtocolArgs reads the call that Windows makes for asterism:thread/ID,
// registered by `install`: [--home DIR] protocol URI. The --home before
// `protocol` is the one `install` wrote in the registry; the URI is
// text of a web page, which Windows hands over as typed (any case for the scheme,
// and a quote in it makes more arguments). So exactly one argument comes after
// `protocol`, it is never read as an option, and it must be a URI
// asterism:thread/ID (scheme without regard to case, ID [a-z0-9_]{1,80}); the home
// is never taken from it. The result is the thread ("" is the list).
func parseProtocolArgs(args []string) (homeDir, thread string, err error) {
	rest := args
	switch {
	case len(rest) >= 2 && (rest[0] == "--home" || rest[0] == "-home"):
		homeDir, rest = rest[1], rest[2:]
	case len(rest) >= 1 && (strings.HasPrefix(rest[0], "--home=") || strings.HasPrefix(rest[0], "-home=")):
		homeDir, rest = rest[0][strings.IndexByte(rest[0], '=')+1:], rest[1:]
	}
	if len(rest) != 2 || rest[0] != "protocol" {
		return "", "", errProtocolo
	}
	id, ok := desktop.ThreadFromURI(rest[1])
	if !ok {
		return "", "", errProtocolo
	}
	return homeDir, id, nil
}

// runProtocol is `asterism protocol URI`: the click on a toast.
func runProtocol(ctx context.Context, args []string) error {
	homeDir, thread, err := parseProtocolArgs(args)
	if err != nil {
		return err
	}
	h, err := home.Resolve(homeDir, os.Getenv)
	if err != nil {
		return err
	}
	return web.Open(ctx, h, thread, os.Stderr)
}

// runOpen is `asterism open`: it opens the browser on the running web
// interface (starting it in the background if it is closed).
// args is the command line without the program name:
// [--home DIR] open [--thread ID] [--home DIR].
func runOpen(ctx context.Context, args []string) error {
	homeDir, thread, err := parseOpenArgs(args)
	if err != nil {
		return err
	}
	h, err := home.Resolve(homeDir, os.Getenv)
	if err != nil {
		return err
	}
	return web.Open(ctx, h, thread, os.Stderr)
}

// parseOpenArgs reads [--home DIR] open [--thread ID] [--home DIR]. ID is a thread
// id only: the URI of a toast click goes through `asterism protocol`.
func parseOpenArgs(args []string) (homeDir, thread string, err error) {
	fs := flag.NewFlagSet("asterism open", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&homeDir, "home", "", "")
	fs.StringVar(&thread, "thread", "", "")
	if err = fs.Parse(args); err != nil {
		return
	}
	if rest := fs.Args(); len(rest) > 0 && rest[0] == "open" {
		if err = fs.Parse(rest[1:]); err != nil {
			return
		}
	}
	if fs.NArg() > 0 {
		err = fmt.Errorf("unexpected argument %q", fs.Arg(0))
	} else if thread != "" && !desktop.ValidThreadID(thread) {
		err = fmt.Errorf("id de thread inválido: %q", thread)
	}
	return
}
