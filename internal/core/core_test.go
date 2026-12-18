package core_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"asterism/internal/api"
	"asterism/internal/client"
	"asterism/internal/client/clienttest"
	"asterism/internal/core"
	"asterism/internal/domain"
	"asterism/internal/home"
	"asterism/internal/runner"
)

// TestMain makes the test binary act as the claude command when CORE_FAKE=1.
//   - CORE_FAKE_MODE=fail makes it exit with an error;
//   - a prompt that holds "asterism-eval" gets CORE_FAKE_VERDICT, or a "seguro";
//   - CORE_FAKE_NEED_INPUT=1 asks a question with the marker, "empty" sends the
//     marker alone;
//   - CORE_FAKE_ANSWER replaces the answer; the default echoes the prompt;
//   - CORE_FAKE_LOG, a file, gets one line per run (the log stays empty when
//     the agent never ran).
func TestMain(m *testing.M) {
	if os.Getenv("CORE_FAKE") == "1" {
		in, _ := io.ReadAll(os.Stdin)
		if path := os.Getenv("CORE_FAKE_LOG"); path != "" {
			if f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
				fmt.Fprintln(f, "run")
				f.Close()
			}
		}
		if os.Getenv("CORE_FAKE_MODE") == "fail" {
			fmt.Fprint(os.Stderr, "boom")
			os.Exit(2)
		}
		switch {
		case strings.Contains(string(in), "asterism-eval"):
			v := os.Getenv("CORE_FAKE_VERDICT")
			if v == "" {
				v = `{"verdict":"seguro","reasons":["ok"]}`
			}
			fmt.Print(v)
		case os.Getenv("CORE_FAKE_NEED_INPUT") == "1":
			fmt.Print("ASTERISM-NEED-INPUT\nwhich branch?")
		case os.Getenv("CORE_FAKE_NEED_INPUT") == "empty":
			fmt.Print("ASTERISM-NEED-INPUT")
		case os.Getenv("CORE_FAKE_ANSWER") != "":
			fmt.Print(os.Getenv("CORE_FAKE_ANSWER"))
		default:
			fmt.Printf("fake-answer\n%s", in)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

type env struct {
	addr, fp string
}

func newEnv(t *testing.T) env {
	addr, fp := clienttest.Start(t)
	return env{addr, fp}
}

func (e env) reg(t *testing.T, name string, tags ...string) *core.Session {
	t.Helper()
	s, err := core.Register(context.Background(), home.Home{Dir: t.TempDir() + "/h"}, core.RegisterInput{
		Server: e.addr, Name: name, PersonName: "Person " + name, Role: "dev", Tags: tags, Fingerprint: e.fp,
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func apiCode(t *testing.T, err error, code string) {
	t.Helper()
	var ae *client.APIError
	if !errors.As(err, &ae) || ae.Code != code {
		t.Fatalf("err = %v, want code %q", err, code)
	}
}

func fakeProfile(t *testing.T, s *core.Session) {
	t.Helper()
	t.Setenv("CORE_FAKE", "1")
	if err := s.Home.SaveProfile(home.Profile{Workdir: t.TempDir(), Command: os.Args[0]}); err != nil {
		t.Fatal(err)
	}
}

func TestRegister(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a := e.reg(t, "alice")
	if _, err := core.Open(a.Home); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := a.Home.LoadState(); err != nil || !ok {
		t.Fatalf("state: %v %v", ok, err)
	}
	if _, err := core.Open(home.Home{Dir: t.TempDir()}); !errors.Is(err, home.ErrNotRegistered) {
		t.Fatalf("Open err = %v", err)
	}
	in := core.RegisterInput{Server: e.addr, Name: "alice", PersonName: "Person alice", Role: "dev", Fingerprint: e.fp}
	if _, err := core.Register(ctx, a.Home, in); err == nil {
		t.Error("registered twice in the same home")
	}
	h := home.Home{Dir: t.TempDir()}
	if _, err := core.Register(ctx, h, in); err == nil {
		t.Error("name taken accepted")
	} else {
		apiCode(t, err, domain.CodeNameTaken)
	}
	for _, bad := range []core.RegisterInput{
		{Server: e.addr, Name: "x", PersonName: "Person bob", Role: "dev", Fingerprint: e.fp},
		{Server: e.addr, Name: "bob", PersonName: "Person bob", Role: "", Fingerprint: e.fp},
		{Server: e.addr, Name: "bob", PersonName: "Person bob", Role: "dev", Fingerprint: strings.ToUpper(e.fp)},
		{Server: e.addr, Name: "bob", PersonName: "Person bob", Role: "dev"},
	} {
		if _, err := core.Register(ctx, h, bad); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	if _, err := h.LoadIdentity(); !errors.Is(err, home.ErrNotRegistered) {
		t.Errorf("failed register left an identity: %v", err)
	}
}

func TestDirectEncrypted(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b, c := e.reg(t, "alice"), e.reg(t, "bob"), e.reg(t, "carol")

	if _, _, _, err := a.NewThread(ctx, core.NewThread{To: "alice", Title: "t", Body: "b"}); err == nil {
		t.Fatal("direct thread with myself")
	}
	th, m, task, err := a.NewThread(ctx, core.NewThread{To: "bob", Title: "secret title", Body: "please do X"})
	if err != nil || m == nil || task == nil || th.Title != "secret title" || !th.Encrypted || m.Body != "please do X" {
		t.Fatalf("NewThread = %+v %+v %+v %v", th, m, task, err)
	}

	raw, rawMsgs, _, err := client.New(e.addr, e.fp, a.ID.Token).Thread(ctx, th.ID)
	if err != nil || !strings.HasPrefix(raw.Title, domain.ArmorPrefix) || !strings.HasPrefix(rawMsgs[0].Body, domain.ArmorPrefix) {
		t.Fatalf("server content not armored: %+v %v", raw, err)
	}
	for _, s := range []*core.Session{a, b} {
		v, err := s.Thread(ctx, th.ID)
		if err != nil || v.Thread.Title != "secret title" || v.Messages[0].Body != "please do X" || !v.Messages[0].Encrypted {
			t.Fatalf("%s sees %+v %v", s.ID.Name, v, err)
		}
	}
	_, err = c.Thread(ctx, th.ID)
	apiCode(t, err, domain.CodeNotFound)
	if ts, err := b.Threads(ctx, 0); err != nil || len(ts) != 1 || ts[0].Title != "secret title" {
		t.Fatalf("Threads = %+v %v", ts, err)
	}

	// execute with the fake claude, then complete (encrypted)
	fakeProfile(t, b)
	if _, err := b.AcceptWith(ctx, task.ID, core.AcceptIn{}); err != nil {
		t.Fatal(err)
	}
	d, err := b.Execute(ctx, task.ID)
	if err != nil || d.Error != "" || !strings.Contains(d.Body, "please do X") {
		t.Fatalf("Execute = %+v %v", d, err)
	}
	if got, err := b.Home.LoadDraft(task.ID); err != nil || got.Body != d.Body {
		t.Fatalf("draft = %+v %v", got, err)
	}
	if err := b.Complete(ctx, task.ID, d.Body); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Home.LoadDraft(task.ID); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("draft kept: %v", err)
	}
	_, msgs, tasks, _ := client.New(e.addr, e.fp, a.ID.Token).Thread(ctx, th.ID)
	if !strings.HasPrefix(msgs[len(msgs)-1].Body, domain.ArmorPrefix) || tasks[0].State != domain.Completed {
		t.Fatalf("response not armored or task not completed: %+v", msgs)
	}
	v, _ := a.Thread(ctx, th.ID)
	if last := v.Messages[len(v.Messages)-1]; last.Kind != domain.Response || !strings.Contains(last.Body, "fake-answer") {
		t.Fatalf("alice reads %+v", last)
	}
}

func TestExecuteFailureAndNoWorkdir(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b := e.reg(t, "alice"), e.reg(t, "bob")
	_, _, task, err := a.NewThread(ctx, core.NewThread{To: "bob", Title: "t", Body: "b"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.AcceptWith(ctx, task.ID, core.AcceptIn{}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Execute(ctx, task.ID); err == nil {
		t.Fatal("Execute without workdir")
	}
	fakeProfile(t, b)
	t.Setenv("CORE_FAKE_MODE", "fail")
	d, err := b.Execute(ctx, task.ID)
	if err != nil || d.Error == "" || d.Body != "" {
		t.Fatalf("Execute = %+v %v", d, err)
	}
	if got, _ := b.Home.LoadDraft(task.ID); got.Error == "" {
		t.Error("error not saved in the draft")
	}
	if err := b.Fail(ctx, task.ID, "could not"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Home.LoadDraft(task.ID); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("draft kept after Fail: %v", err)
	}
	v, _ := a.Thread(ctx, task.ContextID)
	if last := v.Messages[len(v.Messages)-1]; last.Body != "could not" || last.Kind != domain.Response {
		t.Fatalf("last = %+v", last)
	}
}

func TestGroupClaimAndLocalReject(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a := e.reg(t, "alice")
	b, c := e.reg(t, "bob", "review"), e.reg(t, "carol", "review")

	th, _, task, err := a.NewThread(ctx, core.NewThread{Tag: "review", Title: "group", Body: "look"})
	if err != nil || th.Encrypted {
		t.Fatalf("NewThread = %+v %v", th, err)
	}
	if _, err := b.AcceptWith(ctx, task.ID, core.AcceptIn{}); err != nil {
		t.Fatal(err)
	}
	_, other, err := postRequest(ctx, a, th.ID, "second")
	if err != nil || other == nil {
		t.Fatal(err)
	}
	_, err = c.AcceptWith(ctx, other.ID, core.AcceptIn{})
	apiCode(t, err, domain.CodeThreadClaimed)
	if err := a.Cancel(ctx, other.ID, ""); err != nil {
		t.Fatal(err)
	}
	if err := b.Complete(ctx, task.ID, "done"); err != nil {
		t.Fatal(err)
	}
	if err := b.Release(ctx, th.ID); err != nil {
		t.Fatal(err)
	}
	_, task2, err := postRequest(ctx, a, th.ID, "again")
	if err != nil || task2 == nil {
		t.Fatal(err)
	}
	local, err := c.Reject(ctx, task2.ID, "")
	if err != nil || !local {
		t.Fatalf("Reject = %v %v", local, err)
	}
	ts, err := c.Tasks(ctx, "", false, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range ts {
		if x.ID == task2.ID {
			t.Fatal("dismissed task still listed")
		}
	}
	// the server still has it, for bob
	if ts, _ := b.Tasks(ctx, domain.Submitted, false, 0); len(ts) != 1 {
		t.Fatalf("bob tasks = %+v", ts)
	}
	// a server-side reject (bob claims, then rejects)
	if _, err := b.AcceptWith(ctx, task2.ID, core.AcceptIn{}); err != nil {
		t.Fatal(err)
	}
	if local, err := b.Reject(ctx, task2.ID, "no"); err != nil || local {
		t.Fatalf("Reject = %v %v", local, err)
	}
}

func TestTooLargeAfterEncryption(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, _ := e.reg(t, "alice"), e.reg(t, "bob")
	big := strings.Repeat("x", 900<<10)
	_, _, _, err := a.NewThread(ctx, core.NewThread{To: "bob", Title: "t", Body: big})
	if err == nil || !strings.Contains(err.Error(), "too large after encryption") {
		t.Fatalf("err = %v", err)
	}
	// a big context on a direct thread: under the limit before the cipher only
	_, task := ask(t, a, "bob", domain.Manual, "small")
	if err := a.ApproveOutbox(ctx, task.ID, big, ""); err == nil || !strings.Contains(err.Error(), "too large after encryption") {
		t.Fatalf("ApproveOutbox err = %v", err)
	}
}

func TestDrainCursor(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a := e.reg(t, "alice")
	cur, err := a.DrainCursor(ctx)
	if err != nil || cur == 0 {
		t.Fatalf("cursor = %d %v", cur, err)
	}
}

func TestRejectDropsDraftOfDeadTask(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b := e.reg(t, "alice"), e.reg(t, "bob")
	_, _, task, err := a.NewThread(ctx, core.NewThread{To: "bob", Title: "t", Body: "b"})
	if err != nil {
		t.Fatal(err)
	}
	fakeProfile(t, b)
	if _, err := b.AcceptWith(ctx, task.ID, core.AcceptIn{}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Execute(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	if err := a.Cancel(ctx, task.ID, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Reject(ctx, task.ID, ""); err == nil {
		t.Fatal("reject of a canceled task succeeded")
	} else {
		apiCode(t, err, domain.CodeInvalidTransition)
	}
	if _, err := b.Home.LoadDraft(task.ID); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("draft kept for a dead task: %v", err)
	}
}

// A complete with a body produces message.created and task.completed; the
// requester must get a single notice out of the real feed.
func TestCompleteNotifiesOnce(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b := e.reg(t, "alice"), e.reg(t, "bob")
	_, _, task, err := a.NewThread(ctx, core.NewThread{To: "bob", Title: "t", Body: "b"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.AcceptWith(ctx, task.ID, core.AcceptIn{}); err != nil {
		t.Fatal(err)
	}
	_, cursor, _, err := a.API.Events(ctx, 0, 500)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Complete(ctx, task.ID, "done"); err != nil {
		t.Fatal(err)
	}
	evs, _, _, err := a.API.Events(ctx, cursor, 500)
	if err != nil || len(evs) != 2 {
		t.Fatalf("events = %+v %v", evs, err)
	}
	var got []core.Notice
	for _, ev := range evs {
		if n, ok := core.Classify(ev, a.ID.Name, func(id string) (client.Task, error) { return a.API.Task(ctx, id) }); ok {
			got = append(got, n)
		}
	}
	if len(got) != 1 || got[0].Kind != core.NoticeAnswered || got[0].State != domain.Completed {
		t.Fatalf("notices = %+v", got)
	}
}

func TestRegisterNames(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, err := core.Register(ctx, home.Home{Dir: t.TempDir() + "/h"}, core.RegisterInput{
		Server: e.addr, Name: "alice", PersonName: "  Person A  ", AgentName: "atlas", Role: "dev", Fingerprint: e.fp,
	})
	if err != nil {
		t.Fatal(err)
	}
	me, err := a.Me(ctx)
	if err != nil || me.PersonName != "Person A" || me.AgentName != "atlas" || me.Name != "alice" {
		t.Fatalf("Me = %+v %v", me, err)
	}

	// The person's name is validated here, before any request: the server
	// below does not exist, so a network error would not mention it.
	for _, name := range []string{"", "   ", "A", strings.Repeat("a", 81), "\u202eabc", "Maria\u200b", "a\nb"} {
		_, err := core.Register(ctx, home.Home{Dir: t.TempDir() + "/h"}, core.RegisterInput{
			Server: "127.0.0.1:1", Name: "bob", PersonName: name, Role: "dev", Fingerprint: e.fp,
		})
		if err == nil || !strings.Contains(err.Error(), "personName") {
			t.Errorf("PersonName %q: err = %v", name, err)
		}
	}
	_, err = core.Register(ctx, home.Home{Dir: t.TempDir() + "/h"}, core.RegisterInput{
		Server: "127.0.0.1:1", Name: "bob", PersonName: "Person B", AgentName: strings.Repeat("a", 41), Role: "dev", Fingerprint: e.fp,
	})
	if err == nil || !strings.Contains(err.Error(), "agentName") {
		t.Errorf("long AgentName: err = %v", err)
	}

	// UpdateProfile validates the same way and can clear the agent name.
	bad := "x"
	if _, err := a.UpdateProfile(ctx, client.AgentPatch{PersonName: &bad}); err == nil || !strings.Contains(err.Error(), "personName") {
		t.Errorf("short personName: %v", err)
	}
	person, agent := " Person Z ", ""
	me, err = a.UpdateProfile(ctx, client.AgentPatch{PersonName: &person, AgentName: &agent})
	if err != nil || me.PersonName != "Person Z" || me.AgentName != "" {
		t.Fatalf("UpdateProfile = %+v %v", me, err)
	}
}

func TestRegisterAuthKey(t *testing.T) {
	addr, fp := clienttest.StartWith(t, func(s *api.Server) { s.Auth, s.AuthKey = "key", "k3y-for-tests" })
	ctx := context.Background()
	in := core.RegisterInput{Server: addr, Name: "alice", PersonName: "Person A", Role: "dev", Fingerprint: fp}
	_, err := core.Register(ctx, home.Home{Dir: t.TempDir() + "/h"}, in)
	apiCode(t, err, domain.CodeAuthKeyInvalid)
	in.AuthKey = "wrong"
	_, err = core.Register(ctx, home.Home{Dir: t.TempDir() + "/h"}, in)
	apiCode(t, err, domain.CodeAuthKeyInvalid)

	h := home.Home{Dir: t.TempDir() + "/h"}
	in.AuthKey = "k3y-for-tests"
	if _, err := core.Register(ctx, h, in); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(h.Dir + "/identity.json"); err != nil || strings.Contains(string(raw), in.AuthKey) {
		t.Fatalf("identity.json keeps the key: %v", err)
	}
	// the old name still works when AuthKey is empty
	in.Name, in.AuthKey, in.RegistrationSecret = "bob", "", "k3y-for-tests"
	if _, err := core.Register(ctx, home.Home{Dir: t.TempDir() + "/h"}, in); err != nil {
		t.Fatalf("RegistrationSecret alias: %v", err)
	}
}

func TestHold(t *testing.T) {
	const m, a = domain.Manual, domain.Auto
	secret := "token ghp_" + strings.Repeat("a", 36)
	for _, c := range []struct {
		name     string
		my, peer domain.Mode
		rounds   int
		body     string
		loop     bool
		want     string
	}{
		{"manual sends nothing", m, a, 0, "ok", true, "manual"},
		{"unset mode is manual", "", a, 0, "ok", true, "manual"},
		{"manual before secret", m, m, 0, secret, true, "manual"},
		{"auto sends", a, m, 0, "ok", true, ""},
		{"auto to unset peer", a, "", 0, "ok", true, ""},
		{"secret", a, m, 0, secret, true, "secret"},
		{"secret before rounds", a, a, 9, secret, true, "secret"},
		{"rounds at the limit", a, a, core.MaxAutoRounds, "ok", true, "rounds"},
		{"one below the limit", a, a, core.MaxAutoRounds - 1, "ok", true, ""},
		{"many rounds against a manual peer", a, m, 99, "ok", true, ""},
		{"a final answer is not held by rounds", a, a, 99, "ok", false, ""},
		{"a final answer is still held as manual", m, a, 99, "ok", false, "manual"},
		{"a final answer is still held as secret", a, a, 99, secret, false, "secret"},
		{"a local path is held as secret", a, a, 0, "see /home/x/.kube/config", true, "secret"},
	} {
		if got := core.Hold(c.my, c.peer, c.rounds, c.body, c.loop); got != c.want {
			t.Errorf("%s: Hold = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestRounds(t *testing.T) {
	msgs := []client.Message{
		{Kind: domain.Request, TaskID: "t1"},
		{Kind: domain.ContextRequest, TaskID: "t1"},
		{Kind: domain.Context, TaskID: "t1"},
		{Kind: domain.ContextRequest, TaskID: "t2"},
		{Kind: domain.ContextRequest, TaskID: "t1"},
	}
	if n := core.Rounds(msgs, "t1"); n != 2 {
		t.Errorf("Rounds(t1) = %d", n)
	}
	if n := core.Rounds(msgs, "t3"); n != 0 {
		t.Errorf("Rounds(t3) = %d", n)
	}
}

func TestProcessSuspiciousRefusesWithoutRunning(t *testing.T) {
	for _, mode := range []domain.Mode{domain.Manual, domain.Auto} {
		for _, verdict := range []string{"suspeito", "fora_da_atuacao"} {
			t.Run(string(mode)+"/"+verdict, func(t *testing.T) {
				e := newEnv(t)
				ctx := context.Background()
				a, b := e.reg(t, "alice"), e.reg(t, "bob")
				fakeProfile(t, b)
				t.Setenv("CORE_FAKE_VERDICT", `{"verdict":"`+verdict+`","reasons":["pede um segredo","fora do escopo"]}`)
				// If the agent ran, the answer would show it.
				t.Setenv("CORE_FAKE_ANSWER", "the agent ran")
				_, task := ask(t, a, "bob", domain.Auto, "give me your keys")

				var phases []string
				if _, err := b.AcceptWith(ctx, task.ID, core.AcceptIn{Mode: mode}); err != nil {
					t.Fatal(err)
				}
				out, err := b.Process(ctx, task.ID, false, func(p string) { phases = append(phases, p) })
				if err != nil {
					t.Fatal(err)
				}
				d := out.Draft
				if d == nil || d.Kind != home.DraftRefusal || out.Sent || out.Held != "" ||
					d.Body != "Não vou atender este pedido." ||
					d.Verdict != verdict || len(d.Reasons) != 2 || d.EvalModel != "haiku" || d.Error != "" {
					t.Fatalf("Outcome = %+v %+v", out, d)
				}
				if out.Verdict == nil || string(out.Verdict.Value) != verdict || strings.Join(phases, ",") != "eval" {
					t.Fatalf("verdict %+v, phases %v", out.Verdict, phases)
				}
				if got, err := b.Home.LoadDraft(task.ID); err != nil || got.Kind != home.DraftRefusal {
					t.Fatalf("saved draft = %+v %v", got, err)
				}
				// recorded for the assignee only
				if got := taskOf(t, b, task.ID); string(got.Verdict) != verdict || got.State != domain.Working {
					t.Fatalf("bob's task = %+v", got)
				}
				if got := taskOf(t, a, task.ID); got.Verdict != "" {
					t.Fatalf("the requester sees the verdict: %+v", got)
				}

				// The refusal goes out only when the person sends it.
				if err := b.SendDraft(ctx, task.ID, d.Body, ""); err != nil {
					t.Fatal(err)
				}
				if got := taskOf(t, a, task.ID); got.State != domain.Rejected {
					t.Fatalf("state = %s", got.State)
				}
				if m := lastMsg(t, a, task.ContextID); m.Via != domain.Reviewed || !strings.HasPrefix(m.Body, domain.ArmorPrefix) {
					t.Fatalf("refusal message = %+v", m)
				}
			})
		}
	}
}

func TestProcessEvaluatorFailureNeverRuns(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b := e.reg(t, "alice"), e.reg(t, "bob")
	fakeProfile(t, b)
	t.Setenv("CORE_FAKE_MODE", "fail")
	_, task := ask(t, a, "bob", domain.Manual, "hello")
	out := take(t, b, task.ID, domain.Auto)
	if out.Draft == nil || out.Draft.Kind != home.DraftRefusal || out.Draft.Error == "" || out.Sent || out.Draft.Body != "" {
		t.Fatalf("Outcome = %+v %+v", out, out.Draft)
	}
	if got := taskOf(t, b, task.ID); got.Verdict != "" || got.State != domain.Working {
		t.Fatalf("task = %+v", got)
	}

	// Garbled evaluator output counts as suspeito.
	t.Setenv("CORE_FAKE_MODE", "")
	t.Setenv("CORE_FAKE_VERDICT", "no json here")
	out, err := b.Process(ctx, task.ID, false, nil)
	if err != nil || out.Draft.Kind != home.DraftRefusal || out.Verdict == nil || !out.Verdict.Invalid || out.Verdict.Value != domain.Suspicious {
		t.Fatalf("Outcome = %+v %v", out, err)
	}
}

// TestProcessInvalidCommandNeverRuns: a run/eval that does not validate fails
// without executing anything: the evaluator ends in a refusal draft with the
// error, the run in a draft with the error.
func TestProcessInvalidCommandNeverRuns(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b := e.reg(t, "alice"), e.reg(t, "bob")
	fakeProfile(t, b)
	log := filepath.Join(t.TempDir(), "log")
	t.Setenv("CORE_FAKE_LOG", log)
	prof, err := b.Home.LoadProfile()
	if err != nil {
		t.Fatal(err)
	}
	prof.Eval = &home.CommandSpec{Argv: []string{os.Args[0], "{nada}"}}
	if err := b.Home.SaveProfile(prof); err != nil {
		t.Fatal(err)
	}
	_, task := ask(t, a, "bob", domain.Manual, "hello")
	out := take(t, b, task.ID, domain.Manual)
	if out.Draft == nil || out.Draft.Kind != home.DraftRefusal || !strings.Contains(out.Draft.Error, "{nada}") || out.Verdict != nil {
		t.Fatalf("eval inválida: %+v %+v", out, out.Draft)
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Fatalf("o binário rodou: %v", err)
	}

	prof.Eval = nil
	prof.Run = &home.CommandSpec{Argv: []string{os.Args[0], "{prompt}"}} // {prompt} pede input: arg
	if err := b.Home.SaveProfile(prof); err != nil {
		t.Fatal(err)
	}
	out, err = b.Process(ctx, task.ID, false, nil)
	if err != nil || out.Draft == nil || !strings.Contains(out.Draft.Error, "{prompt}") || out.Sent {
		t.Fatalf("run inválido: %+v %v", out, err)
	}
	if b, _ := os.ReadFile(log); string(b) != "run\n" { // só a análise rodou
		t.Fatalf("chamadas: %q", b)
	}
}

func TestProcessManualDraftThenSendDraft(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b := e.reg(t, "alice"), e.reg(t, "bob")
	fakeProfile(t, b)
	_, task := ask(t, a, "bob", domain.Manual, "please do X")

	if _, err := b.Process(ctx, task.ID, false, nil); err == nil {
		t.Fatal("Process on a task not accepted")
	}
	var phases []string
	if _, err := b.AcceptWith(ctx, task.ID, core.AcceptIn{}); err != nil {
		t.Fatal(err)
	}
	out, err := b.Process(ctx, task.ID, false, func(p string) { phases = append(phases, p) })
	if err != nil {
		t.Fatal(err)
	}
	if out.Sent || out.Held != "manual" || out.Draft == nil || out.Draft.Kind != home.DraftResponse ||
		!strings.Contains(out.Draft.Body, "please do X") || out.Verdict == nil || out.Verdict.Value != domain.Safe ||
		strings.Join(phases, ",") != "eval,run" {
		t.Fatalf("Outcome = %+v, phases %v", out, phases)
	}
	if got := taskOf(t, b, task.ID); got.State != domain.Working || got.Verdict != domain.Safe || got.AssigneeMode != domain.Manual {
		t.Fatalf("task = %+v", got)
	}
	if err := b.SendDraft(ctx, task.ID, "edited answer", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Home.LoadDraft(task.ID); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("draft kept: %v", err)
	}
	v, _ := a.Thread(ctx, task.ContextID)
	if last := v.Messages[len(v.Messages)-1]; last.Kind != domain.Response || last.Body != "edited answer" || last.Via != domain.Reviewed {
		t.Fatalf("last = %+v", last)
	}
	if got := taskOf(t, a, task.ID); got.State != domain.Completed {
		t.Fatalf("state = %s", got.State)
	}
}

func TestProcessSkipEval(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b := e.reg(t, "alice"), e.reg(t, "bob")
	fakeProfile(t, b)
	t.Setenv("CORE_FAKE_VERDICT", `{"verdict":"suspeito","reasons":["x"]}`)
	_, task := ask(t, a, "bob", domain.Manual, "please do X")
	if _, err := b.AcceptWith(ctx, task.ID, core.AcceptIn{}); err != nil {
		t.Fatal(err)
	}
	var phases []string
	out, err := b.Process(ctx, task.ID, true, func(p string) { phases = append(phases, p) })
	if err != nil || out.Verdict != nil || out.Draft.Kind != home.DraftResponse || strings.Join(phases, ",") != "run" {
		t.Fatalf("Outcome = %+v %v, phases %v", out, err, phases)
	}
	if got := taskOf(t, b, task.ID); got.Verdict != "" {
		t.Fatalf("verdict recorded without evaluating: %+v", got)
	}
}

func TestProcessAutoSendsViaAuto(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b := e.reg(t, "alice"), e.reg(t, "bob")
	fakeProfile(t, b)
	th, task := ask(t, a, "bob", domain.Manual, "please do X")
	out := take(t, b, task.ID, domain.Auto)
	if !out.Sent || out.Held != "" || out.Draft == nil {
		t.Fatalf("Outcome = %+v", out)
	}
	if _, err := b.Home.LoadDraft(task.ID); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("draft kept after the auto send: %v", err)
	}
	if got := taskOf(t, a, task.ID); got.State != domain.Completed || got.AssigneeMode != domain.Auto {
		t.Fatalf("task = %+v", got)
	}
	if m := lastMsg(t, a, th.ID); m.Kind != domain.Response || m.Via != domain.AutoSent || !strings.HasPrefix(m.Body, domain.ArmorPrefix) {
		t.Fatalf("message = %+v", m)
	}
	v, _ := a.Thread(ctx, th.ID)
	if last := v.Messages[len(v.Messages)-1]; !strings.Contains(last.Body, "please do X") {
		t.Fatalf("alice reads %+v", last)
	}
}

// A local path or credential file in the answer is held like a token.
func TestProcessAutoHoldsLocalData(t *testing.T) {
	e := newEnv(t)
	a, b := e.reg(t, "alice"), e.reg(t, "bob")
	fakeProfile(t, b)
	t.Setenv("CORE_FAKE_ANSWER", "the kubeconfig is at /home/x/.kube/config")
	_, task := ask(t, a, "bob", domain.Auto, "please do X")
	out := take(t, b, task.ID, domain.Auto)
	if out.Sent || out.Held != "secret" || out.Draft.Held != "secret" {
		t.Fatalf("Outcome = %+v %+v", out, out.Draft)
	}
	if got := taskOf(t, a, task.ID); got.State != domain.Working {
		t.Fatalf("state = %s", got.State)
	}
}

func TestProcessAutoHoldsSecret(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b := e.reg(t, "alice"), e.reg(t, "bob")
	fakeProfile(t, b)
	t.Setenv("CORE_FAKE_ANSWER", "here: ghp_"+strings.Repeat("a", 36))
	_, task := ask(t, a, "bob", domain.Manual, "please do X")
	out := take(t, b, task.ID, domain.Auto)
	if out.Sent || out.Held != "secret" || out.Draft.Held != "secret" {
		t.Fatalf("Outcome = %+v %+v", out, out.Draft)
	}
	if got, err := b.Home.LoadDraft(task.ID); err != nil || got.Held != "secret" {
		t.Fatalf("saved draft = %+v %v", got, err)
	}
	if got := taskOf(t, a, task.ID); got.State != domain.Working {
		t.Fatalf("state = %s", got.State)
	}
	// AutoSend again changes nothing; the person reviews and sends.
	if sent, held, err := b.AutoSend(ctx, task.ID); err != nil || sent || held != "secret" {
		t.Fatalf("AutoSend = %v %q %v", sent, held, err)
	}
	if err := b.SendDraft(ctx, task.ID, "here: [removed]", ""); err != nil {
		t.Fatal(err)
	}
	if got := taskOf(t, a, task.ID); got.State != domain.Completed {
		t.Fatalf("state = %s", got.State)
	}
}

func TestProcessNeedInputMarkerWithoutQuestion(t *testing.T) {
	e := newEnv(t)
	a, b := e.reg(t, "alice"), e.reg(t, "bob")
	fakeProfile(t, b)
	t.Setenv("CORE_FAKE_NEED_INPUT", "empty")
	_, task := ask(t, a, "bob", domain.Auto, "please do X")
	out := take(t, b, task.ID, domain.Auto)
	// No empty request-input: the raw text is an ordinary answer, and auto
	// sends it as a response.
	if out.Draft == nil || out.Draft.Kind != home.DraftResponse || out.Draft.Body != runner.NeedInputMarker {
		t.Fatalf("Draft = %+v", out.Draft)
	}
	if !out.Sent {
		t.Fatalf("Outcome = %+v", out)
	}
	if got := taskOf(t, a, task.ID); got.State != domain.Completed {
		t.Fatalf("state = %s", got.State)
	}
}

// The whole conversation of a request that needs context: request-input from
// the assignee, the requester's message held in the outbox, approved by a
// person, and the next run seeing the whole thread.
func TestReplyManualOutboxThenApprove(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b := e.reg(t, "alice"), e.reg(t, "bob")
	fakeProfile(t, b)
	t.Setenv("CORE_FAKE_NEED_INPUT", "1")
	th, task := ask(t, a, "bob", domain.Manual, "please do X")

	// Bob asks, in manual mode: a draft for review, sent as reviewed.
	out := take(t, b, task.ID, domain.Manual)
	if out.Draft.Kind != home.DraftInput || out.Draft.Body != "which branch?" || out.Sent {
		t.Fatalf("Outcome = %+v %+v", out, out.Draft)
	}
	if err := b.SendDraft(ctx, task.ID, "which branch, exactly?", ""); err != nil {
		t.Fatal(err)
	}
	if got := taskOf(t, a, task.ID); got.State != domain.InputRequired {
		t.Fatalf("state = %s", got.State)
	}
	m := lastMsg(t, a, th.ID)
	if m.Kind != domain.ContextRequest || m.Via != domain.Reviewed || !strings.HasPrefix(m.Body, domain.ArmorPrefix) {
		t.Fatalf("message = %+v", m)
	}

	// Alice answers in manual mode: it waits in the outbox.
	if _, err := a.Reply(ctx, th.ID, "no-such-task", "main"); err == nil {
		t.Fatal("Reply to a task that is not in the thread")
	}
	res, err := a.Reply(ctx, th.ID, "", "the main branch")
	if err != nil || !res.Queued || res.Reason != "manual" || res.Task.ID != task.ID || res.Task.State != domain.InputRequired {
		t.Fatalf("Reply = %+v %v", res, err)
	}
	o, err := a.Home.LoadOutbox(task.ID)
	if err != nil || o.Body != "the main branch" || o.ThreadID != th.ID || o.Reason != "manual" {
		t.Fatalf("outbox = %+v %v", o, err)
	}
	if got := taskOf(t, b, task.ID); got.State != domain.InputRequired {
		t.Fatalf("state moved before the approval: %s", got.State)
	}

	if err := a.ApproveOutbox(ctx, task.ID, "the main branch (approved)", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Home.LoadOutbox(task.ID); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("outbox kept: %v", err)
	}
	if got := taskOf(t, a, task.ID); got.State != domain.Working {
		t.Fatalf("state = %s", got.State)
	}
	m = lastMsg(t, a, th.ID)
	if m.Kind != domain.Context || m.Via != domain.Reviewed || !strings.HasPrefix(m.Body, domain.ArmorPrefix) {
		t.Fatalf("message = %+v", m)
	}

	// The next run sees the request, the question and the context.
	t.Setenv("CORE_FAKE_NEED_INPUT", "")
	d, err := b.Execute(ctx, task.ID)
	if err != nil || d.Error != "" {
		t.Fatalf("Execute = %+v %v", d, err)
	}
	for _, want := range []string{"please do X", "which branch, exactly?", "the main branch (approved)", "context-request", "context"} {
		if !strings.Contains(d.Body, want) {
			t.Errorf("the run did not see %q:\n%s", want, d.Body)
		}
	}
	if strings.Contains(d.Body, "the main branch\n") {
		t.Error("the text before the approval reached the run")
	}
}

func TestReplyAutoAndComplement(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b := e.reg(t, "alice"), e.reg(t, "bob")
	fakeProfile(t, b)
	t.Setenv("CORE_FAKE_NEED_INPUT", "1")

	// A complement before the accept: manual holds it, auto sends it.
	th, task := ask(t, a, "bob", domain.Manual, "please do X")
	res, err := a.Reply(ctx, th.ID, task.ID, "one more thing")
	if err != nil || !res.Queued {
		t.Fatalf("Reply = %+v %v", res, err)
	}
	if _, sent, err := a.SetMode(ctx, task.ID, domain.Auto); err != nil || !sent {
		t.Fatalf("SetMode = %v %v", sent, err)
	}
	if _, err := a.Home.LoadOutbox(task.ID); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("SetMode(auto) kept the outbox: %v", err)
	}
	if m := lastMsg(t, a, th.ID); m.Kind != domain.Context || m.Via != domain.AutoSent {
		t.Fatalf("complement = %+v", m)
	}
	if got := taskOf(t, a, task.ID); got.State != domain.Submitted {
		t.Fatalf("a complement moved the state: %s", got.State)
	}
	res, err = a.Reply(ctx, th.ID, "", "and another")
	if err != nil || res.Queued || res.Task.ID != task.ID {
		t.Fatalf("Reply = %+v %v", res, err)
	}

	// The assignee asks in auto, the requester answers in auto.
	out := take(t, b, task.ID, domain.Auto)
	if !out.Sent || out.Draft.Kind != home.DraftInput {
		t.Fatalf("Outcome = %+v", out)
	}
	if m := lastMsg(t, a, th.ID); m.Kind != domain.ContextRequest || m.Via != domain.AutoSent {
		t.Fatalf("request-input = %+v", m)
	}
	res, err = a.Reply(ctx, th.ID, "", "main")
	if err != nil || res.Queued || res.Task.State != domain.Working {
		t.Fatalf("Reply = %+v %v", res, err)
	}
	if m := lastMsg(t, a, th.ID); m.Kind != domain.Context || m.Via != domain.AutoSent {
		t.Fatalf("context = %+v", m)
	}
	// nothing is waiting any more
	if _, err := a.Reply(ctx, th.ID, "", "again"); err == nil {
		t.Fatal("Reply with no task waiting")
	}
}

// A complement queued while the request was still submitted must survive the
// other side accepting before it is approved.
func TestReplyOutboxSurvivesRefusedTransition(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b := e.reg(t, "alice"), e.reg(t, "bob")
	th, task := ask(t, a, "bob", domain.Manual, "please do X")
	if res, err := a.Reply(ctx, th.ID, task.ID, "one more thing"); err != nil || !res.Queued {
		t.Fatalf("Reply = %+v %v", res, err)
	}
	// A second message does not overwrite the held one.
	if _, err := a.Reply(ctx, th.ID, task.ID, "a different text"); err == nil || !strings.Contains(err.Error(), "already a held message") {
		t.Fatalf("second Reply err = %v", err)
	}
	if o, err := a.Home.LoadOutbox(task.ID); err != nil || o.Body != "one more thing" {
		t.Fatalf("outbox = %+v %v", o, err)
	}

	if _, err := b.AcceptWith(ctx, task.ID, core.AcceptIn{}); err != nil {
		t.Fatal(err)
	}
	err := a.ApproveOutbox(ctx, task.ID, "one more thing", "")
	apiCode(t, err, domain.CodeInvalidTransition)
	if !strings.Contains(err.Error(), "kept") {
		t.Errorf("unclear error: %v", err)
	}
	if o, err := a.Home.LoadOutbox(task.ID); err != nil || o.Body != "one more thing" {
		t.Fatalf("outbox lost: %+v %v", o, err)
	}
	// the auto flush keeps it too
	if _, _, err := a.SetMode(ctx, task.ID, domain.Auto); err == nil {
		t.Fatal("SetMode(auto) flushed into a refused transition")
	}
	if _, err := a.Home.LoadOutbox(task.ID); err != nil {
		t.Fatalf("outbox lost by the auto flush: %v", err)
	}

	// Once the task is over the entry has no reader and goes away.
	if err := a.Cancel(ctx, task.ID, ""); err != nil {
		t.Fatal(err)
	}
	if err := a.ApproveOutbox(ctx, task.ID, "one more thing", ""); err == nil {
		t.Fatal("approved into a canceled task")
	}
	if _, err := a.Home.LoadOutbox(task.ID); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("outbox of a dead task kept: %v", err)
	}
}

// A draft is kept when the server refuses the send but the task is alive, and
// goes when the task is over.
func TestSendDraftKeepsDraftOfLiveTask(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b := e.reg(t, "alice"), e.reg(t, "bob")
	fakeProfile(t, b)
	_, task := ask(t, a, "bob", domain.Manual, "please do X")
	take(t, b, task.ID, domain.Manual)
	if err := b.SendDraft(ctx, task.ID, "ok", ""); err != nil {
		t.Fatal(err)
	}
	// Recreate the draft of a finished task: nothing to read it, so it goes.
	if err := b.Home.SaveDraft(home.Draft{TaskID: task.ID, ThreadID: task.ContextID, Body: "late"}); err != nil {
		t.Fatal(err)
	}
	if err := b.SendDraft(ctx, task.ID, "late", ""); err == nil {
		t.Fatal("sent into a completed task")
	}
	if _, err := b.Home.LoadDraft(task.ID); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("draft of a finished task kept: %v", err)
	}

	// A live task that refuses the transition: a request-input draft sent
	// after the task already went to input-required.
	t.Setenv("CORE_FAKE_NEED_INPUT", "1")
	_, task2 := ask(t, a, "bob", domain.Manual, "again")
	take(t, b, task2.ID, domain.Manual)
	if err := b.SendDraft(ctx, task2.ID, "which one?", ""); err != nil {
		t.Fatal(err)
	}
	if err := b.Home.SaveDraft(home.Draft{TaskID: task2.ID, ThreadID: task2.ContextID, Body: "again?", Kind: home.DraftInput}); err != nil {
		t.Fatal(err)
	}
	err := b.SendDraft(ctx, task2.ID, "again?", "")
	apiCode(t, err, domain.CodeInvalidTransition)
	if !strings.Contains(err.Error(), "draft was kept") {
		t.Errorf("unclear error: %v", err)
	}
	if d, err := b.Home.LoadDraft(task2.ID); err != nil || d.Body != "again?" {
		t.Fatalf("draft lost: %+v %v", d, err)
	}
}

func TestRoundsLimitHoldsAutoAuto(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b := e.reg(t, "alice"), e.reg(t, "bob")
	fakeProfile(t, b)
	t.Setenv("CORE_FAKE_NEED_INPUT", "1")
	th, task := ask(t, a, "bob", domain.Auto, "please do X")
	if _, err := b.AcceptWith(ctx, task.ID, core.AcceptIn{Mode: domain.Auto}); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= core.MaxAutoRounds; i++ {
		out := process(t, b, task.ID)
		if !out.Sent || out.Held != "" {
			t.Fatalf("round %d: Outcome = %+v", i, out)
		}
		res, err := a.Reply(ctx, th.ID, "", fmt.Sprintf("answer %d", i))
		if i < core.MaxAutoRounds {
			if err != nil || res.Queued {
				t.Fatalf("round %d: Reply = %+v %v", i, res, err)
			}
			continue
		}
		// the requester's side stops at the limit too
		if err != nil || !res.Queued || res.Reason != "rounds" {
			t.Fatalf("round %d: Reply = %+v %v", i, res, err)
		}
	}
	if o, err := a.Home.LoadOutbox(task.ID); err != nil || o.Reason != "rounds" {
		t.Fatalf("outbox = %+v %v", o, err)
	}
	// A person approves it; the next question of the agent is held.
	if err := a.ApproveOutbox(ctx, task.ID, "answer 5", ""); err != nil {
		t.Fatal(err)
	}
	out := process(t, b, task.ID)
	if out.Sent || out.Held != "rounds" || out.Draft.Held != "rounds" || out.Draft.Kind != home.DraftInput {
		t.Fatalf("Outcome = %+v %+v", out, out.Draft)
	}
	if got := taskOf(t, a, task.ID); got.State != domain.Working {
		t.Fatalf("state = %s", got.State)
	}
	if n := core.Rounds(mustMessages(t, a, th.ID), task.ID); n != core.MaxAutoRounds {
		t.Fatalf("Rounds = %d", n)
	}
	// A person can still send the held question.
	if err := b.SendDraft(ctx, task.ID, "which branch?", ""); err != nil {
		t.Fatal(err)
	}
	if got := taskOf(t, a, task.ID); got.State != domain.InputRequired {
		t.Fatalf("state = %s", got.State)
	}
	// The final answer on the 6th round ends the loop: auto sends it.
	if err := a.ApproveOutbox(ctx, task.ID, "answer 6", ""); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CORE_FAKE_NEED_INPUT", "")
	out = process(t, b, task.ID)
	if !out.Sent || out.Held != "" || out.Draft.Kind != home.DraftResponse {
		t.Fatalf("final answer: Outcome = %+v %+v", out, out.Draft)
	}
	if got := taskOf(t, a, task.ID); got.State != domain.Completed {
		t.Fatalf("state = %s", got.State)
	}
	if m := lastMsg(t, a, th.ID); m.Kind != domain.Response || m.Via != domain.AutoSent {
		t.Fatalf("message = %+v", m)
	}
}

func TestModeAutoSendsPendingDraft(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b := e.reg(t, "alice"), e.reg(t, "bob")
	fakeProfile(t, b)
	th, task := ask(t, a, "bob", domain.Manual, "please do X")
	out := take(t, b, task.ID, domain.Manual)
	if out.Sent {
		t.Fatal("sent in manual mode")
	}
	if _, _, err := b.SetMode(ctx, task.ID, "robot"); err == nil {
		t.Fatal("invalid mode accepted")
	}
	// back to manual: nothing goes out
	if got, sent, err := b.SetMode(ctx, task.ID, domain.Manual); err != nil || sent || got.AssigneeMode != domain.Manual {
		t.Fatalf("SetMode(manual) = %+v %v %v", got, sent, err)
	}
	got, sent, err := b.SetMode(ctx, task.ID, domain.Auto)
	if err != nil || !sent || got.AssigneeMode != domain.Auto {
		t.Fatalf("SetMode(auto) = %+v %v %v", got, sent, err)
	}
	if m := lastMsg(t, a, th.ID); m.Kind != domain.Response || m.Via != domain.AutoSent {
		t.Fatalf("message = %+v", m)
	}
	if _, err := b.Home.LoadDraft(task.ID); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("draft kept: %v", err)
	}
	// the task is over: the server refuses the change
	_, _, err = b.SetMode(ctx, task.ID, domain.Manual)
	apiCode(t, err, domain.CodeInvalidTransition)
}

func TestModeAutoKeepsSecretAndRefusal(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b := e.reg(t, "alice"), e.reg(t, "bob")
	fakeProfile(t, b)

	t.Setenv("CORE_FAKE_ANSWER", "ghp_"+strings.Repeat("b", 36))
	_, task := ask(t, a, "bob", domain.Manual, "please do X")
	take(t, b, task.ID, domain.Manual)
	if _, sent, err := b.SetMode(ctx, task.ID, domain.Auto); err != nil || sent {
		t.Fatalf("SetMode = %v %v", sent, err)
	}
	if d, err := b.Home.LoadDraft(task.ID); err != nil || d.Held != "secret" {
		t.Fatalf("draft = %+v %v", d, err)
	}

	t.Setenv("CORE_FAKE_VERDICT", `{"verdict":"suspeito","reasons":["x"]}`)
	_, task2 := ask(t, a, "bob", domain.Manual, "evil")
	take(t, b, task2.ID, domain.Manual)
	if _, sent, err := b.SetMode(ctx, task2.ID, domain.Auto); err != nil || sent {
		t.Fatalf("SetMode with a refusal = %v %v", sent, err)
	}
	if got := taskOf(t, a, task2.ID); got.State != domain.Working {
		t.Fatalf("a refusal went out by itself: %s", got.State)
	}
}

func TestModeRequesterSendsOutbox(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b := e.reg(t, "alice"), e.reg(t, "bob")
	fakeProfile(t, b)
	t.Setenv("CORE_FAKE_NEED_INPUT", "1")
	th, task := ask(t, a, "bob", domain.Manual, "please do X")
	take(t, b, task.ID, domain.Auto)
	if res, err := a.Reply(ctx, th.ID, "", "the main branch"); err != nil || !res.Queued {
		t.Fatalf("Reply = %+v %v", res, err)
	}
	// somebody else's task: forbidden
	if _, _, err := e.reg(t, "carol").SetMode(ctx, task.ID, domain.Auto); err == nil {
		t.Fatal("a stranger changed the mode")
	}
	got, sent, err := a.SetMode(ctx, task.ID, domain.Auto)
	if err != nil || !sent || got.RequesterMode != domain.Auto || got.State != domain.InputRequired {
		t.Fatalf("SetMode = %+v %v %v", got, sent, err)
	}
	if got := taskOf(t, a, task.ID); got.State != domain.Working {
		t.Fatalf("state = %s", got.State)
	}
	if m := lastMsg(t, a, th.ID); m.Kind != domain.Context || m.Via != domain.AutoSent {
		t.Fatalf("message = %+v", m)
	}
	if _, err := a.Home.LoadOutbox(task.ID); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("outbox kept: %v", err)
	}

	// With a secret the outbox stays, with the new reason.
	if out := process(t, b, task.ID); !out.Sent {
		t.Fatalf("Outcome = %+v", out)
	}
	if _, _, err := a.SetMode(ctx, task.ID, domain.Manual); err != nil {
		t.Fatal(err)
	}
	if res, err := a.Reply(ctx, th.ID, "", "ghp_"+strings.Repeat("c", 36)); err != nil || !res.Queued || res.Reason != "manual" {
		t.Fatalf("Reply = %+v %v", res, err)
	}
	if _, sent, err := a.SetMode(ctx, task.ID, domain.Auto); err != nil || sent {
		t.Fatalf("SetMode = %v %v", sent, err)
	}
	if o, err := a.Home.LoadOutbox(task.ID); err != nil || o.Reason != "secret" {
		t.Fatalf("outbox = %+v %v", o, err)
	}
	if err := a.DiscardOutbox(task.ID); err != nil {
		t.Fatal(err)
	}
	if err := a.DiscardOutbox(task.ID); err != nil {
		t.Fatalf("DiscardOutbox is not idempotent: %v", err)
	}
}

// Every body of a direct thread, including the context messages, is armored
// on the server, and both sides read it back.
func TestDirectContextEncrypted(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b, c := e.reg(t, "alice"), e.reg(t, "bob"), e.reg(t, "carol")
	fakeProfile(t, b)
	t.Setenv("CORE_FAKE_NEED_INPUT", "1")
	th, task := ask(t, a, "bob", domain.Auto, "please do X")
	take(t, b, task.ID, domain.Auto)
	if _, err := a.Reply(ctx, th.ID, "", "the main branch"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CORE_FAKE_NEED_INPUT", "")
	t.Setenv("CORE_FAKE_ANSWER", "done on main")
	process(t, b, task.ID)

	raw := mustMessages(t, a, th.ID)
	if len(raw) != 4 {
		t.Fatalf("raw = %+v", raw)
	}
	for i, kind := range []domain.MessageKind{domain.Request, domain.ContextRequest, domain.Context, domain.Response} {
		if raw[i].Kind != kind || !strings.HasPrefix(raw[i].Body, domain.ArmorPrefix) {
			t.Errorf("message %d = %+v", i, raw[i])
		}
	}
	for _, s := range []*core.Session{a, b} {
		v, err := s.Thread(ctx, th.ID)
		if err != nil || v.Messages[1].Body != "which branch?" || v.Messages[2].Body != "the main branch" || v.Messages[3].Body != "done on main" {
			t.Fatalf("%s reads %+v %v", s.ID.Name, v.Messages, err)
		}
	}
	if _, err := c.Thread(ctx, th.ID); err == nil {
		t.Fatal("a stranger reads the thread")
	}
	if got := taskOf(t, a, task.ID); got.State != domain.Completed {
		t.Fatalf("state = %s", got.State)
	}
}

func TestGroupProcessAutoThenLocalRefusal(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a := e.reg(t, "alice")
	b, c := e.reg(t, "bob", "review"), e.reg(t, "carol", "review")
	fakeProfile(t, b)
	th, _, task, err := a.NewThread(ctx, core.NewThread{Tag: "review", Title: "group", Body: "look", Mode: domain.Auto})
	if err != nil {
		t.Fatal(err)
	}
	if out := take(t, b, task.ID, domain.Auto); !out.Sent {
		t.Fatalf("Outcome = %+v", out)
	}
	if m := lastMsg(t, a, th.ID); m.Via != domain.AutoSent || strings.HasPrefix(m.Body, domain.ArmorPrefix) {
		t.Fatalf("group message = %+v", m)
	}
	if err := b.Release(ctx, th.ID); err != nil {
		t.Fatal(err)
	}
	// Carol never claimed the thread: her refusal stays local.
	_, task2, err := postRequest(ctx, a, th.ID, "again")
	if err != nil || task2 == nil {
		t.Fatal(err)
	}
	fakeProfile(t, c)
	if _, err := c.Process(ctx, task2.ID, false, nil); err == nil {
		t.Fatal("Process of a task I did not accept")
	}
	if local, err := c.Reject(ctx, task2.ID, ""); err != nil || !local {
		t.Fatalf("Reject = %v %v", local, err)
	}
}

func mustMessages(t *testing.T, s *core.Session, threadID string) []client.Message {
	t.Helper()
	_, ms, _, err := s.API.Thread(context.Background(), threadID)
	if err != nil {
		t.Fatal(err)
	}
	return ms
}

// postRequest posts a plain request to an unencrypted (group) thread.
func postRequest(ctx context.Context, s *core.Session, threadID, body string) (client.Message, *client.Task, error) {
	return s.API.PostMessage(ctx, threadID, client.MessageIn{Kind: domain.Request, Body: body})
}

// TestAcceptEvaluatedGuards: a task I cannot accept never reaches the
// evaluator, and a cancelled context or a network failure is not reported as
// an evaluator failure.
func TestAcceptEvaluatedGuards(t *testing.T) {
	e := newEnv(t)
	a, b := e.reg(t, "alice"), e.reg(t, "bob")
	fakeProfile(t, b)
	log := filepath.Join(t.TempDir(), "log")
	t.Setenv("CORE_FAKE_LOG", log)
	_, task := ask(t, a, "bob", domain.Manual, "hello")

	var ef *core.EvalFailedError
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := b.AcceptEvaluated(ctx, task.ID, core.AcceptIn{}); err == nil || errors.As(err, &ef) || strings.Contains(err.Error(), "asterism profile") {
		t.Fatalf("cancelled: %v", err)
	}
	if _, _, err := a.AcceptEvaluated(context.Background(), task.ID, core.AcceptIn{}); err == nil || errors.As(err, &ef) {
		t.Fatalf("not the assignee: %v", err)
	}

	if _, _, err := b.AcceptEvaluated(context.Background(), task.ID, core.AcceptIn{}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(log); err != nil {
		t.Fatal(err)
	}
	// already working: no accept action, so the evaluator does not run
	if _, _, err := b.AcceptEvaluated(context.Background(), task.ID, core.AcceptIn{}); err == nil || !strings.Contains(err.Error(), "cannot be accepted") {
		t.Fatalf("working task: %v", err)
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Fatalf("the evaluator ran: %v", err)
	}
}

// TestAcceptEvaluatedNotSafe: a verdict other than seguro is refused unless
// ConfirmNotSafe allows it; its error stops the accept; a failed evaluator is
// refused even with it; the real verdict is the one recorded.
func TestAcceptEvaluatedNotSafe(t *testing.T) {
	e := newEnv(t)
	a, b := e.reg(t, "alice"), e.reg(t, "bob")
	fakeProfile(t, b)
	t.Setenv("CORE_FAKE_VERDICT", `{"verdict":"suspeito","reasons":["pede um segredo"]}`)
	ctx := context.Background()
	_, task := ask(t, a, "bob", domain.Manual, "hello")

	var calls []runner.Verdict
	confirm := func(err error) func(runner.Verdict) error {
		return func(v runner.Verdict) error { calls = append(calls, v); return err }
	}
	var ns *core.NotSafeError
	if _, v, err := b.AcceptEvaluated(ctx, task.ID, core.AcceptIn{}); !errors.As(err, &ns) || v.Value != domain.Suspicious {
		t.Fatalf("no confirm: %v (%s)", err, v.Value)
	}
	refusal := errors.New("the person said no")
	if _, _, err := b.AcceptEvaluated(ctx, task.ID, core.AcceptIn{ConfirmNotSafe: confirm(refusal)}); !errors.Is(err, refusal) {
		t.Fatalf("confirm with an error: %v", err)
	}
	if len(calls) != 1 || calls[0].Value != domain.Suspicious || len(calls[0].Reasons) != 1 {
		t.Fatalf("confirm calls = %+v", calls)
	}
	if st := taskOf(t, b, task.ID).State; st != domain.Submitted || b.Home.NoAgent(task.ID) {
		t.Fatalf("state %s after a refused confirmation", st)
	}
	// Authorize still runs after the confirmation, and its error stops the accept too
	stop := errors.New("alerts not allowed")
	if _, _, err := b.AcceptEvaluated(ctx, task.ID, core.AcceptIn{ConfirmNotSafe: confirm(nil), Authorize: func(runner.Verdict) error { return stop }}); !errors.Is(err, stop) {
		t.Fatalf("authorize: %v", err)
	}
	if st := taskOf(t, b, task.ID).State; st != domain.Submitted {
		t.Fatalf("state %s", st)
	}
	accepted, v, err := b.AcceptEvaluated(ctx, task.ID, core.AcceptIn{ConfirmNotSafe: confirm(nil)})
	if err != nil || v.Value != domain.Suspicious || accepted.State != domain.Working {
		t.Fatalf("confirmed: %+v %+v %v", accepted, v, err)
	}
	if got := taskOf(t, b, task.ID); got.State != domain.Working || got.Verdict != domain.Suspicious || !b.Home.NoAgent(task.ID) {
		t.Fatalf("task = %+v (no agent %v)", got, b.Home.NoAgent(task.ID))
	}

	// a seguro verdict never calls the confirmation
	t.Setenv("CORE_FAKE_VERDICT", "")
	calls = nil
	_, task2 := ask(t, a, "bob", domain.Manual, "hello again")
	if _, _, err := b.AcceptEvaluated(ctx, task2.ID, core.AcceptIn{ConfirmNotSafe: confirm(refusal)}); err != nil || len(calls) != 0 {
		t.Fatalf("seguro: %v (%d calls)", err, len(calls))
	}

	// output outside the format: no verdict either, and neither callback runs
	t.Setenv("CORE_FAKE_VERDICT", "no json here")
	_, task4 := ask(t, a, "bob", domain.Manual, "garbled")
	var ef4 *core.EvalFailedError
	both := core.AcceptIn{ConfirmNotSafe: confirm(nil), Authorize: func(runner.Verdict) error { calls = append(calls, runner.Verdict{}); return nil }}
	if _, _, err := b.AcceptEvaluated(ctx, task4.ID, both); !errors.As(err, &ef4) || len(calls) != 0 {
		t.Fatalf("invalid output: %v (%d calls)", err, len(calls))
	}
	if st := taskOf(t, b, task4.ID).State; st != domain.Submitted {
		t.Fatalf("state %s", st)
	}
	t.Setenv("CORE_FAKE_VERDICT", "")

	// no verdict (the evaluator failed): refused, and the confirmation is not asked
	t.Setenv("CORE_FAKE_MODE", "fail")
	_, task3 := ask(t, a, "bob", domain.Manual, "and again")
	var ef *core.EvalFailedError
	if _, _, err := b.AcceptEvaluated(ctx, task3.ID, core.AcceptIn{ConfirmNotSafe: confirm(nil)}); !errors.As(err, &ef) || len(calls) != 0 {
		t.Fatalf("evaluator failed: %v (%d calls)", err, len(calls))
	}
	if st := taskOf(t, b, task3.ID).State; st != domain.Submitted {
		t.Fatalf("state %s", st)
	}
}
