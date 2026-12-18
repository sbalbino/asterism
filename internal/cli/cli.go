// Package cli implements the asterism subcommands (output in English).
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"asterism/internal/core"
	"asterism/internal/home"
)

// Version is set by the main package.
var Version = "dev"

type env struct {
	ctx    context.Context
	getenv func(string) string
	stdin  io.Reader
	stdout io.Writer
	stderr io.Writer
	home   home.Home
	json   bool

	mcp     *mcpConn      // the MCP session being served, if any
	last    *core.Session // the session opened last: it knows what the server announced
	noticed string        // the newer version already announced in this run
}

// session opens the registered session of the home. It tells the server this
// client's Version.
func (e *env) session() (*core.Session, error) {
	s, err := core.Open(e.home)
	if errors.Is(err, home.ErrNotRegistered) {
		return nil, fmt.Errorf("not registered in %s; run: asterism register --server IP:PORT --name NAME --person-name PERSON --role ROLE", e.home.Dir)
	}
	if err != nil {
		return nil, err
	}
	s.API.Version = Version
	e.last = s
	return s, nil
}

// updateNotice returns the one-line notice when the server announced a client
// newer than this one, and "" when there is none or that version was already
// announced in this run (a command, or a whole MCP session). A newer version
// than the announced one is announced again.
func (e *env) updateNotice() string {
	if e.last == nil {
		return ""
	}
	latest := e.last.API.NewerVersion()
	if latest == "" || latest == e.noticed {
		return ""
	}
	e.noticed = latest
	return fmt.Sprintf("notice: asterism %s is available (you have %s); update with the install guide (AGENTS.md)", latest, safe(Version, false))
}

type command func(e *env, args []string) error

var commands = map[string]command{
	"register": cmdRegister, "me": cmdMe, "agents": cmdAgents, "threads": cmdThreads,
	"tasks": cmdTasks, "new": cmdNew, "send": cmdSend, "show": cmdShow, "wait": cmdWait, "watch": cmdWatch, "mcp": cmdMCP, "mode": cmdMode,
	"accept": cmdAccept, "run": cmdRun, "approve": cmdApprove, "discard": cmdDiscard, "draft": cmdDraft, "complete": cmdComplete,
	"reject": cmdReject, "fail": cmdFail, "cancel": cmdCancel, "release": cmdRelease,
	"memory": cmdMemory, "profile": cmdProfile, "autostart": cmdAutostart, "install": cmdInstall, "uninstall": cmdUninstall,
}

const usage = `usage: asterism [--home DIR] <command> [flags]

commands: register me agents threads tasks new send wait watch mcp mode show accept run draft memory
          approve discard complete reject fail cancel release profile autostart install uninstall version help
          app (the web interface; also with no command; main handles it: app web open protocol)

run "asterism <command> -h" for the flags of a command.
accept TASK [--mode manual|auto] [--ack-alerts] [--no-run [--accept-verdict VERDICT]]: --no-run only accepts
(no local agent, no draft); answer later with: asterism complete TASK --body ...
--accept-verdict (with --no-run) accepts despite a verdict other than seguro: only the person's decision`

// Run executes one command line (without the program name).
func Run(ctx context.Context, args []string, getenv func(string) string, stdin io.Reader, stdout, stderr io.Writer) error {
	g := newFlagSet("", io.Discard) // -h is answered with usage, not with the flag list
	homeFlag := g.String("home", "", "asterism home directory (default: $ASTERISM_HOME or the user config dir)")
	if err := g.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(stdout, usage)
			return nil
		}
		return err
	}
	rest := g.Args()
	if len(rest) == 0 {
		fmt.Fprintln(stderr, usage)
		return errors.New("missing command")
	}
	name, rest := rest[0], rest[1:]
	switch name {
	case "version":
		fmt.Fprintln(stdout, Version)
		return nil
	case "help":
		fmt.Fprintln(stdout, usage)
		return nil
	}
	cmd, ok := commands[name]
	if !ok {
		return fmt.Errorf("unknown command %q\n%s", name, usage)
	}
	h, err := home.Resolve(*homeFlag, getenv)
	if err != nil {
		return err
	}
	e := &env{ctx: ctx, getenv: getenv, stdin: stdin, stdout: stdout, stderr: stderr, home: h}
	err = cmd(e, rest)
	// show, wait and watch put the notice in their output; the others, and
	// the failures, leave it on stderr, which never carries data.
	if n := e.updateNotice(); n != "" {
		fmt.Fprintln(stderr, n)
	}
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	return err
}

// isTerminal reports whether r is an interactive terminal.
func isTerminal(r io.Reader) bool {
	f, ok := r.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

func normalizeFP(s string) string { return strings.ToLower(strings.TrimSpace(s)) }
