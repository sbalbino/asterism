package core_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"asterism/internal/core"
	"asterism/internal/domain"
	"asterism/internal/home"
)

// fakeLog points the fake claude at a log file and returns its path.
func fakeLog(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "fake.log")
	t.Setenv("CORE_FAKE_LOG", p)
	return p
}

// ranAgent says whether the fake claude ran (its log has a line).
func ranAgent(t *testing.T, log string) bool {
	t.Helper()
	b, err := os.ReadFile(log)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return len(b) > 0
}

const secretText = "o token é ghp_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func TestNewThreadVia(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b := e.reg(t, "alice"), e.reg(t, "bob")
	if _, _, _, err := a.NewThread(ctx, core.NewThread{To: "bob", Title: "t", Body: "olá", Via: "robot"}); err == nil {
		t.Fatal("via inválido aceito")
	}
	th, m, task, err := a.NewThread(ctx, core.NewThread{To: "bob", Title: "t", Body: "olá", Via: domain.Person})
	if err != nil || task == nil || m == nil || m.Via != domain.Person {
		t.Fatalf("NewThread = %+v %v %v", m, task, err)
	}
	// o texto continua cifrado no servidor e legível para os dois lados
	if raw := lastMsg(t, a, th.ID); !strings.HasPrefix(raw.Body, domain.ArmorPrefix) || raw.Via != domain.Person {
		t.Fatalf("mensagem crua = %+v", raw)
	}
	v, err := b.Thread(ctx, th.ID)
	if err != nil || v.Messages[0].Body != "olá" || v.Messages[0].Via != domain.Person {
		t.Fatalf("Thread = %+v %v", v.Messages, err)
	}
}

func TestRespondMyselfFromSubmittedDoesNotRunTheAgent(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b := e.reg(t, "alice"), e.reg(t, "bob")
	fakeProfile(t, b)
	log := fakeLog(t)
	th, task := ask(t, a, "bob", domain.Manual, "please do X")

	if err := b.RespondMyself(ctx, task.ID, "", 0, 0); err == nil {
		t.Fatal("texto vazio aceito")
	}
	if err := b.RespondMyself(ctx, task.ID, "eu mesmo respondo", 0, 0); err != nil {
		t.Fatal(err)
	}
	if got := taskOf(t, a, task.ID); got.State != domain.Completed || got.Assignee != "bob" {
		t.Fatalf("task = %+v", got)
	}
	raw := lastMsg(t, a, th.ID)
	if raw.Kind != domain.Response || raw.Via != domain.Person || !strings.HasPrefix(raw.Body, domain.ArmorPrefix) {
		t.Fatalf("mensagem crua = %+v", raw)
	}
	v, _ := a.Thread(ctx, th.ID)
	if last := v.Messages[len(v.Messages)-1]; last.Body != "eu mesmo respondo" {
		t.Fatalf("última = %+v", last)
	}
	if ranAgent(t, log) {
		t.Error("o agente rodou")
	}
}

// Com um draft salvo (a task já aceita), a resposta própria o apaga.
func TestRespondMyselfDropsDraft(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b := e.reg(t, "alice"), e.reg(t, "bob")
	fakeProfile(t, b)
	_, task := ask(t, a, "bob", domain.Manual, "please do X")
	take(t, b, task.ID, domain.Manual)
	if _, err := b.Home.LoadDraft(task.ID); err != nil {
		t.Fatal(err)
	}
	if err := b.RespondMyself(ctx, task.ID, "minha resposta", 0, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Home.LoadDraft(task.ID); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("draft mantido: %v", err)
	}
	if got := taskOf(t, a, task.ID); got.State != domain.Completed {
		t.Fatalf("state = %s", got.State)
	}
}

// Em auto/auto o texto da pessoa com segredo sai: é envio explícito, e é a UI
// que pede a confirmação.
func TestPersonTextWithSecretIsNotHeld(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b := e.reg(t, "alice"), e.reg(t, "bob")
	fakeProfile(t, b)
	th, task := ask(t, a, "bob", domain.Auto, "please do X")
	if _, err := b.AcceptWith(ctx, task.ID, core.AcceptIn{Mode: domain.Auto}); err != nil {
		t.Fatal(err)
	}
	if err := b.RespondMyself(ctx, task.ID, secretText, 0, 0); err != nil {
		t.Fatal(err)
	}
	v, _ := a.Thread(ctx, th.ID)
	if last := v.Messages[len(v.Messages)-1]; last.Body != secretText || last.Via != domain.Person {
		t.Fatalf("última = %+v", last)
	}
}

func TestProvideMyself(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b := e.reg(t, "alice"), e.reg(t, "bob")
	fakeProfile(t, b)
	t.Setenv("CORE_FAKE_NEED_INPUT", "1")
	th, task := ask(t, a, "bob", domain.Auto, "please do X")
	take(t, b, task.ID, domain.Auto)
	if got := taskOf(t, a, task.ID); got.State != domain.InputRequired {
		t.Fatalf("state = %s", got.State)
	}
	// uma entrada na caixa de saída convive com o envio e some depois dele
	if err := a.Home.SaveOutbox(home.Outbox{TaskID: task.ID, ThreadID: th.ID, Body: "rascunho"}); err != nil {
		t.Fatal(err)
	}
	if err := a.ProvideMyself(ctx, task.ID, ""); err == nil {
		t.Fatal("texto vazio aceito")
	}
	if err := a.ProvideMyself(ctx, task.ID, secretText); err != nil {
		t.Fatal(err)
	}
	if got := taskOf(t, a, task.ID); got.State != domain.Working {
		t.Fatalf("state = %s", got.State)
	}
	raw := lastMsg(t, a, th.ID)
	if raw.Kind != domain.Context || raw.Via != domain.Person || !strings.HasPrefix(raw.Body, domain.ArmorPrefix) {
		t.Fatalf("mensagem crua = %+v", raw)
	}
	if _, err := a.Home.LoadOutbox(task.ID); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("outbox mantida: %v", err)
	}
}

func TestNoteGoesAlongSigned(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b := e.reg(t, "alice"), e.reg(t, "bob")
	fakeProfile(t, b)
	t.Setenv("CORE_FAKE_NEED_INPUT", "")
	th, task := ask(t, a, "bob", domain.Manual, "please do X")
	take(t, b, task.ID, domain.Manual)

	if err := b.SendDraft(ctx, task.ID, "a resposta do agente", "  conferi e concordo \n"); err != nil {
		t.Fatal(err)
	}
	want := "a resposta do agente\n\n---\nObservação de Person bob: conferi e concordo"
	raw := lastMsg(t, a, th.ID)
	if raw.Via != domain.Reviewed || !strings.HasPrefix(raw.Body, domain.ArmorPrefix) {
		t.Fatalf("mensagem crua = %+v", raw)
	}
	v, _ := a.Thread(ctx, th.ID)
	if last := v.Messages[len(v.Messages)-1]; last.Body != want {
		t.Fatalf("corpo = %q, quero %q", last.Body, want)
	}
}

func TestNoteOnOutbox(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b := e.reg(t, "alice"), e.reg(t, "bob")
	fakeProfile(t, b)
	t.Setenv("CORE_FAKE_NEED_INPUT", "1")
	th, task := ask(t, a, "bob", domain.Manual, "please do X")
	take(t, b, task.ID, domain.Auto)
	if got := taskOf(t, a, task.ID); got.State != domain.InputRequired {
		t.Fatalf("state = %s", got.State)
	}
	if _, err := a.Reply(ctx, th.ID, "", "a main"); err != nil {
		t.Fatal(err)
	}
	if err := a.ApproveOutbox(ctx, task.ID, "a main", "vale a main"); err != nil {
		t.Fatal(err)
	}
	v, _ := b.Thread(ctx, th.ID)
	last := v.Messages[len(v.Messages)-1]
	if last.Body != "a main\n\n---\nObservação de Person alice: vale a main" || last.Via != domain.Reviewed || last.Kind != domain.Context {
		t.Fatalf("última = %+v", last)
	}
}

// O aceite feito por "Responder eu mesmo" guarda os alertas que a pessoa viu.
func TestRespondMyselfKeepsAcceptAlerts(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b := e.reg(t, "alice"), e.reg(t, "bob")
	_, task := ask(t, a, "bob", domain.Manual, "please do X")
	if err := b.RespondMyself(ctx, task.ID, "resposta", 2, 1); err != nil {
		t.Fatal(err)
	}
	got := taskOf(t, b, task.ID)
	if got.State != domain.Completed || got.AcceptAlerts == nil || got.AcceptAlerts.High != 2 || got.AcceptAlerts.Medium != 1 {
		t.Fatalf("task = %+v", got)
	}
	_, task2 := ask(t, a, "bob", domain.Manual, "please do Y")
	if err := b.RespondMyself(ctx, task2.ID, "x", -1, 0); err == nil {
		t.Error("contagem negativa aceita")
	} else if got := taskOf(t, b, task2.ID); got.State != domain.Submitted {
		t.Errorf("task = %+v", got)
	}
}
