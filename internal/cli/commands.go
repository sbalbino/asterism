package cli

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"asterism/internal/autostart"
	"asterism/internal/client"
	"asterism/internal/core"
	"asterism/internal/domain"
	"asterism/internal/home"
	"asterism/internal/install"
	"asterism/internal/runner"
	"asterism/internal/secrets"
)

// parse builds the flag set of a subcommand (every one takes --json) and
// parses args with flags allowed anywhere.
func (e *env) parse(name string, args []string, setup func(fs *flag.FlagSet)) (*flag.FlagSet, []string, error) {
	fs := newFlagSet(name, e.stderr)
	fs.BoolVar(&e.json, "json", false, "print JSON")
	if setup != nil {
		setup(fs)
	}
	pos, err := parseInterleaved(fs, args)
	return fs, pos, err
}

// ---- register ----

func cmdRegister(e *env, args []string) error {
	var server, name, personName, agentName, role, tags, fp, authKey, oldSecret string
	var yes bool
	_, pos, err := e.parse("register", args, func(fs *flag.FlagSet) {
		fs.StringVar(&server, "server", "", "server address IP:PORT")
		fs.StringVar(&name, "name", "", "agent identifier")
		fs.StringVar(&personName, "person-name", "", "name of the person this agent works for")
		fs.StringVar(&agentName, "agent-name", "", "display name of the agent (optional)")
		fs.StringVar(&role, "role", "", "what you do")
		fs.StringVar(&tags, "tags", "", "comma separated tags")
		fs.StringVar(&fp, "fingerprint", "", "expected server fingerprint (SHA-256 hex)")
		fs.BoolVar(&yes, "yes", false, "trust the fingerprint the server presents")
		fs.StringVar(&authKey, "auth-key", "", "access key of the server (or ASTERISM_AUTH_KEY; it is never stored)")
		fs.StringVar(&oldSecret, "registration-secret", "", "old name of --auth-key (or ASTERISM_REGISTRATION_SECRET)")
	})
	if err != nil {
		return err
	}
	if err := wantArgs(pos, "register --server IP:PORT --name N --person-name P [--agent-name A] --role R", 0); err != nil {
		return err
	}
	if server == "" || name == "" || personName == "" || role == "" {
		return errors.New("register needs --server, --name, --person-name and --role")
	}
	if personName, err = domain.PersonName(personName); err != nil {
		return err
	}
	if agentName, err = domain.AgentName(agentName); err != nil {
		return err
	}
	for _, k := range []string{authKey, oldSecret, e.getenv("ASTERISM_AUTH_KEY"), e.getenv("ASTERISM_REGISTRATION_SECRET")} {
		if authKey == "" {
			authKey = k
		}
	}
	seen, info, err := client.Probe(e.ctx, server)
	if err != nil {
		return err
	}
	if info.Auth == "key" && authKey == "" {
		return errors.New("this server requires an access key: pass --auth-key K or set ASTERISM_AUTH_KEY")
	}
	out := e.stdout
	if e.json {
		out = e.stderr
	}
	fmt.Fprintf(out, "Server fingerprint (SHA-256): %s\n", seen)
	switch {
	case fp != "":
		if normalizeFP(fp) != seen {
			return fmt.Errorf("server fingerprint %s does not match the expected %s", seen, normalizeFP(fp))
		}
	case yes:
	case isTerminal(e.stdin):
		fmt.Fprint(out, "Trust this server? [y/N] ")
		line, _ := bufio.NewReader(e.stdin).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
			return errors.New("not trusted; nothing was registered")
		}
	default:
		return errors.New("cannot confirm the fingerprint without a terminal; compare it with the administrator's and pass --fingerprint HEX (or --yes)")
	}
	s, err := core.Register(e.ctx, e.home, core.RegisterInput{
		Server: server, Name: name, PersonName: personName, AgentName: agentName, Role: role,
		Tags: splitList(tags), Fingerprint: seen, AuthKey: authKey,
	})
	var ae *client.APIError
	if errors.As(err, &ae) && ae.Code == domain.CodeAuthKeyInvalid {
		return errors.New("the access key was refused")
	}
	if err != nil {
		return err
	}
	if e.json {
		return e.printJSON(map[string]string{"name": s.ID.Name, "personName": personName, "agentName": agentName,
			"server": s.ID.Server, "fingerprint": s.ID.Fingerprint, "publicKey": s.ID.PublicKey, "home": e.home.Dir})
	}
	fmt.Fprintf(e.stdout, "Registered %s (agent %s) on %s (home %s)\n", personName, s.ID.Name, s.ID.Server, e.home.Dir)
	return nil
}

// ---- agents ----

func (e *env) printAgents(as []client.Agent) error {
	if e.json {
		if as == nil {
			as = []client.Agent{}
		}
		return e.printJSON(as)
	}
	rows := make([][]string, 0, len(as))
	for _, a := range as {
		rows = append(rows, []string{cell(a.Name, 32), cell(a.PersonName, 32), cell(a.AgentName, 24), fmt.Sprint(a.Online),
			cell(a.Role, 40), cell(strings.Join(a.Tags, ","), 40)})
	}
	e.table([]string{"NAME", "PERSON", "AGENT", "ONLINE", "ROLE", "TAGS"}, rows)
	return nil
}

func cmdMe(e *env, args []string) error {
	var role, tags, personName, agentName string
	fs, pos, err := e.parse("me", args, func(fs *flag.FlagSet) {
		fs.StringVar(&personName, "person-name", "", "new name of the person")
		fs.StringVar(&agentName, "agent-name", "", "new display name of the agent (empty clears it)")
		fs.StringVar(&role, "role", "", "new role")
		fs.StringVar(&tags, "tags", "", "new comma separated tags (replaces all)")
	})
	if err != nil {
		return err
	}
	if err := wantArgs(pos, "me [--person-name P] [--agent-name A] [--role R] [--tags a,b]", 0); err != nil {
		return err
	}
	s, err := e.session()
	if err != nil {
		return err
	}
	var a client.Agent
	if isSet(fs, "role") || isSet(fs, "tags") || isSet(fs, "person-name") || isSet(fs, "agent-name") {
		var p client.AgentPatch
		if isSet(fs, "role") {
			if err := domain.Role(role); err != nil {
				return err
			}
			p.Role = &role
		}
		if isSet(fs, "tags") {
			t, err := domain.Tags(splitList(tags))
			if err != nil {
				return err
			}
			p.Tags = &t
		}
		if isSet(fs, "person-name") {
			p.PersonName = &personName
		}
		if isSet(fs, "agent-name") {
			p.AgentName = &agentName
		}
		a, err = s.UpdateProfile(e.ctx, p)
	} else {
		a, err = s.Me(e.ctx)
	}
	if err != nil {
		return err
	}
	e.warnPerson(a.PersonName)
	if e.json {
		return e.printJSON(a)
	}
	return e.printAgents([]client.Agent{a})
}

func cmdAgents(e *env, args []string) error {
	var tag string
	var online bool
	fs, pos, err := e.parse("agents", args, func(fs *flag.FlagSet) {
		fs.StringVar(&tag, "tag", "", "only agents with this tag")
		fs.BoolVar(&online, "online", false, "only agents that are online")
	})
	if err != nil {
		return err
	}
	if err := wantArgs(pos, "agents [--tag T] [--online]", 0); err != nil {
		return err
	}
	s, err := e.session()
	if err != nil {
		return err
	}
	var op *bool
	if isSet(fs, "online") {
		op = &online
	}
	as, err := s.Agents(e.ctx, tag, op)
	if err != nil {
		return err
	}
	return e.printAgents(as)
}

// ---- threads and tasks ----

func cmdThreads(e *env, args []string) error {
	var limit int
	_, pos, err := e.parse("threads", args, func(fs *flag.FlagSet) { fs.IntVar(&limit, "limit", 0, "max threads") })
	if err != nil {
		return err
	}
	if err := wantArgs(pos, "threads [--limit N]", 0); err != nil {
		return err
	}
	s, err := e.session()
	if err != nil {
		return err
	}
	ts, err := s.Threads(e.ctx, limit)
	if err != nil {
		return err
	}
	e.warnMe(s)
	if e.json {
		if ts == nil {
			ts = []client.Thread{}
		}
		return e.printJSON(ts)
	}
	rows := make([][]string, 0, len(ts))
	for _, t := range ts {
		with := t.Recipient
		if t.Kind == domain.Direct && t.Creator != s.ID.Name {
			with = t.Creator
		}
		if t.Kind == domain.Group {
			with = "#" + t.Tag
		}
		rows = append(rows, []string{t.ID, string(t.Kind), cell(with, 32), cell(t.Title, 60), stamp(t.UpdatedAt)})
	}
	e.table([]string{"ID", "KIND", "WITH", "TITLE", "UPDATED"}, rows)
	return nil
}

func cmdTasks(e *env, args []string) error {
	var state string
	var actionable bool
	var limit int
	_, pos, err := e.parse("tasks", args, func(fs *flag.FlagSet) {
		fs.StringVar(&state, "state", "", "only tasks in this state")
		fs.BoolVar(&actionable, "actionable", false, "only tasks you can act on")
		fs.IntVar(&limit, "limit", 0, "max tasks")
	})
	if err != nil {
		return err
	}
	if err := wantArgs(pos, "tasks [--state S] [--actionable] [--limit N]", 0); err != nil {
		return err
	}
	if st := domain.State(state); state != "" && !st.Valid() {
		return fmt.Errorf("unknown state %q", state)
	}
	s, err := e.session()
	if err != nil {
		return err
	}
	ts, err := s.Tasks(e.ctx, domain.State(state), actionable, limit)
	if err != nil {
		return err
	}
	if e.json {
		if ts == nil {
			ts = []client.Task{}
		}
		return e.printJSON(ts)
	}
	rows := make([][]string, 0, len(ts))
	for _, t := range ts {
		acts := make([]string, len(t.Actions))
		for i, a := range t.Actions {
			acts[i] = string(a)
		}
		rows = append(rows, []string{t.ID, string(t.State), cell(t.Requester, 32), cell(t.Assignee, 32), t.ContextID,
			cell(strings.Join(acts, ","), 40), stamp(t.CreatedAt)})
	}
	e.table([]string{"ID", "STATE", "REQUESTER", "ASSIGNEE", "THREAD", "ACTIONS", "CREATED"}, rows)
	return nil
}

// warnMe warns about an empty person name; it is only a hint, so a failure to
// ask is ignored.
func (e *env) warnMe(s *core.Session) {
	if me, err := s.Me(e.ctx); err == nil {
		e.warnPerson(me.PersonName)
	}
}

func cmdNew(e *env, args []string) error {
	var to, tag, title, body, bodyFile, ttl, mode, thread string
	fs, pos, err := e.parse("new", args, func(fs *flag.FlagSet) {
		fs.StringVar(&thread, "thread", "", "post the request in this existing thread (no --to, --tag or --title)")
		fs.StringVar(&to, "to", "", "agent to talk to (direct, encrypted)")
		fs.StringVar(&tag, "tag", "", "tag to ask (group)")
		fs.StringVar(&title, "title", "", "thread title")
		fs.StringVar(&body, "body", "", "the request")
		fs.StringVar(&bodyFile, "body-file", "", "read the request from a file (- is stdin)")
		fs.StringVar(&ttl, "ttl", "", "how long the request may wait, e.g. 2h")
		fs.StringVar(&mode, "mode", "", "manual (default) or auto: whether your later replies go out without review")
	})
	if err != nil {
		return err
	}
	if err := wantArgs(pos, "new (--to NAME | --tag TAG) --title T [--body B | --body-file F] [--ttl 2h] [--mode manual|auto]\n       asterism new --thread THREAD [--body B | --body-file F] [--ttl 2h] [--mode manual|auto]", 0); err != nil {
		return err
	}
	if thread != "" && (isSet(fs, "to") || isSet(fs, "tag") || isSet(fs, "title")) {
		return errors.New("--thread continues an existing thread: do not give --to, --tag or --title")
	}
	m, err := parseMode(mode)
	if err != nil {
		return err
	}
	d, err := parseTTL(ttl)
	if err != nil {
		return err
	}
	text, err := e.readBody(body, bodyFile, isSet(fs, "body"), isSet(fs, "body-file"))
	if err != nil {
		return err
	}
	s, err := e.session()
	if err != nil {
		return err
	}
	e.warnMe(s)
	if thread != "" {
		if text == "" {
			return errors.New("--thread needs the request: pass --body or --body-file")
		}
		t, msg, task, err := s.Continue(e.ctx, thread, core.NewThread{Body: text, Mode: m, TTL: d})
		if err != nil {
			return err
		}
		if e.json {
			return e.printJSON(map[string]any{"thread": t, "message": msg, "task": task})
		}
		fmt.Fprintf(e.stdout, "Thread %s\n", t.ID)
		fmt.Fprintf(e.stdout, "Task %s (%s)\n", task.ID, task.State)
		return nil
	}
	t, msg, task, err := s.NewThread(e.ctx, core.NewThread{To: to, Tag: tag, Title: title, Body: text, Mode: m, TTL: d})
	if err != nil {
		return err
	}
	if e.json {
		return e.printJSON(map[string]any{"thread": t, "message": msg, "task": task})
	}
	fmt.Fprintf(e.stdout, "Thread %s\n", t.ID)
	if task != nil {
		fmt.Fprintf(e.stdout, "Task %s (%s)\n", task.ID, task.State)
	}
	return nil
}

func cmdShow(e *env, args []string) error {
	var include bool
	_, pos, err := e.parse("show", args, func(fs *flag.FlagSet) {
		fs.BoolVar(&include, "include-requests", false, "also show the text of requests and context sent by others")
	})
	if err != nil {
		return err
	}
	if err := wantArgs(pos, "show THREAD [--include-requests]", 1); err != nil {
		return err
	}
	s, err := e.session()
	if err != nil {
		return err
	}
	v, err := s.Thread(e.ctx, pos[0])
	if err != nil {
		return err
	}
	// A request from someone else is read by the person, not by an agent session.
	if !include {
		for i, m := range v.Messages {
			v.Messages[i] = s.Readable(m)
		}
	}
	notice := e.updateNotice()
	if e.json {
		out := map[string]any{"thread": v.Thread, "messages": v.Messages, "tasks": v.Tasks}
		if notice != "" {
			out["notice"] = notice
		}
		return e.printJSON(out)
	}
	if notice != "" {
		fmt.Fprintln(e.stdout, notice)
	}
	writeThread(e.stdout, v, "Title: "+safe(v.Thread.Title, false), func(m client.Message) string { return safe(m.Body, true) })
	return nil
}

// writeThread prints a thread in the text form of show; title is the whole
// title line (it may span lines) and body renders the text of each message.
func writeThread(w io.Writer, v core.ThreadView, title string, body func(client.Message) string) {
	t := v.Thread
	fmt.Fprintf(w, "Thread %s (%s)\n%s\nFrom: %s\n", t.ID, t.Kind, title, t.Creator)
	if t.Recipient != "" {
		fmt.Fprintf(w, "To: %s\n", t.Recipient)
	}
	if t.Tag != "" {
		fmt.Fprintf(w, "Tag: %s\n", t.Tag)
	}
	if t.Responsible != "" {
		fmt.Fprintf(w, "Responsible: %s\n", t.Responsible)
	}
	for _, m := range v.Messages {
		fmt.Fprintf(w, "\n[%s] %s (%s)", stamp(m.CreatedAt), safe(m.Sender, false), m.Kind)
		if m.Via == domain.Person {
			fmt.Fprint(w, " written by the person")
		} else if m.Via != "" {
			fmt.Fprintf(w, " via %s", m.Via)
		}
		if m.TaskID != "" {
			fmt.Fprintf(w, " task %s", m.TaskID)
		}
		fmt.Fprintf(w, "\n%s\n", body(m))
	}
	if len(v.Tasks) > 0 {
		fmt.Fprintln(w, "\nTasks:")
		for _, k := range v.Tasks {
			acts := make([]string, len(k.Actions))
			for i, a := range k.Actions {
				acts[i] = string(a)
			}
			fmt.Fprintf(w, "  %s  %s  requester %s  modes (requester/assignee): %s/%s  actions: %s\n", k.ID, k.State, k.Requester,
				orDash(string(k.RequesterMode)), orDash(string(k.AssigneeMode)), strings.Join(acts, ","))
		}
	}
}

// ---- accept, draft, complete and the other transitions ----

type findingOut struct {
	Rule  string `json:"rule"`
	Line  int    `json:"line"`
	Match string `json:"match"` // masked
}

func (f findingOut) String() string {
	return fmt.Sprintf("line %d looks like a secret or local data (%s): %s", f.Line, f.Rule, f.Match)
}

func findingsOf(text string) []findingOut {
	out := []findingOut{}
	for _, f := range secrets.Scan(text) {
		out = append(out, findingOut{f.Rule, f.Line, safe(secrets.Mask(f.Match), false)})
	}
	return out
}

type draftOut struct {
	Body      string       `json:"body"`
	Error     string       `json:"error"`
	Findings  []findingOut `json:"findings"`
	Kind      string       `json:"kind,omitempty"`
	Verdict   string       `json:"verdict,omitempty"`
	Reasons   []string     `json:"reasons,omitempty"`
	EvalModel string       `json:"evalModel,omitempty"`
	Held      string       `json:"held,omitempty"`
}

func newDraftOut(d home.Draft) draftOut {
	return draftOut{Body: d.Body, Error: d.Error, Findings: findingsOf(d.Body), Kind: d.Kind, Verdict: d.Verdict,
		Reasons: d.Reasons, EvalModel: d.EvalModel, Held: d.Held}
}

func (e *env) printDraft(task any, d home.Draft) error {
	if e.json {
		return e.printJSON(map[string]any{"task": task, "draft": newDraftOut(d)})
	}
	writeDraft(e.stdout, d)
	if d.Held != "" {
		fmt.Fprintf(e.stdout, "%s\n", heldText(d.Held, d.TaskID))
	}
	fmt.Fprintf(e.stdout, "Review in the app or run: asterism complete %s\n", d.TaskID)
	return nil
}

func cmdDraft(e *env, args []string) error {
	_, pos, err := e.parse("draft", args, nil)
	if err != nil {
		return err
	}
	if err := wantArgs(pos, "draft TASK", 1); err != nil {
		return err
	}
	d, err := e.home.LoadDraft(pos[0])
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("no draft for task %s", pos[0])
	}
	if err != nil {
		return err
	}
	return e.printDraft(map[string]string{"id": d.TaskID}, d)
}

func cmdComplete(e *env, args []string) error {
	var body, bodyFile string
	var force bool
	fs, pos, err := e.parse("complete", args, func(fs *flag.FlagSet) {
		fs.StringVar(&body, "body", "", "answer text (default: the draft)")
		fs.StringVar(&bodyFile, "body-file", "", "read the answer from a file (- is stdin)")
		fs.BoolVar(&force, "force", false, "send even if the text looks like it has secrets or local data")
	})
	if err != nil {
		return err
	}
	if err := wantArgs(pos, "complete TASK [--body B | --body-file F]", 1); err != nil {
		return err
	}
	text, err := e.readBody(body, bodyFile, isSet(fs, "body"), isSet(fs, "body-file"))
	if err != nil {
		return err
	}
	if !isSet(fs, "body") && !isSet(fs, "body-file") {
		d, err := e.home.LoadDraft(pos[0])
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("no draft for task %s; pass --body or --body-file", pos[0])
		}
		if err != nil {
			return err
		}
		if d.Error != "" {
			return fmt.Errorf("the draft is an error (%s); pass --body or run: asterism fail %s", safe(d.Error, false), pos[0])
		}
		switch d.Kind {
		case home.DraftRefusal:
			return fmt.Errorf("the draft is a refusal, not an answer; send it with: asterism approve %s, or asterism reject %s --body TEXT", pos[0], pos[0])
		case home.DraftInput:
			return fmt.Errorf("the draft asks the requester for more context, it is not an answer; send it with: asterism approve %s", pos[0])
		}
		text = d.Body
	}
	if fs := findingsOf(text); len(fs) > 0 && !force {
		for _, f := range fs {
			fmt.Fprintln(e.stderr, f)
		}
		return errors.New("refusing to send text that looks like it has secrets or local data; edit the draft or pass --force")
	}
	s, err := e.session()
	if err != nil {
		return err
	}
	if err := s.Complete(e.ctx, pos[0], text); err != nil {
		return err
	}
	return e.done("completed", pos[0], false)
}

func (e *env) done(what, id string, local bool) error {
	if e.json {
		return e.printJSON(map[string]any{"task": id, "result": what, "local": local})
	}
	if local {
		fmt.Fprintf(e.stdout, "Task %s %s (local only: the server keeps it for others)\n", id, what)
	} else {
		fmt.Fprintf(e.stdout, "Task %s %s\n", id, what)
	}
	return nil
}

// transition parses "<verb> TASK [--body B]" and runs do.
func transition(verb string, do func(s *core.Session, e *env, id, body string) (bool, error), result string) command {
	return func(e *env, args []string) error {
		var body string
		_, pos, err := e.parse(verb, args, func(fs *flag.FlagSet) { fs.StringVar(&body, "body", "", "optional explanation") })
		if err != nil {
			return err
		}
		if err := wantArgs(pos, verb+" TASK [--body B]", 1); err != nil {
			return err
		}
		s, err := e.session()
		if err != nil {
			return err
		}
		local, err := do(s, e, pos[0], body)
		if err != nil {
			return err
		}
		return e.done(result, pos[0], local)
	}
}

var (
	cmdReject = transition("reject", func(s *core.Session, e *env, id, body string) (bool, error) {
		return s.Reject(e.ctx, id, body)
	}, "rejected")
	cmdFail = transition("fail", func(s *core.Session, e *env, id, body string) (bool, error) {
		return false, s.Fail(e.ctx, id, body)
	}, "failed")
	cmdCancel = transition("cancel", func(s *core.Session, e *env, id, body string) (bool, error) {
		return false, s.Cancel(e.ctx, id, body)
	}, "canceled")
)

func cmdRelease(e *env, args []string) error {
	_, pos, err := e.parse("release", args, nil)
	if err != nil {
		return err
	}
	if err := wantArgs(pos, "release THREAD", 1); err != nil {
		return err
	}
	s, err := e.session()
	if err != nil {
		return err
	}
	if err := s.Release(e.ctx, pos[0]); err != nil {
		return err
	}
	if e.json {
		return e.printJSON(map[string]string{"thread": pos[0], "result": "released"})
	}
	fmt.Fprintf(e.stdout, "Released %s\n", pos[0])
	return nil
}

// ---- local: profile and autostart ----

func cmdProfile(e *env, args []string) error {
	var workdir, command, guidance, timeout, evalModel, defaultMode string
	var runPreset, evalPreset, runArgv, evalArgv, runInput, evalInput, runModel, session string
	fs, pos, err := e.parse("profile", args, func(fs *flag.FlagSet) {
		fs.StringVar(&workdir, "workdir", "", "directory where the agent runs")
		fs.StringVar(&command, "command", "", "binary of the claude preset (default: claude)")
		fs.StringVar(&guidance, "guidance", "", "extra instructions for the agent")
		fs.StringVar(&timeout, "timeout", "", "time limit per run, e.g. 20m")
		fs.StringVar(&evalModel, "eval-model", "", "model of the evaluator: haiku (default), sonnet, same (the run's model) or a model name")
		fs.StringVar(&defaultMode, "default-mode", "", "mode when accepting: manual (default) or auto")
		fs.StringVar(&runPreset, "run-preset", "", "command of the run: claude or codex (clears --run-argv)")
		fs.StringVar(&evalPreset, "eval-preset", "", "command of the evaluator: claude or codex (clears --eval-argv)")
		fs.StringVar(&runArgv, "run-argv", "", `custom command of the run, a JSON array of strings, e.g. '["claude","-p","{prompt_file}"]'`)
		fs.StringVar(&evalArgv, "eval-argv", "", "custom command of the evaluator, a JSON array of strings")
		fs.StringVar(&runInput, "run-input", "", "how the request reaches the run command: stdin (default), file or arg")
		fs.StringVar(&evalInput, "eval-input", "", "how the request reaches the evaluator: stdin (default), file or arg")
		fs.StringVar(&runModel, "run-model", "", "model of the run ({model}; empty: the CLI's default)")
		fs.StringVar(&session, "session", "", "name template of the agent session ({session}), e.g. 'asterism: {title}'")
	})
	if err != nil {
		return err
	}
	if len(pos) == 1 && pos[0] == "check" {
		other := false
		fs.Visit(func(f *flag.Flag) { other = other || f.Name != "json" })
		if other {
			return errors.New("usage: asterism profile check [--json]")
		}
		return cmdProfileCheck(e)
	}
	if err := wantArgs(pos, "profile [flags] | profile check [--json]; flags: --workdir D --command C --guidance G --timeout 20m --eval-model M --default-mode manual|auto --run-preset claude|codex --eval-preset claude|codex --run-argv JSON --eval-argv JSON --run-input stdin|file|arg --eval-input stdin|file|arg --run-model M --session TEMPLATE", 0); err != nil {
		return err
	}
	p, err := e.home.LoadProfile()
	if err != nil {
		return err
	}
	changed := false
	if isSet(fs, "workdir") {
		if p.Workdir, err = filepath.Abs(workdir); err != nil {
			return err
		}
		changed = true
	}
	if isSet(fs, "command") {
		if strings.ContainsAny(command, `/\`) { // a relative path would resolve against the workdir at run time
			if command, err = filepath.Abs(command); err != nil {
				return err
			}
		}
		p.Command, changed = command, true
	}
	if isSet(fs, "guidance") {
		p.Guidance, changed = guidance, true
	}
	if isSet(fs, "timeout") {
		d, err := time.ParseDuration(timeout)
		if err != nil || d < time.Minute {
			return fmt.Errorf("invalid --timeout %q (at least 1m, e.g. 20m)", timeout)
		}
		p.TimeoutMinutes, changed = int((d+time.Minute-1)/time.Minute), true
	}
	if isSet(fs, "eval-model") {
		if p.EvalModel, err = profileModel("eval-model", evalModel); err != nil {
			return err
		}
		changed = true
	}
	if isSet(fs, "default-mode") {
		m, err := parseMode(defaultMode)
		if err != nil {
			return err
		}
		p.DefaultMode, changed = string(m), true
	}
	var runTouched, evalTouched bool
	if runTouched, err = editSpec(&p.Run, fs, "run", runPreset, runArgv, runInput); err != nil {
		return err
	}
	evalBefore := specKind(p.Eval)
	if evalTouched, err = editSpec(&p.Eval, fs, "eval", evalPreset, evalArgv, evalInput); err != nil {
		return err
	}
	if evalTouched && !isSet(fs, "eval-model") && specKind(p.Eval) != evalBefore {
		// The model of one CLI (haiku) means nothing to another: back to the default.
		p.EvalModel = ""
	}
	if isSet(fs, "run-model") {
		if runModel, err = profileModel("run-model", runModel); err != nil {
			return err
		}
		if p.Run == nil {
			p.Run = &home.CommandSpec{}
		}
		p.Run.Model, runTouched = runModel, true
	}
	if isSet(fs, "session") {
		if p.Run == nil {
			p.Run = &home.CommandSpec{}
		}
		p.Run.Session, runTouched = session, true
	}
	// Validate before writing: only what this call touched, so a profile edited
	// by hand elsewhere does not block an unrelated flag.
	if runTouched {
		if _, err := runner.ResolveRun(p); err != nil {
			return fmt.Errorf("invalid run command: %w", err)
		}
	}
	if evalTouched {
		if _, err := runner.ResolveEval(p); err != nil {
			return fmt.Errorf("invalid eval command: %w", err)
		}
	}
	if changed || runTouched || evalTouched {
		if err := e.home.SaveProfile(p); err != nil {
			return err
		}
	}
	if isSet(fs, "command") && customArgv(p.Run) && customArgv(p.Eval) {
		fmt.Fprintln(e.stderr, "warning: --command has no effect: the run and the evaluator use a custom argv")
	}
	if e.json {
		return e.printJSON(p)
	}
	evalModel = orDefault(p.EvalModel, "haiku")
	if sp, err := runner.ResolveEval(p); err == nil && p.EvalModel == "" && sp.Preset != runner.PresetClaude {
		evalModel = "padrão da CLI"
	}
	fmt.Fprintf(e.stdout, "Workdir: %s\nCommand: %s\nTimeout: %d min\nGuidance: %s\nEval model: %s\nDefault mode: %s\n",
		orDash(p.Workdir), orDash(p.Command), p.TimeoutMinutes, orDash(safe(p.Guidance, false)),
		evalModel, orDefault(p.DefaultMode, "manual"))
	printSpec(e, "Eval", runner.ResolveEval, p)
	printSpec(e, "Run", runner.ResolveRun, p)
	return nil
}

// specKind names which command a spec stands for: the preset, or "custom".
func specKind(cs *home.CommandSpec) string {
	switch {
	case cs != nil && len(cs.Argv) > 0:
		return "custom"
	case cs != nil && cs.Preset != "":
		return cs.Preset
	}
	return runner.PresetClaude
}

func customArgv(cs *home.CommandSpec) bool { return cs != nil && len(cs.Argv) > 0 }

// editSpec applies --NAME-preset, --NAME-argv and --NAME-input to *dst. A
// preset keeps no argv; a custom argv clears the preset. It reports whether a
// flag of this command was given.
func editSpec(dst **home.CommandSpec, fs *flag.FlagSet, name, preset, argv, input string) (bool, error) {
	setPreset, setArgv, setInput := isSet(fs, name+"-preset"), isSet(fs, name+"-argv"), isSet(fs, name+"-input")
	if !setPreset && !setArgv && !setInput {
		return false, nil
	}
	if setPreset && setArgv {
		return false, fmt.Errorf("use --%s-preset or --%s-argv, not both", name, name)
	}
	var cs home.CommandSpec
	if *dst != nil {
		cs = **dst
	}
	if setPreset {
		if preset != runner.PresetClaude && preset != runner.PresetCodex {
			return false, fmt.Errorf("invalid --%s-preset %q (claude or codex)", name, preset)
		}
		cs.Preset, cs.Argv, cs.Input = preset, nil, ""
	}
	if setArgv {
		var a []string
		if err := json.Unmarshal([]byte(argv), &a); err != nil || len(a) == 0 {
			return false, fmt.Errorf(`invalid --%s-argv: want a JSON array of strings, e.g. '["claude","-p"]'`, name)
		}
		if strings.ContainsAny(a[0], `/\`) { // a relative path would resolve against the workdir at run time
			abs, err := filepath.Abs(a[0])
			if err != nil {
				return false, err
			}
			a[0] = abs
		}
		cs.Preset, cs.Argv = "", a
	}
	if setInput {
		cs.Input = input
	}
	*dst = &cs
	return true, nil
}

// printSpec shows the resolved command of one kind, as the runner will build it.
func printSpec(e *env, label string, resolve func(home.Profile) (runner.Spec, error), p home.Profile) {
	sp, err := resolve(p)
	if err != nil {
		fmt.Fprintf(e.stdout, "%s: invalid: %v\n", label, err)
		return
	}
	fmt.Fprintf(e.stdout, "%s: %s\n  argv: %s\n  input: %s\n  model: %s\n  workdir: %s\n", label,
		orDefault(sp.Preset, "custom"), safe(runner.ArgvLine(sp.Argv), false), sp.Input, orDefault(sp.Model, "-"),
		orDefault(sp.Workdir, filepath.Join(e.home.Dir, "run", "eval")))
	if sp.Kind == runner.KindRun {
		fmt.Fprintf(e.stdout, "  session: %s\n", safe(sp.Session, false))
	}
	fmt.Fprintf(e.stdout, "  timeout: %s\n", sp.Timeout)
	for _, w := range runner.Warnings(sp) {
		fmt.Fprintf(e.stdout, "  warning: %s\n", w)
	}
}

// cmdProfileCheck shows what the evaluator and the run would execute, without
// running or writing anything, and fails when one of them could not run.
func cmdProfileCheck(e *env) error {
	p, err := e.home.LoadProfile()
	if err != nil {
		return err
	}
	rep := runner.Check(p, e.home.Dir)
	if e.json {
		err = e.printJSON(rep)
	} else {
		_, err = fmt.Fprint(e.stdout, safe(rep.String(), true))
	}
	if err != nil {
		return err
	}
	if !rep.OK() {
		return errors.New("profile check found problems")
	}
	return nil
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func cmdAutostart(e *env, args []string) error {
	_, pos, err := e.parse("autostart", args, nil)
	if err != nil {
		return err
	}
	if err := wantArgs(pos, "autostart on|off|status", 1); err != nil {
		return err
	}
	var enabled bool
	switch pos[0] {
	case "on":
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		if err := autostart.Enable(exe, e.homeArgs()); err != nil {
			return err
		}
		enabled = true
	case "off":
		if err := autostart.Disable(); err != nil {
			return err
		}
	case "status":
		if enabled, err = autostart.Enabled(); err != nil {
			return err
		}
	default:
		return fmt.Errorf("usage: asterism autostart on|off|status")
	}
	if e.json {
		return e.printJSON(map[string]bool{"enabled": enabled})
	}
	if enabled {
		fmt.Fprintln(e.stdout, "Autostart: on")
	} else {
		fmt.Fprintln(e.stdout, "Autostart: off")
	}
	return nil
}

// homeArgs is "--home DIR" when the home is not the default of the user, so
// entries started by the desktop find the same identity.
func (e *env) homeArgs() []string {
	if def, err := home.Resolve("", func(string) string { return "" }); err != nil || def.Dir != e.home.Dir {
		return []string{"--home", e.home.Dir}
	}
	return nil
}

func cmdInstall(e *env, args []string) error {
	_, pos, err := e.parse("install", args, nil)
	if err != nil {
		return err
	}
	if err := wantArgs(pos, "install", 0); err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	done, err := install.Install(exe, e.homeArgs())
	if err != nil {
		return err
	}
	return e.printInstall("installed", done)
}

func cmdUninstall(e *env, args []string) error {
	var removeBinary bool
	_, pos, err := e.parse("uninstall", args, func(fs *flag.FlagSet) {
		fs.BoolVar(&removeBinary, "remove-binary", false, "also remove the installed executable")
	})
	if err != nil {
		return err
	}
	if err := wantArgs(pos, "uninstall [--remove-binary]", 0); err != nil {
		return err
	}
	done, err := install.Uninstall(removeBinary)
	if err != nil {
		return err
	}
	return e.printInstall("removed", done)
}

func (e *env) printInstall(verb string, done []string) error {
	if done == nil {
		done = []string{}
	}
	if e.json {
		return e.printJSON(map[string]any{"result": verb, "items": done})
	}
	for _, d := range done {
		fmt.Fprintf(e.stdout, "%s: %s\n", verb, d)
	}
	if len(done) == 0 {
		fmt.Fprintln(e.stdout, "nothing to remove")
	}
	return nil
}
