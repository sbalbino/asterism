package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"asterism/internal/home"
	"asterism/internal/web"
)

func TestParseAppArgs(t *testing.T) {
	cases := []struct {
		args   []string
		home   string
		port   int
		hidden bool
	}{
		{nil, "", 0, false},
		{[]string{"app"}, "", 0, false},
		{[]string{"web"}, "", 0, false},                              // the alias
		{[]string{"app", "--hidden", "--home", "/h"}, "/h", 0, true}, // what autostart writes
		{[]string{"--home", "/h", "app", "--hidden"}, "/h", 0, true},
		{[]string{"--home=/h", "app"}, "/h", 0, false},
		{[]string{"web", "--home", "/h"}, "/h", 0, false},
		{[]string{"--home", "/h", "web"}, "/h", 0, false},
		{[]string{"--home=/h", "web", "--port", "8123"}, "/h", 8123, false},
		{[]string{"app", "--port=9"}, "", 9, false},
		{[]string{"--port", "65535", "app"}, "", 65535, false},
		{[]string{"web", "--hidden"}, "", 0, true},
		{[]string{"--home", "/h", "web", "--hidden", "--port", "9"}, "/h", 9, true},
	}
	for _, c := range cases {
		h, p, hid, err := parseAppArgs(c.args)
		if err != nil || h != c.home || p != c.port || hid != c.hidden {
			t.Errorf("%q = %q %d %v %v", c.args, h, p, hid, err)
		}
	}
	for _, bad := range [][]string{
		{"app", "--nope"}, {"web", "--nope"}, {"app", "--port", "x"}, {"app", "--port", "65536"}, {"app", "--port", "-1"}, {"app", "extra"}, {"web", "extra"},
	} {
		if _, _, _, err := parseAppArgs(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if sub := subcommand([]string{"--home", "/h", "web"}); sub != "web" {
		t.Errorf("subcommand = %q", sub)
	}
}

// TestRunApp: no command, `app` and the alias `web` are all the web interface;
// --hidden and --port reach it, and no server, tray or browser starts (webRun is
// a stand-in, so the real port 27471 is never touched). What the app does with
// the home already open (opens that page, or nothing with --hidden) is the test
// of web.Run in internal/web.
func TestRunApp(t *testing.T) {
	type call struct {
		home   string
		port   int
		hidden bool
	}
	var got []call
	old := webRun
	webRun = func(_ context.Context, h home.Home, v string, port int, hidden bool, _ io.Writer) error {
		got = append(got, call{h.Dir, port, hidden})
		if v != version {
			t.Errorf("version = %q", v)
		}
		return nil
	}
	t.Cleanup(func() { webRun = old })
	dir := t.TempDir()
	t.Setenv("ASTERISM_HOME", dir) // the lines with no --home never reach the real one
	for _, c := range []struct {
		args []string
		want call
	}{
		{[]string{"--home", dir}, call{dir, 0, false}},                               // no command: the app
		{[]string{"--home", dir, "app"}, call{dir, 0, false}},                        // `asterism app`
		{[]string{"app", "--hidden", "--home", dir}, call{dir, 0, true}},             // what install and autostart write
		{[]string{"--home", dir, "web", "--port", "28000"}, call{dir, 28000, false}}, // the alias
		{[]string{"--hidden"}, call{dir, 0, true}},                                   // a flag of the app is the app
		{[]string{"--port", "28000"}, call{dir, 28000, false}},
		{[]string{"--port=28000", "--hidden"}, call{dir, 28000, true}},
		{[]string{"--port", "65535", "app"}, call{dir, 65535, false}},
		{[]string{"--home", dir, "--hidden"}, call{dir, 0, true}},
		{[]string{"--home", dir, "--port", "28000", "app"}, call{dir, 28000, false}},
	} {
		got = nil
		if err := run(context.Background(), c.args); err != nil {
			t.Errorf("%q: %v", c.args, err)
		}
		if len(got) != 1 || got[0] != c.want {
			t.Errorf("%q chamou %+v, quero %+v", c.args, got, c.want)
		}
	}
	got = nil
	if err := run(context.Background(), []string{"--home", dir, "app", "--nope"}); err == nil || len(got) != 0 {
		t.Errorf("flag desconhecida: %v, %d chamadas", err, len(got))
	}
	// the command line is not the app
	got = nil
	if err := run(context.Background(), []string{"--home", dir, "version"}); err != nil || len(got) != 0 {
		t.Errorf("version: %v, %d chamadas", err, len(got))
	}
}

func TestParseOpenArgs(t *testing.T) {
	cases := []struct {
		args         []string
		home, thread string
	}{
		{[]string{"open"}, "", ""},
		{[]string{"open", "--thread", "abc"}, "", "abc"},
		{[]string{"--home", "/h", "open", "--thread=t_1"}, "/h", "t_1"},
		{[]string{"--home=/h", "open", "--home", "/g"}, "/g", ""},
	}
	for _, c := range cases {
		h, th, err := parseOpenArgs(c.args)
		if err != nil || h != c.home || th != c.thread {
			t.Errorf("%q = %q %q %v", c.args, h, th, err)
		}
	}
	for _, bad := range [][]string{
		{"open", "--nope"}, {"open", "extra"}, {"open", "--thread"},
		// the URI of the toast is not an id: it goes through `asterism protocol`
		{"open", "--thread", "asterism:thread/abc"},
		{"open", "--thread", "ASTERISM:thread/abc"},
		{"open", "--thread", "ABC"},
		{"open", "--thread", `a" --home "\\atacante\share`},
	} {
		if _, _, err := parseOpenArgs(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if sub := subcommand([]string{"--home", "/h", "open"}); sub != "open" {
		t.Errorf("subcommand = %q", sub)
	}
}

// TestParseProtocolArgs: the toast click. Windows hands over %1 as typed, so a
// hostile URI (any case, quotes, spaces, embedded options) must never become an
// option, above all --home (a remote profile.json).
func TestParseProtocolArgs(t *testing.T) {
	good := []struct {
		args         []string
		home, thread string
	}{
		{[]string{"protocol", "asterism:thread/abc_1"}, "", "abc_1"},
		{[]string{"protocol", "ASTERISM:thread/abc_1"}, "", "abc_1"},
		{[]string{"protocol", "AsTeRiSm:thread/abc_1"}, "", "abc_1"},
		{[]string{"protocol", "asterism:thread/"}, "", ""},
		// the --home of the registry (written by install), before protocol
		{[]string{"--home", `C:\Meus Dados\asterism`, "protocol", "asterism:thread/x"}, `C:\Meus Dados\asterism`, "x"},
		{[]string{"--home=/h", "protocol", "ASTERISM:thread/x"}, "/h", "x"},
	}
	for _, c := range good {
		h, th, err := parseProtocolArgs(c.args)
		if err != nil || h != c.home || th != c.thread {
			t.Errorf("%q = %q %q %v", c.args, h, th, err)
		}
	}
	for _, bad := range [][]string{
		nil, {"protocol"}, {"open", "asterism:thread/x"},
		{"protocol", "asterism:thread/x", "extra"},
		// `ASTERISM:x" --home "\\atacante\share" --thread "abc` as Windows splits it
		{"protocol", "ASTERISM:x", "--home", `\\atacante\share`, "--thread", "abc"},
		{"protocol", "asterism:thread/x", "--home", `\\atacante\share`},
		{"protocol", "--home", `\\atacante\share`, "asterism:thread/x"},
		{"protocol", "--home", `\\atacante\share`},
		{"protocol", "--thread", "asterism:thread/x"},
		{"protocol", "-home=/x"},
		{"protocol", "asterism:thread/x --home y"},
		{"protocol", `asterism:thread/x" --home "y`},
		{"protocol", "asterism:thread/ABC"},
		{"protocol", "asterism:thread/a b"},
		{"protocol", "asterism:thread/a\"b"},
		{"protocol", "asterism:thread/../x"},
		{"protocol", "asterism:thread//x"},
		{"protocol", "asterism:other/x"},
		{"protocol", "abc"},
		{"protocol", ""},
		{"protocol", " asterism:thread/x"},
		{"protocol", "http://evil.invalid"},
		{"protocol", "asterism:thread/" + strings.Repeat("a", 81)},
		{"--home", "/a", "--home", "/b", "protocol", "asterism:thread/x"},
		{"--home", "/a", "protocol", "asterism:thread/x", "--home", "/b"},
	} {
		if h, th, err := parseProtocolArgs(bad); err == nil {
			t.Errorf("%q accepted: %q %q", bad, h, th)
		}
	}
	if sub := subcommand([]string{"--home", "/h", "protocol", "x"}); sub != "protocol" {
		t.Errorf("subcommand = %q", sub)
	}
}

// A failure to start is told on the desktop (nobody sees stderr when the app is
// opened from the menu or at logon), with the text of the error, and a
// browser that did not open says to run `asterism open`.
func TestRunAppFalhaNotifica(t *testing.T) {
	var msgs []string
	oldN, oldR := notificarFalha, webRun
	notificarFalha = func(m string) { msgs = append(msgs, m) }
	t.Cleanup(func() { notificarFalha, webRun = oldN, oldR })
	t.Setenv("ASTERISM_HOME", t.TempDir())
	for _, c := range []struct {
		err      error
		want     string
		notifica bool
	}{
		{errors.New("não consegui abrir 127.0.0.1:27471 (a porta está ocupada?)"), "porta está ocupada", true},
		{fmt.Errorf("%w: %w", web.ErrNavegador, errors.New("xdg-open: not found")), "asterism open", true},
		{context.Canceled, "", false},
		{nil, "", false},
	} {
		msgs = nil
		webRun = func(context.Context, home.Home, string, int, bool, io.Writer) error { return c.err }
		if err := run(context.Background(), []string{"app", "--hidden"}); !errors.Is(err, c.err) {
			t.Errorf("run = %v, quero %v", err, c.err)
		}
		if (len(msgs) == 1) != c.notifica || (c.notifica && !strings.Contains(msgs[0], c.want)) {
			t.Errorf("%v: notificações %q", c.err, msgs)
		}
	}
}
