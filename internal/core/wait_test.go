package core_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"asterism/internal/client"
	"asterism/internal/core"
	"asterism/internal/domain"
	"asterism/internal/home"
)

type waited struct {
	res core.WaitResult
	err error
}

func startWait(ctx context.Context, s *core.Session, thread, task string) <-chan waited {
	ch := make(chan waited, 1)
	go func() {
		res, err := s.Wait(ctx, thread, task)
		ch <- waited{res, err}
	}()
	return ch
}

func expectWait(t *testing.T, ch <-chan waited) waited {
	t.Helper()
	select {
	case w := <-ch:
		if w.err != nil {
			t.Fatal(w.err)
		}
		return w
	case <-time.After(5 * time.Second): // the tick is 60 s: only the stream can be this fast
		t.Fatal("Wait did not return")
	}
	return waited{}
}

func expectBlocked(t *testing.T, ch <-chan waited) {
	t.Helper()
	select {
	case w := <-ch:
		t.Fatalf("Wait returned early: %+v %v", w.res.Task, w.err)
	case <-time.After(300 * time.Millisecond):
	}
}

// groupTask opens a group request from bob that alice accepts.
func groupTask(t *testing.T, ctx context.Context, e env) (a, b *core.Session, thread, task string) {
	t.Helper()
	a, b = e.reg(t, "alice", "ops"), e.reg(t, "bob")
	th, _, tk, err := b.NewThread(ctx, core.NewThread{Tag: "ops", Title: "t", Body: "b"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.API.Accept(ctx, tk.ID, client.AcceptIn{}); err != nil {
		t.Fatal(err)
	}
	return a, b, th.ID, tk.ID
}

func TestWaitInputRequired(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b, thread, task := groupTask(t, ctx, e)

	ch := startWait(ctx, b, thread, "") // the latest request of mine
	expectBlocked(t, ch)
	if _, _, err := a.API.Act(ctx, task, domain.RequestInput, client.ActIn{Body: "which one?"}); err != nil {
		t.Fatal(err)
	}
	w := expectWait(t, ch).res
	if w.Task.ID != task || w.Task.State != domain.InputRequired || w.Queued {
		t.Fatalf("task = %+v queued = %v", w.Task, w.Queued)
	}
	if len(w.Messages) != 1 || w.Messages[0].Body != "which one?" || w.Messages[0].Kind != domain.ContextRequest || w.Thread.ID != thread {
		t.Fatalf("messages = %+v", w.Messages)
	}

	// Answered, it waits again; the answer is mine, so only the peer's next message counts.
	if _, _, err := b.API.Act(ctx, task, domain.ProvideInput, client.ActIn{Body: "that one"}); err != nil {
		t.Fatal(err)
	}
	ch = startWait(ctx, b, thread, task)
	expectBlocked(t, ch)
	if _, _, err := a.API.Act(ctx, task, domain.Complete, client.ActIn{Body: "done"}); err != nil {
		t.Fatal(err)
	}
	w = expectWait(t, ch).res
	if w.Task.State != domain.Completed || len(w.Messages) != 1 || w.Messages[0].Body != "done" {
		t.Fatalf("task = %+v messages = %+v", w.Task, w.Messages)
	}
}

func TestWaitCompleteDirect(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b := e.reg(t, "alice"), e.reg(t, "bob")
	th, _, task, err := b.NewThread(ctx, core.NewThread{To: "alice", Title: "t", Body: "b"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.AcceptWith(ctx, task.ID, core.AcceptIn{}); err != nil {
		t.Fatal(err)
	}
	ch := startWait(ctx, b, th.ID, task.ID)
	expectBlocked(t, ch)
	if err := a.Complete(ctx, task.ID, "all done"); err != nil {
		t.Fatal(err)
	}
	w := expectWait(t, ch).res
	if w.Task.State != domain.Completed || len(w.Messages) != 1 || w.Messages[0].Body != "all done" || !w.Messages[0].Encrypted {
		t.Fatalf("task = %+v messages = %+v", w.Task, w.Messages)
	}

	// A finished task needs no wait at all.
	if w2 := expectWait(t, startWait(ctx, b, th.ID, "")).res; w2.Task.ID != task.ID || w2.Task.State != domain.Completed {
		t.Fatalf("task = %+v", w2.Task)
	}
}

func TestWaitHoldsWhileOutbox(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b, thread, task := groupTask(t, ctx, e)
	// A reply of mine is held for review before the peer even asks again.
	out := home.Outbox{TaskID: task, ThreadID: thread, Body: "draft", Reason: "manual", CreatedAt: time.Now()}
	if err := b.Home.SaveOutbox(out); err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.API.Act(ctx, task, domain.RequestInput, client.ActIn{Body: "which one?"}); err != nil {
		t.Fatal(err)
	}

	tctx, cancel := context.WithTimeout(ctx, 600*time.Millisecond)
	defer cancel()
	if _, err := b.Wait(tctx, thread, task); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}

	if err := b.Home.DeleteOutbox(task); err != nil {
		t.Fatal(err)
	}
	w := expectWait(t, startWait(ctx, b, thread, task)).res
	if w.Task.State != domain.InputRequired || w.Queued {
		t.Fatalf("task = %+v queued = %v", w.Task, w.Queued)
	}

	// The peer ends it while a reply of mine waits: Wait returns and says so.
	if err := b.Home.SaveOutbox(out); err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.API.Act(ctx, task, domain.Fail, client.ActIn{Body: "gave up"}); err != nil {
		t.Fatal(err)
	}
	if w = expectWait(t, startWait(ctx, b, thread, task)).res; w.Task.State != domain.Failed || !w.Queued {
		t.Fatalf("task = %+v queued = %v", w.Task, w.Queued)
	}
}

func TestWaitContext(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	_, b, thread, _ := groupTask(t, ctx, e)

	tctx, cancel := context.WithTimeout(ctx, 400*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := b.Wait(tctx, thread, ""); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("returned after %v", d)
	}
}

func TestWaitErrors(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b, thread, _ := groupTask(t, ctx, e)
	if _, err := a.Wait(ctx, thread, ""); err == nil { // alice requested nothing here
		t.Error("no request of mine: want an error")
	}
	if _, err := b.Wait(ctx, thread, "tsk_nope"); err == nil {
		t.Error("unknown task: want an error")
	}

	other := newEnv(t)
	b.API = client.New(other.addr, e.fp, b.ID.Token) // wrong pin for this server
	if _, err := b.Wait(ctx, thread, ""); !errors.Is(err, client.ErrFingerprintChanged) {
		t.Errorf("err = %v", err)
	}
}

// With two requests of mine in the thread, Wait without a task waits for the
// latest one, and with an id for that one, each on its own messages.
func TestWaitSeveralTasksInOneThread(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b, thread, first := groupTask(t, ctx, e)
	_, _, second, err := b.Continue(ctx, thread, core.NewThread{Body: "again"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.API.Accept(ctx, second.ID, client.AcceptIn{}); err != nil {
		t.Fatal(err)
	}
	latest, older := startWait(ctx, b, thread, ""), startWait(ctx, b, thread, first)
	expectBlocked(t, latest)
	if err := a.Complete(ctx, first, "one"); err != nil {
		t.Fatal(err)
	}
	if w := expectWait(t, older).res; w.Task.ID != first || len(w.Messages) != 1 || w.Messages[0].Body != "one" {
		t.Fatalf("older = %+v %+v", w.Task, w.Messages)
	}
	expectBlocked(t, latest)
	if err := a.Complete(ctx, second.ID, "two"); err != nil {
		t.Fatal(err)
	}
	if w := expectWait(t, latest).res; w.Task.ID != second.ID || len(w.Messages) != 1 || w.Messages[0].Body != "two" {
		t.Fatalf("latest = %+v %+v", w.Task, w.Messages)
	}
}
