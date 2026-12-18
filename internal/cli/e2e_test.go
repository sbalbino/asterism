package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"asterism/internal/cli"
	"asterism/internal/client"
	"asterism/internal/client/clienttest"
	"asterism/internal/core"
	"asterism/internal/domain"
)

// TestMain makes the test binary act as the claude command when
// ASTERISM_FAKE_CLAUDE=1:
//   - a prompt that holds "asterism-eval" (the evaluator) gets ASTERISM_FAKE_VERDICT,
//     or a "seguro";
//   - ASTERISM_FAKE_EVAL_FAIL=text makes the evaluator fail, with text on stderr;
//   - ASTERISM_FAKE_LEAK=1 answers with a token;
//   - ASTERISM_FAKE_NEED_INPUT=1 answers with the marker and a question;
//   - otherwise it echoes the prompt it got on stdin;
//   - ASTERISM_FAKE_LOG is a file where each call leaves its arguments.
func TestMain(m *testing.M) {
	if os.Getenv("ASTERISM_FAKE_CLAUDE") == "1" {
		in, _ := io.ReadAll(os.Stdin)
		if f := os.Getenv("ASTERISM_FAKE_LOG"); f != "" { // one line per call
			if fh, err := os.OpenFile(f, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
				fmt.Fprintln(fh, strings.Join(os.Args[1:], " "))
				fh.Close()
			}
		}
		switch {
		case strings.Contains(string(in), "asterism-eval") && os.Getenv("ASTERISM_FAKE_EVAL_FAIL") != "":
			fmt.Fprint(os.Stderr, os.Getenv("ASTERISM_FAKE_EVAL_FAIL"))
			os.Exit(1)
		case strings.Contains(string(in), "asterism-eval"):
			v := os.Getenv("ASTERISM_FAKE_VERDICT")
			if v == "" {
				v = `{"verdict":"seguro","reasons":["ok"]}`
			}
			fmt.Print(v)
		case os.Getenv("ASTERISM_FAKE_LEAK") == "1":
			fmt.Printf("token = %s\n", "ghp_"+strings.Repeat("a", 36))
		case os.Getenv("ASTERISM_FAKE_NEED_INPUT") == "1":
			fmt.Print("ASTERISM-NEED-INPUT\nwhich branch?")
		default:
			fmt.Printf("fake-answer\n%s", in)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

type user struct {
	t    *testing.T
	home string
}

func (u user) run(args ...string) (string, error) {
	u.t.Helper()
	return u.runEnv(nil, args...)
}

// runEnv is run with environment variables for the command (the process's own
// environment is not read by the CLI).
func (u user) runEnv(env map[string]string, args ...string) (string, error) {
	u.t.Helper()
	var out, errb bytes.Buffer
	err := cli.Run(context.Background(), append([]string{"--home", u.home}, args...), func(k string) string { return env[k] },
		strings.NewReader(""), &out, &errb)
	return out.String(), err
}

// person is the person name the tests give an agent: "alice" -> "Alice".
func person(name string) string { return strings.ToUpper(name[:1]) + name[1:] }

func (u user) ok(args ...string) string {
	u.t.Helper()
	out, err := u.run(args...)
	if err != nil {
		u.t.Fatalf("asterism %v: %v\n%s", args, err, out)
	}
	return out
}

func (u user) js(v any, args ...string) {
	u.t.Helper()
	if err := json.Unmarshal([]byte(u.ok(append(args, "--json")...)), v); err != nil {
		u.t.Fatalf("asterism %v: bad JSON: %v", args, err)
	}
}

func TestE2E(t *testing.T) {
	addr, fp := clienttest.Start(t)
	mk := func(name, tags string) user {
		u := user{t, filepath.Join(t.TempDir(), name)}
		u.ok("register", "--server", addr, "--name", name, "--person-name", person(name), "--role", "dev "+name, "--tags", tags, "--fingerprint", fp)
		return u
	}
	alice, bob, carol := mk("alice", ""), mk("bob", "review"), mk("carol", "review")

	// agents
	var ags []client.Agent
	alice.js(&ags, "agents")
	if len(ags) != 3 {
		t.Fatalf("agents = %+v", ags)
	}
	alice.js(&ags, "agents", "--tag", "review")
	if len(ags) != 2 {
		t.Fatalf("agents --tag = %+v", ags)
	}
	if out := alice.ok("agents"); !strings.Contains(out, "NAME") || !strings.Contains(out, "PERSON") || !strings.Contains(out, "AGENT") || !strings.Contains(out, "Alice") {
		t.Errorf("agents table:\n%s", out)
	}
	var me client.Agent
	bob.js(&me, "me", "--role", "reviewer")
	if me.Role != "reviewer" {
		t.Fatalf("me = %+v", me)
	}

	// direct thread
	var nt struct {
		Thread client.Thread
		Task   client.Task
	}
	alice.js(&nt, "new", "--to", "bob", "--title", "direct title", "--body", "do the thing")
	if nt.Thread.Kind != domain.Direct || nt.Task.ID == "" {
		t.Fatalf("new = %+v", nt)
	}
	var ths []client.Thread
	bob.js(&ths, "threads")
	if len(ths) != 1 || ths[0].Title != "direct title" || !ths[0].Encrypted {
		t.Fatalf("bob threads = %+v", ths)
	}
	// carol cannot see it
	if _, err := carol.run("show", nt.Thread.ID); err == nil {
		t.Fatal("carol saw a direct thread")
	}

	// show hides the request unless asked, also with the flag after the id
	out := bob.ok("show", nt.Thread.ID)
	if strings.Contains(out, "do the thing") || !strings.Contains(out, "[request from alice: hidden from agents; to read it run: asterism show "+nt.Thread.ID+" --include-requests]") {
		t.Fatalf("show leaked the request:\n%s", out)
	}
	if !strings.Contains(bob.ok("show", nt.Thread.ID, "--include-requests"), "do the thing") {
		t.Fatal("--include-requests did not show the request")
	}
	if !strings.Contains(alice.ok("show", nt.Thread.ID), "do the thing") {
		t.Fatal("the requester must see their own request")
	}

	// accept needs a profile with a workdir
	if _, err := bob.run("accept", nt.Task.ID); err == nil {
		t.Fatal("accept without profile")
	}
	t.Setenv("ASTERISM_FAKE_CLAUDE", "1")
	bob.ok("profile", "--workdir", t.TempDir(), "--command", os.Args[0], "--timeout", "2m")
	var pr struct{ TimeoutMinutes int }
	bob.js(&pr, "profile")
	if pr.TimeoutMinutes != 2 {
		t.Fatalf("profile = %+v", pr)
	}
	var acc struct {
		Task  client.Task
		Draft struct {
			Body, Error string
			Findings    []any
		}
	}
	bob.js(&acc, "accept", nt.Task.ID)
	if acc.Task.State != domain.Working || !strings.Contains(acc.Draft.Body, "do the thing") || len(acc.Draft.Findings) != 0 {
		t.Fatalf("accept = %+v", acc)
	}
	var dr struct{ Draft struct{ Body string } }
	bob.js(&dr, "draft", nt.Task.ID)
	if dr.Draft.Body != acc.Draft.Body {
		t.Fatal("draft differs")
	}
	bob.ok("complete", nt.Task.ID)
	if _, err := bob.run("draft", nt.Task.ID); err == nil {
		t.Error("draft kept after complete")
	}
	if !strings.Contains(alice.ok("show", nt.Thread.ID), "fake-answer") {
		t.Fatal("alice does not see the answer")
	}
	// the server holds the response in armor
	idn, _ := core.Open(mustHome(t, alice.home))
	_, msgs, _, err := client.New(addr, fp, idn.ID.Token).Thread(context.Background(), nt.Thread.ID)
	if err != nil || !strings.HasPrefix(msgs[len(msgs)-1].Body, domain.ArmorPrefix) {
		t.Fatalf("response not armored: %v", err)
	}

	// group: bob claims, carol is told it is claimed
	var g struct {
		Thread client.Thread
		Task   client.Task
	}
	alice.js(&g, "new", "--tag", "review", "--title", "group", "--body", "please review")
	bob.ok("accept", g.Task.ID)
	var g2 struct{ Task client.Task }
	g2.Task = postRequest(t, alice, addr, fp, g.Thread.ID, "another")
	if _, err := carol.run("accept", g2.Task.ID); err == nil {
		t.Fatal("carol accepted a claimed thread") // no workdir yet: still an error
	}
	carol.ok("profile", "--workdir", t.TempDir(), "--command", os.Args[0])
	if _, err := carol.run("accept", g2.Task.ID); err == nil || !strings.Contains(err.Error(), "thread_claimed") {
		t.Fatalf("carol accept err = %v", err)
	}
	// alice cancels the second request; bob answers and releases
	alice.ok("cancel", g2.Task.ID, "--body", "never mind")
	bob.ok("complete", g.Task.ID, "--body", "looks good")
	bob.ok("release", g.Thread.ID)

	// local reject: no responsible agent
	g2.Task = postRequest(t, alice, addr, fp, g.Thread.ID, "third")
	out = carol.ok("reject", g2.Task.ID)
	if !strings.Contains(out, "local only") {
		t.Fatalf("reject = %q", out)
	}
	var tasks []client.Task
	carol.js(&tasks, "tasks", "--actionable")
	for _, k := range tasks {
		if k.ID == g2.Task.ID {
			t.Fatal("locally rejected task still listed")
		}
	}
	// server-side reject by the responsible agent (bob accepts, then rejects)
	bob.ok("accept", g2.Task.ID)
	bob.ok("reject", g2.Task.ID, "--body", "no")
	if _, err := bob.run("fail", g.Task.ID+"x"); err == nil {
		t.Fatal("fail on an unknown task succeeded")
	}
}

func TestSecretsBlockComplete(t *testing.T) {
	addr, fp := clienttest.Start(t)
	mk := func(name string) user {
		u := user{t, filepath.Join(t.TempDir(), name)}
		u.ok("register", "--server", addr, "--name", name, "--person-name", person(name), "--role", "dev", "--fingerprint", fp)
		return u
	}
	alice, bob := mk("alice"), mk("bob")
	var nt struct{ Task client.Task }
	alice.js(&nt, "new", "--to", "bob", "--title", "t", "--body", "b")
	t.Setenv("ASTERISM_FAKE_CLAUDE", "1")
	t.Setenv("ASTERISM_FAKE_LEAK", "1")
	bob.ok("profile", "--workdir", t.TempDir(), "--command", os.Args[0])
	out := bob.ok("accept", nt.Task.ID)
	if !strings.Contains(out, "github-token") || !strings.Contains(out, "ghp_…aaaa") || !strings.Contains(out, "held: manual") {
		t.Fatalf("accept output:\n%s", out)
	}
	if _, err := bob.run("complete", nt.Task.ID); err == nil {
		t.Fatal("complete sent a draft with a secret")
	}
	bob.ok("complete", nt.Task.ID, "--force")
}

func TestCancelFailAndErrors(t *testing.T) {
	addr, fp := clienttest.Start(t)
	other, otherFP := clienttest.Start(t)
	_ = otherFP
	alice := user{t, filepath.Join(t.TempDir(), "alice")}
	// wrong fingerprint, and a server whose certificate is not the expected one
	if _, err := alice.run("register", "--server", addr, "--name", "alice", "--person-name", "Alice", "--role", "dev", "--fingerprint", strings.Repeat("0", 64)); err == nil {
		t.Fatal("register with a wrong fingerprint")
	}
	if _, err := alice.run("register", "--server", addr, "--name", "alice", "--person-name", "Alice", "--role", "dev"); err == nil ||
		!strings.Contains(err.Error(), "--fingerprint") {
		t.Fatalf("register without confirmation: %v", err)
	}
	if _, err := os.Stat(filepath.Join(alice.home, "identity.json")); err == nil {
		t.Fatal("identity saved after a failed register")
	}
	if _, err := alice.run("me"); err == nil || !strings.Contains(err.Error(), "not registered") {
		t.Fatalf("me before register: %v", err)
	}
	alice.ok("register", "--server", addr, "--name", "alice", "--person-name", "Alice", "--role", "dev", "--yes")
	// the saved pin refuses another server
	idn, _ := core.Open(mustHome(t, alice.home))
	if _, err := client.New(other, fp, idn.ID.Token).Me(context.Background()); err == nil {
		t.Fatal("pin accepted another server")
	}

	bob := user{t, filepath.Join(t.TempDir(), "bob")}
	bob.ok("register", "--server", addr, "--name", "bob", "--person-name", "Bob", "--role", "dev", "--fingerprint", strings.ToUpper(fp))
	var nt struct{ Task client.Task }
	alice.js(&nt, "new", "--to", "bob", "--title", "t", "--body", "b", "--ttl", "2h")
	alice.ok("cancel", nt.Task.ID)
	var tasks []client.Task
	alice.js(&tasks, "tasks", "--state", "canceled")
	if len(tasks) != 1 {
		t.Fatalf("tasks = %+v", tasks)
	}
	if _, err := alice.run("tasks", "--state", "bogus"); err == nil {
		t.Error("bogus state accepted")
	}
	if _, err := alice.run("nope"); err == nil {
		t.Error("unknown command accepted")
	}
	if out := alice.ok("version"); strings.TrimSpace(out) == "" {
		t.Error("empty version")
	}
	// stdin body
	var out bytes.Buffer
	err := cli.Run(context.Background(), []string{"--home", alice.home, "new", "--to", "bob", "--title", "t2", "--body-file", "-"},
		func(string) string { return "" }, strings.NewReader("from stdin"), &out, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := alice.run("new", "--to", "bob", "--title", "t", "--body", "x", "--body-file", "-"); err == nil {
		t.Error("--body with --body-file accepted")
	}
}

func TestProfileCommandIsAbsolute(t *testing.T) {
	u := user{t, t.TempDir()}
	u.ok("profile", "--command", "./bin/agent")
	var p struct{ Command string }
	u.js(&p, "profile")
	if !filepath.IsAbs(p.Command) || !strings.HasSuffix(filepath.ToSlash(p.Command), "/bin/agent") {
		t.Fatalf("command = %q", p.Command)
	}
	u.ok("profile", "--command", "claude")
	u.js(&p, "profile")
	if p.Command != "claude" {
		t.Fatalf("bare command changed: %q", p.Command)
	}
}

func TestAutostartCommand(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux only")
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	u := user{t, t.TempDir()}
	if !strings.Contains(u.ok("autostart", "status"), "off") {
		t.Fatal("status should be off")
	}
	u.ok("autostart", "on")
	if !strings.Contains(u.ok("autostart", "status"), "on") {
		t.Fatal("status should be on")
	}
	b, err := os.ReadFile(filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "autostart", "asterism.desktop"))
	if err != nil || !strings.Contains(string(b), "--home") {
		t.Fatalf("desktop entry = %q %v", b, err)
	}
	u.ok("autostart", "off")
	if !strings.Contains(u.ok("autostart", "status"), "off") {
		t.Fatal("status should be off again")
	}
}

func TestInstallCommand(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux only")
	}
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_DATA_HOME", filepath.Join(root, "data"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	u := user{t, filepath.Join(root, "ahome")}
	out := u.ok("install")
	desk := filepath.Join(root, "data", "applications", "io.asterism.client.desktop")
	b, err := os.ReadFile(desk)
	if err != nil || !strings.Contains(string(b), "--home") || !strings.Contains(out, "installed") {
		t.Fatalf("install: %v\n%s\n%s", err, out, b)
	}
	if _, err := os.Stat(filepath.Join(root, ".local", "bin", "asterism")); err != nil {
		t.Fatal(err)
	}
	u.ok("uninstall", "--remove-binary")
	u.ok("uninstall")
	for _, p := range []string{desk, filepath.Join(root, ".local", "bin", "asterism")} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s still there", p)
		}
	}
}

type specJSON struct {
	Preset, Input, Model, Session string
	Argv                          []string
}

func TestProfileCommandSpecs(t *testing.T) {
	u := user{t, t.TempDir()}
	load := func() (p struct {
		Run, Eval specJSON
		EvalModel string
	}) {
		u.js(&p, "profile")
		return p
	}
	u.ok("profile", "--run-preset", "codex", "--run-model", "gpt-x", "--eval-preset", "claude", "--eval-model", "sonnet",
		"--session", "asterism: {title}")
	if p := load(); p.Run.Preset != "codex" || p.Run.Model != "gpt-x" || p.Run.Session != "asterism: {title}" || p.Run.Argv != nil ||
		p.Eval.Preset != "claude" || p.EvalModel != "sonnet" {
		t.Fatalf("profile = %+v", p)
	}
	out := u.ok("profile")
	for _, w := range []string{"Run: codex", "codex exec --sandbox read-only", "Eval: claude", "--model {model?}",
		"session: asterism: {title}", "warning: sem o bloqueio de leitura"} {
		if !strings.Contains(out, w) {
			t.Errorf("profile output lacks %q:\n%s", w, out)
		}
	}

	// a custom argv clears the preset; a preset clears the argv
	u.ok("profile", "--run-argv", `["./bin/agent","-p","{prompt_file}"]`, "--run-input", "file")
	if p := load(); p.Run.Preset != "" || len(p.Run.Argv) != 3 || !filepath.IsAbs(p.Run.Argv[0]) || p.Run.Input != "file" || p.Run.Model != "gpt-x" {
		t.Fatalf("custom = %+v", p.Run)
	}
	u.ok("profile", "--run-preset", "claude")
	if p := load(); p.Run.Preset != "claude" || p.Run.Argv != nil || p.Run.Input != "" {
		t.Fatalf("preset = %+v", p.Run)
	}

	// nothing invalid is written
	before, _ := os.ReadFile(filepath.Join(u.home, "profile.json"))
	for _, args := range [][]string{
		{"--run-argv", `["agent","{nada}"]`},
		{"--run-argv", `["agent","{prompt}"]`}, // stdin with {prompt}
		{"--run-argv", `["agent"]`, "--run-input", "arg"},
		{"--eval-argv", `["agent","{prompt_file}"]`},
		{"--run-argv", `not json`},
		{"--run-argv", `[]`},
		{"--run-argv", `["a"]`, "--run-preset", "claude"},
		{"--run-preset", "gemini"},
		{"--eval-preset", ""},
		{"--run-input", "pipe"},
		{"--run-model", "two words"},
		{"--session", "{system}"},
		{"--guidance", "x", "--session", "{prompt}"}, // an invalid flag blocks the valid one too
	} {
		if _, err := u.run(append([]string{"profile"}, args...)...); err == nil {
			t.Errorf("profile %q was accepted", args)
		}
	}
	if after, _ := os.ReadFile(filepath.Join(u.home, "profile.json")); string(after) != string(before) {
		t.Errorf("an invalid flag changed the profile:\n%s\n%s", before, after)
	}
}

func TestProfileCheck(t *testing.T) {
	t.Setenv("ASTERISM_FAKE_CLAUDE", "1")
	log := filepath.Join(t.TempDir(), "calls")
	t.Setenv("ASTERISM_FAKE_LOG", log)
	u := user{t, filepath.Join(t.TempDir(), "home")}
	work := t.TempDir()
	u.ok("profile", "--workdir", work, "--command", os.Args[0], "--run-model", "opus")
	out := u.ok("profile", "check")
	for _, w := range []string{"Análise\n", "Execução\n", "  binário: " + os.Args[0], "--model opus", "-n \"asterism: Pedido de exemplo — de exemplo (tsk_exemplo)\"",
		"--settings <arquivo temporário>", "<system: ", "  workdir: " + work, "  timeout: 20m0s"} {
		if !strings.Contains(out, w) {
			t.Errorf("check lacks %q:\n%s", w, out)
		}
	}
	var rep struct {
		Eval, Run struct {
			Kind, Binary, Workdir, Session string
			Argv, Env, Errors              []string
		}
	}
	u.js(&rep, "profile", "check")
	if rep.Run.Binary != os.Args[0] || rep.Run.Workdir != work || len(rep.Run.Argv) < 5 || rep.Eval.Kind != "eval" ||
		len(rep.Run.Errors) != 0 || rep.Run.Env[0] != "CLAUDE_CODE_ENTRYPOINT" {
		t.Errorf("json = %+v", rep)
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Errorf("profile check ran the command: %v", err)
	}
	if _, err := os.Stat(filepath.Join(u.home, "run")); !os.IsNotExist(err) {
		t.Errorf("profile check wrote to the home: %v", err)
	}

	// flags other than --json are not for check
	if _, err := u.run("profile", "check", "--timeout", "5m"); err == nil {
		t.Error("check with a flag was accepted")
	}

	// a missing binary, a missing workdir and an invalid profile.json fail with a code != 0
	u.ok("profile", "--command", "no-such-binary-xyz")
	if out, err := u.run("profile", "check"); err == nil || !strings.Contains(out, "erro: command \"no-such-binary-xyz\" not found") {
		t.Errorf("missing binary: %v\n%s", err, out)
	}
	if out, err := u.run("profile", "check", "--json"); err == nil || !strings.Contains(out, `"errors"`) {
		t.Errorf("missing binary (json): %v\n%s", err, out)
	}
	u.ok("profile", "--command", os.Args[0], "--workdir", filepath.Join(work, "nope"))
	if _, err := u.run("profile", "check"); err == nil {
		t.Error("missing workdir passed")
	}
	u.ok("profile", "--workdir", work)
	if err := os.WriteFile(filepath.Join(u.home, "profile.json"),
		[]byte(`{"workdir":"`+work+`","run":{"argv":["x","{nada}"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := u.run("profile", "check"); err == nil || !strings.Contains(out, "{nada}") {
		t.Errorf("invalid profile: %v\n%s", err, out)
	}
	if out := u.ok("profile", "--guidance", "g"); !strings.Contains(out, "Run: invalid") { // not blocked by an unrelated flag
		t.Errorf("profile output:\n%s", out)
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Errorf("the command ran: %v", err)
	}
}

// TestAcceptWithCustomCommands: a profile with run/eval of its own drives the
// evaluator and the run, with the system prompt at the start of the prompt
// because the argv has no {system}.
func TestAcceptWithCustomCommands(t *testing.T) {
	addr, fp := clienttest.Start(t)
	mk := func(name string) user {
		u := user{t, filepath.Join(t.TempDir(), name)}
		u.ok("register", "--server", addr, "--name", name, "--person-name", person(name), "--role", "dev", "--fingerprint", fp)
		return u
	}
	alice, bob := mk("alice"), mk("bob")
	t.Setenv("ASTERISM_FAKE_CLAUDE", "1")
	log := filepath.Join(t.TempDir(), "calls")
	t.Setenv("ASTERISM_FAKE_LOG", log)
	argv := func(extra ...string) string {
		b, _ := json.Marshal(append([]string{os.Args[0]}, extra...))
		return string(b)
	}
	bob.ok("profile", "--workdir", t.TempDir(), "--eval-argv", argv("--judge", "x", "{model?}"), "--run-argv", argv("--answer", "{session}"),
		"--eval-model", "same")
	var nt struct{ Task client.Task }
	alice.js(&nt, "new", "--to", "bob", "--title", "custom", "--body", "do the thing")
	var acc struct {
		Draft struct{ Body, Error string }
	}
	bob.js(&acc, "accept", nt.Task.ID)
	if acc.Draft.Error != "" || !strings.HasPrefix(acc.Draft.Body, "fake-answer\nYou answer a request a colleague sent through asterism.") ||
		!strings.Contains(acc.Draft.Body, "do the thing") {
		t.Fatalf("draft = %+v", acc.Draft)
	}
	calls, _ := os.ReadFile(log)
	if want := "--judge x\n--answer asterism: custom — de alice (" + nt.Task.ID + ")\n"; string(calls) != want {
		t.Errorf("calls = %q, want %q", calls, want)
	}
}

func TestProfileEvalModelFollowsThePreset(t *testing.T) {
	u := user{t, t.TempDir()}
	u.ok("profile", "--eval-model", "haiku")
	out := u.ok("profile", "--eval-preset", "codex")
	var p struct{ EvalModel string }
	u.js(&p, "profile")
	if p.EvalModel != "" || !strings.Contains(out, "Eval model: padrão da CLI") || strings.Contains(out, "--model=haiku") {
		t.Fatalf("eval model = %q\n%s", p.EvalModel, out)
	}
	// the same call may set the model of the new preset
	u.ok("profile", "--eval-preset", "claude", "--eval-model", "sonnet")
	// the same preset again keeps the model; a custom argv drops it
	u.ok("profile", "--eval-preset", "claude")
	u.js(&p, "profile")
	if p.EvalModel != "sonnet" {
		t.Fatalf("same preset lost the model: %q", p.EvalModel)
	}
	u.ok("profile", "--eval-argv", `["agent","-p"]`)
	var q map[string]any // the field is omitted when empty
	u.js(&q, "profile")
	if v, ok := q["evalModel"]; ok {
		t.Fatalf("custom argv kept the model: %q", v)
	}
}

func TestProfileCommandWarning(t *testing.T) {
	home := t.TempDir()
	run := func(args ...string) string {
		var out, errb bytes.Buffer
		if err := cli.Run(context.Background(), append([]string{"--home", home}, args...), func(string) string { return "" },
			strings.NewReader(""), &out, &errb); err != nil {
			t.Fatal(err)
		}
		return errb.String()
	}
	if got := run("profile", "--command", "/opt/claude"); got != "" {
		t.Errorf("warned without custom commands: %q", got)
	}
	run("profile", "--run-argv", `["a"]`, "--eval-argv", `["b"]`)
	if got := run("profile", "--command", "/opt/claude", "--json"); !strings.Contains(got, "--command has no effect") {
		t.Errorf("stderr = %q", got)
	}
	if got := run("profile", "--guidance", "g"); got != "" {
		t.Errorf("warned without --command: %q", got)
	}
}

// TestAcceptWithRunWorkdirOnly: run.workdir alone is enough to accept, as the docs say.
func TestAcceptWithRunWorkdirOnly(t *testing.T) {
	addr, fp := clienttest.Start(t)
	mk := func(name string) user {
		u := user{t, filepath.Join(t.TempDir(), name)}
		u.ok("register", "--server", addr, "--name", name, "--person-name", person(name), "--role", "dev", "--fingerprint", fp)
		return u
	}
	alice, bob := mk("alice"), mk("bob")
	t.Setenv("ASTERISM_FAKE_CLAUDE", "1")
	bob.ok("profile", "--command", os.Args[0])
	prof, _ := os.ReadFile(filepath.Join(bob.home, "profile.json"))
	var m map[string]any
	json.Unmarshal(prof, &m)
	m["run"] = map[string]any{"preset": "claude", "workdir": t.TempDir()}
	prof, _ = json.Marshal(m)
	os.WriteFile(filepath.Join(bob.home, "profile.json"), prof, 0o600)
	var nt struct{ Task client.Task }
	alice.js(&nt, "new", "--to", "bob", "--title", "t", "--body", "do the thing")
	var acc struct{ Draft struct{ Body, Error string } }
	bob.js(&acc, "accept", nt.Task.ID)
	if acc.Draft.Error != "" || !strings.Contains(acc.Draft.Body, "do the thing") {
		t.Fatalf("draft = %+v", acc.Draft)
	}
}

func TestHelpFlags(t *testing.T) {
	for _, args := range [][]string{{"-h"}, {"--help"}, {"help"}, {"--home", t.TempDir(), "-h"}} {
		var out, errb bytes.Buffer
		if err := cli.Run(context.Background(), args, func(string) string { return "" }, strings.NewReader(""), &out, &errb); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if !strings.Contains(out.String(), "commands: register") || !strings.Contains(out.String(), "--no-run") || errb.Len() != 0 {
			t.Errorf("%v: stdout %q stderr %q", args, out.String(), errb.String())
		}
	}
}
