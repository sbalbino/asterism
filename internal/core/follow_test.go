package core_test

import (
	"context"
	"errors"
	"io"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"asterism/internal/api"
	"asterism/internal/client"
	"asterism/internal/client/clienttest"
	"asterism/internal/core"
	"asterism/internal/domain"
)

// follow runs Follow in the background and hands out what it emits.
type follow struct {
	items chan core.FollowItem
	ready chan int
	done  chan error
	stop  context.CancelFunc
}

func startFollow(t *testing.T, s *core.Session, opts core.FollowOptions) *follow {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	f := &follow{items: make(chan core.FollowItem, 64), ready: make(chan int, 1), done: make(chan error, 1), stop: cancel}
	opts.OnReady = func(n int) { f.ready <- n }
	go func() {
		f.done <- s.Follow(ctx, opts, func(it core.FollowItem) error { f.items <- it; return nil })
	}()
	t.Cleanup(cancel)
	select {
	case <-f.ready:
	case err := <-f.done:
		t.Fatalf("Follow ended before it was ready: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("Follow was not ready")
	}
	return f
}

func (f *follow) next(t *testing.T) core.FollowItem {
	t.Helper()
	select {
	case it := <-f.items:
		return it
	case err := <-f.done:
		t.Fatalf("Follow ended: %v", err)
	case <-time.After(8 * time.Second):
		t.Fatal("nothing emitted")
	}
	return core.FollowItem{}
}

func (f *follow) none(t *testing.T) {
	t.Helper()
	select {
	case it := <-f.items:
		t.Fatalf("unexpected item: %+v", it)
	case <-time.After(400 * time.Millisecond):
	}
}

func TestFollowReplyOnceWithBody(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b, thread, task := groupTask(t, ctx, e)
	f := startFollow(t, b, core.FollowOptions{Threads: []string{thread}})
	f.none(t) // the history is not replayed

	if err := a.Complete(ctx, task, "the answer"); err != nil {
		t.Fatal(err)
	}
	m := f.next(t)
	if m.Type != core.FollowMessage || m.Message.Sender != "alice" || m.Message.Kind != domain.Response || m.Message.Body != "the answer" ||
		m.Thread.ID != thread || m.Task.ID != task {
		t.Fatalf("message item = %+v", m)
	}
	k := f.next(t)
	if k.Type != core.FollowTask || k.Task.ID != task || k.Task.State != domain.Completed || k.PrevState != domain.Working {
		t.Fatalf("task item = %+v", k)
	}
	f.none(t) // neither is emitted twice
}

func TestFollowContextRequestHasBodyContextDoesNot(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b, thread, task := groupTask(t, ctx, e)
	f := startFollow(t, b, core.FollowOptions{Threads: []string{thread}})

	if _, _, err := a.API.Act(ctx, task, domain.RequestInput, client.ActIn{Body: "which one?"}); err != nil {
		t.Fatal(err)
	}
	m, k := f.next(t), f.next(t)
	if m.Message.Kind != domain.ContextRequest || m.Message.Body != "which one?" || k.Task.State != domain.InputRequired || k.PrevState != domain.Working {
		t.Fatalf("items = %+v %+v", m, k)
	}

	// My own context comes back to me with its text; what alice would read of it does not.
	if _, _, err := b.API.Act(ctx, task, domain.ProvideInput, client.ActIn{Body: "that one"}); err != nil {
		t.Fatal(err)
	}
	if m = f.next(t); m.Message.Kind != domain.Context || m.Message.Body != "that one" {
		t.Fatalf("own context = %+v", m.Message)
	}
	fa := startFollow(t, a, core.FollowOptions{Threads: []string{thread}, Replay: true})
	var got []core.FollowItem
	for i := 0; i < 3; i++ {
		got = append(got, fa.next(t))
	}
	if got[0].Message.Kind != domain.Request || got[2].Message.Kind != domain.Context ||
		got[2].Message.Body != "[context from bob: hidden from agents; to read it run: asterism show "+thread+" --include-requests]" {
		t.Fatalf("replay for the assignee = %+v", got)
	}
}

func TestFollowRequestFromOtherHasNoBody(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b := e.reg(t, "alice"), e.reg(t, "bob")
	f := startFollow(t, a, core.FollowOptions{}) // every thread, including the ones to come
	f.none(t)

	th, _, task, err := b.NewThread(ctx, core.NewThread{To: "alice", Title: "the title", Body: "secret instructions"})
	if err != nil {
		t.Fatal(err)
	}
	m, k := f.next(t), f.next(t)
	if m.Type != core.FollowMessage || m.Message.Body != "[request from bob: hidden from agents; to read it run: asterism show "+th.ID+" --include-requests]" || m.Thread.ID != th.ID ||
		m.Thread.Title != "the title" || m.Task.ID != task.ID {
		t.Fatalf("request item = %+v", m)
	}
	if k.Type != core.FollowTask || k.Task.State != domain.Submitted || k.PrevState != "" {
		t.Fatalf("task item = %+v", k)
	}
	f.none(t)
}

func TestFollowOnlyTheFollowedThreads(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b, thread, _ := groupTask(t, ctx, e)
	_, _, otherTask, err := b.NewThread(ctx, core.NewThread{Tag: "ops", Title: "other", Body: "x"})
	if err != nil {
		t.Fatal(err)
	}
	f := startFollow(t, a, core.FollowOptions{Threads: []string{thread}})
	if _, err := a.AcceptWith(ctx, otherTask.ID, core.AcceptIn{}); err != nil {
		t.Fatal(err)
	}
	f.none(t)
}

func TestFollowReplayInOrder(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b, thread, task := groupTask(t, ctx, e)
	if _, _, err := a.API.Act(ctx, task, domain.RequestInput, client.ActIn{Body: "which?"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := b.API.Act(ctx, task, domain.ProvideInput, client.ActIn{Body: "this"}); err != nil {
		t.Fatal(err)
	}
	f := startFollow(t, b, core.FollowOptions{Threads: []string{thread}, Replay: true})
	want := []struct {
		kind domain.MessageKind
		body string
	}{{domain.Request, "b"}, {domain.ContextRequest, "which?"}, {domain.Context, "this"}}
	for i, w := range want {
		m := f.next(t)
		if m.Type != core.FollowMessage || m.Message.Kind != w.kind || m.Message.Body != w.body {
			t.Fatalf("replay %d = %+v, want %v %q", i, m.Message, w.kind, w.body)
		}
	}
	f.none(t) // task states are not part of the replay
}

func TestFollowErrors(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b, thread, task := groupTask(t, ctx, e)

	if err := b.Follow(ctx, core.FollowOptions{Threads: []string{"thr_nope"}}, nil); err == nil {
		t.Error("unknown thread: want an error before starting")
	}
	if err := b.Follow(ctx, core.FollowOptions{UntilDone: true}, nil); err == nil {
		t.Error("until-done without threads: want an error")
	}
	if err := a.Follow(ctx, core.FollowOptions{Threads: []string{thread}, UntilDone: true}, nil); err == nil {
		t.Error("until-done without a request of mine: want an error")
	}

	// An error of fn ends Follow with that error.
	f := make(chan error, 1)
	boom := errors.New("boom")
	go func() {
		f <- b.Follow(ctx, core.FollowOptions{Threads: []string{thread}}, func(core.FollowItem) error { return boom })
	}()
	time.Sleep(300 * time.Millisecond)
	if err := a.Complete(ctx, task, "done"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-f:
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("Follow did not end")
	}

	// The pin changing ends it too.
	other := newEnv(t)
	b.API = client.New(other.addr, e.fp, b.ID.Token)
	if err := b.Follow(ctx, core.FollowOptions{Threads: []string{thread}}, nil); !errors.Is(err, client.ErrFingerprintChanged) {
		t.Errorf("err = %v", err)
	}
}

func TestFollowUntilDone(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b, thread, task := groupTask(t, ctx, e)
	done := make(chan error, 1)
	go func() {
		done <- b.Follow(ctx, core.FollowOptions{Threads: []string{thread}, UntilDone: true}, func(core.FollowItem) error { return nil })
	}()
	select {
	case err := <-done:
		t.Fatalf("ended with the task open: %v", err)
	case <-time.After(400 * time.Millisecond):
	}
	if err := a.Complete(ctx, task, "done"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("Follow did not end")
	}
	// Already over at the start: it says what Wait would, and ends.
	var got []core.FollowItem
	if err := b.Follow(ctx, core.FollowOptions{Threads: []string{thread}, UntilDone: true}, func(it core.FollowItem) error {
		got = append(got, it)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Message.Body != "done" || got[1].Task.State != domain.Completed || got[1].PrevState != "" {
		t.Fatalf("items = %+v", got)
	}
}

// What the peer answered before Follow looked is not lost: the first look says
// what Wait would return (the peer's messages after my last one, and the state
// when it is not just pending). With Replay the history says it, once.
func TestFollowAnswerBeforeTheFirstLook(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b, thread, task := groupTask(t, ctx, e)
	if _, _, err := a.API.Act(ctx, task, domain.RequestInput, client.ActIn{Body: "which one?"}); err != nil {
		t.Fatal(err)
	}
	f := startFollow(t, b, core.FollowOptions{Threads: []string{thread}})
	m, k := f.next(t), f.next(t)
	if m.Message.Kind != domain.ContextRequest || m.Message.Body != "which one?" || k.Task.State != domain.InputRequired || k.PrevState != "" {
		t.Fatalf("items = %+v %+v", m, k)
	}
	f.none(t)

	// My answer is the last word: nothing of the peer's is pending.
	if _, _, err := b.API.Act(ctx, task, domain.ProvideInput, client.ActIn{Body: "this one"}); err != nil {
		t.Fatal(err)
	}
	if err := a.Complete(ctx, task, "done"); err != nil {
		t.Fatal(err)
	}
	g := startFollow(t, b, core.FollowOptions{Threads: []string{thread}})
	if m, k = g.next(t), g.next(t); m.Message.Body != "done" || k.Task.State != domain.Completed {
		t.Fatalf("items = %+v %+v", m, k)
	}
	g.none(t)

	// The request of someone else is not mine to catch up on, and all threads do not either.
	for _, opts := range []core.FollowOptions{{Threads: []string{thread}}, {}} {
		h := startFollow(t, a, opts)
		h.none(t)
	}
	r := startFollow(t, b, core.FollowOptions{Threads: []string{thread}, Replay: true})
	for _, kind := range []domain.MessageKind{domain.Request, domain.ContextRequest, domain.Context, domain.Response} {
		if it := r.next(t); it.Type != core.FollowMessage || it.Message.Kind != kind {
			t.Fatalf("replay item = %+v, want a %s", it, kind)
		}
	}
	r.none(t) // no catch-up on top of the history, no task item
}

// Only my latest request is caught up on, as Wait would pick it: an older one
// that ended long ago is not said again.
func TestFollowCatchUpIsTheLatestRequest(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b, thread, first := groupTask(t, ctx, e)
	if err := a.Complete(ctx, first, "old answer"); err != nil {
		t.Fatal(err)
	}
	_, task, err := b.API.PostMessage(ctx, thread, client.MessageIn{Kind: domain.Request, Body: "again"})
	if err != nil || task == nil {
		t.Fatalf("PostMessage = %v %v", task, err)
	}
	if _, _, err := a.API.Accept(ctx, task.ID, client.AcceptIn{}); err != nil {
		t.Fatal(err)
	}
	f := startFollow(t, b, core.FollowOptions{Threads: []string{thread}})
	f.none(t) // T1 is over and T2 is working: nothing to say

	if err := a.Complete(ctx, task.ID, "new answer"); err != nil {
		t.Fatal(err)
	}
	if m, k := f.next(t), f.next(t); m.Message.Body != "new answer" || k.Task.ID != task.ID || k.Task.State != domain.Completed {
		t.Fatalf("items = %+v %+v", m, k)
	}
}

func TestReadable(t *testing.T) {
	e := newEnv(t)
	b := e.reg(t, "bob")
	for _, c := range []struct {
		kind, sender string
		hidden       bool
	}{
		{string(domain.Request), "alice", true}, {string(domain.Context), "alice", true},
		{string(domain.Request), "bob", false}, {string(domain.Context), "bob", false},
		{string(domain.Response), "alice", false}, {string(domain.ContextRequest), "alice", false},
	} {
		got := b.Readable(client.Message{ContextID: "thr_x", Kind: domain.MessageKind(c.kind), Sender: c.sender, Body: "text"})
		if hidden := got.Body != "text"; hidden != c.hidden || (hidden && got.Body != "["+c.kind+" from "+c.sender+": hidden from agents; to read it run: asterism show thr_x --include-requests]") {
			t.Errorf("%s from %s: body = %q", c.kind, c.sender, got.Body)
		}
	}
}

// A task that expires changes no thread, so with no stream the all-threads
// mode must still look at the threads that have a task that may expire.
func TestFollowAllSeesExpiry(t *testing.T) {
	defer core.SetFollowTick(150 * time.Millisecond)()
	var shift atomic.Int64
	var st interface {
		ExpireDue(context.Context) (int, error)
	}
	addr, fp := clienttest.StartWith(t, func(s *api.Server) {
		s.StreamPort = 0
		st = s.Store
		s.Store.Now = func() time.Time { return time.Now().UTC().Add(time.Duration(shift.Load())) }
	})
	e := env{addr, fp}
	ctx := context.Background()
	a, b := e.reg(t, "alice"), e.reg(t, "bob")
	f := startFollow(t, a, core.FollowOptions{})
	_, _, task, err := b.NewThread(ctx, core.NewThread{To: "alice", Title: "t", Body: "b", TTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if m, k := f.next(t), f.next(t); m.Message.Kind != domain.Request || k.Task.State != domain.Submitted {
		t.Fatalf("items = %+v %+v", m, k)
	}
	shift.Store(int64(2 * time.Hour))
	if n, err := st.ExpireDue(ctx); err != nil || n != 1 {
		t.Fatalf("ExpireDue = %d %v", n, err)
	}
	if k := f.next(t); k.Type != core.FollowTask || k.Task.ID != task.ID || k.Task.State != domain.Expired || k.PrevState != domain.Submitted {
		t.Fatalf("item = %+v", k)
	}
	f.none(t)
}

// A thread that can no longer be read does not stay in the set forever: with
// all threads it is dropped (once, with a notice); named, it ends Follow.
func TestFollowThreadGone(t *testing.T) {
	defer core.SetFollowTick(150 * time.Millisecond)()
	lose := func(t *testing.T, a *core.Session) {
		t.Helper() // the tag that showed me the thread goes away
		if _, err := a.API.UpdateMe(context.Background(), client.AgentPatch{Tags: &[]string{}}); err != nil {
			t.Fatal(err)
		}
	}
	setup := func(t *testing.T) (a *core.Session, thread string) {
		e := newEnv(t)
		a, b := e.reg(t, "alice", "ops"), e.reg(t, "bob")
		th, _, _, err := b.NewThread(context.Background(), core.NewThread{Tag: "ops", Title: "t", Body: "b"})
		if err != nil {
			t.Fatal(err)
		}
		return a, th.ID
	}

	t.Run("named", func(t *testing.T) {
		a, thread := setup(t)
		f := startFollow(t, a, core.FollowOptions{Threads: []string{thread}})
		lose(t, a)
		select {
		case err := <-f.done:
			var ae *client.APIError
			if !errors.As(err, &ae) || (ae.Status != 403 && ae.Status != 404) {
				t.Fatalf("err = %v", err)
			}
		case <-time.After(8 * time.Second):
			t.Fatal("Follow went on")
		}
	})

	t.Run("all", func(t *testing.T) {
		a, thread := setup(t)
		var mu sync.Mutex
		var dropped []string
		f := startFollow(t, a, core.FollowOptions{OnDrop: func(id string, err error) {
			mu.Lock()
			dropped = append(dropped, id)
			mu.Unlock()
		}})
		lose(t, a)
		for end := time.Now().Add(8 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			mu.Lock()
			n := len(dropped)
			mu.Unlock()
			if n > 0 {
				break
			}
			if time.Now().After(end) {
				t.Fatal("the thread was not dropped")
			}
		}
		time.Sleep(700 * time.Millisecond) // several ticks: it is not read again
		mu.Lock()
		defer mu.Unlock()
		if len(dropped) != 1 || dropped[0] != thread {
			t.Fatalf("dropped = %v", dropped)
		}
		select {
		case err := <-f.done:
			t.Fatalf("Follow ended: %v", err)
		default:
		}
	})
}

// Without the channel the tick of polling delivers.
func TestFollowPollingWithoutStream(t *testing.T) {
	defer core.SetFollowTick(150 * time.Millisecond)()
	addr, fp := clienttest.StartWith(t, func(s *api.Server) { s.StreamPort = 0 })
	e := env{addr, fp}
	ctx := context.Background()
	a, b, thread, task := groupTask(t, ctx, e)
	f := startFollow(t, b, core.FollowOptions{Threads: []string{thread}})
	if err := a.Complete(ctx, task, "polled"); err != nil {
		t.Fatal(err)
	}
	if m := f.next(t); m.Message.Body != "polled" {
		t.Fatalf("item = %+v", m)
	}
	if k := f.next(t); k.Task.State != domain.Completed {
		t.Fatalf("item = %+v", k)
	}
	f.none(t)
}

// cutter is a TCP pass-through in front of the stream port, to drop the stream.
type cutter struct {
	mu     sync.Mutex
	conns  []net.Conn
	refuse bool
	port   int
}

func newCutter(t *testing.T, target int) *cutter {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	c := &cutter{port: ln.Addr().(*net.TCPAddr).Port}
	t.Cleanup(func() { ln.Close(); c.cut(false) })
	go func() {
		for {
			in, err := ln.Accept()
			if err != nil {
				return
			}
			c.mu.Lock()
			refuse := c.refuse
			c.mu.Unlock()
			out, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(target)))
			if refuse || err != nil {
				in.Close()
				if out != nil {
					out.Close()
				}
				continue
			}
			c.mu.Lock()
			c.conns = append(c.conns, in, out)
			c.mu.Unlock()
			go func() { io.Copy(out, in); out.Close() }()
			go func() { io.Copy(in, out); in.Close() }()
		}
	}()
	return c
}

// cut closes every open connection; with refuse, new ones are refused until restore.
func (c *cutter) cut(refuse bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.refuse = refuse
	for _, cn := range c.conns {
		cn.Close()
	}
	c.conns = nil
}

func (c *cutter) restore() {
	c.mu.Lock()
	c.refuse = false
	c.mu.Unlock()
}

// The stream drops and comes back: what happened meanwhile arrives, once, and
// what was already delivered does not come again.
func TestFollowStreamDropsAndReturns(t *testing.T) {
	var c *cutter
	addr, fp := clienttest.StartWith(t, func(s *api.Server) {
		c = newCutter(t, s.StreamPort)
		s.StreamPort = c.port
	})
	e := env{addr, fp}
	ctx := context.Background()
	a, b, thread, task := groupTask(t, ctx, e)
	f := startFollow(t, b, core.FollowOptions{Threads: []string{thread}})

	if _, _, err := a.API.Act(ctx, task, domain.RequestInput, client.ActIn{Body: "first"}); err != nil {
		t.Fatal(err)
	}
	if m := f.next(t); m.Message.Body != "first" {
		t.Fatalf("item = %+v", m)
	}
	if k := f.next(t); k.Task.State != domain.InputRequired {
		t.Fatalf("item = %+v", k)
	}

	c.cut(true)
	time.Sleep(200 * time.Millisecond)
	if _, _, err := b.API.Act(ctx, task, domain.ProvideInput, client.ActIn{Body: "mine"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.API.Act(ctx, task, domain.Complete, client.ActIn{Body: "second"}); err != nil {
		t.Fatal(err)
	}
	c.restore()

	var bodies []string
	var last domain.State
	for i := 0; i < 3; i++ {
		it := f.next(t)
		if it.Type == core.FollowMessage {
			bodies = append(bodies, it.Message.Body)
		} else {
			last = it.Task.State
		}
	}
	if len(bodies) != 2 || bodies[0] != "mine" || bodies[1] != "second" || last != domain.Completed {
		t.Fatalf("bodies = %v last = %v", bodies, last)
	}
	f.none(t)
}

// Several requests of mine in one thread, one of them posted while Follow
// runs (what `new --thread` does): each task is followed on its own, and
// UntilDone ends only when the last one is over.
func TestFollowSeveralTasksInOneThread(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b, thread, first := groupTask(t, ctx, e)
	done := make(chan error, 1)
	go func() {
		done <- b.Follow(ctx, core.FollowOptions{Threads: []string{thread}, UntilDone: true}, func(core.FollowItem) error { return nil })
	}()
	f := startFollow(t, b, core.FollowOptions{Threads: []string{thread}})
	if _, _, _, err := b.Continue(ctx, thread, core.NewThread{Body: "again"}); err != nil {
		t.Fatal(err)
	}
	if m, k := f.next(t), f.next(t); m.Message.Kind != domain.Request || m.Message.Body != "again" || k.Task.State != domain.Submitted || k.Task.ID == first {
		t.Fatalf("items = %+v %+v", m, k)
	}
	if err := a.Complete(ctx, first, "one"); err != nil {
		t.Fatal(err)
	}
	if m, k := f.next(t), f.next(t); m.Message.Body != "one" || k.Task.ID != first || k.Task.State != domain.Completed {
		t.Fatalf("items = %+v %+v", m, k)
	}
	select {
	case err := <-done:
		t.Fatalf("UntilDone ended with the second task open: %v", err)
	case <-time.After(400 * time.Millisecond):
	}
	_, ts := threadTasks(t, ctx, b, thread)
	var second string
	for _, k := range ts {
		if k.ID != first {
			second = k.ID
		}
	}
	if _, _, err := a.API.Accept(ctx, second, client.AcceptIn{}); err != nil {
		t.Fatal(err)
	}
	if err := a.Complete(ctx, second, "two"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("Follow did not end")
	}
}

func threadTasks(t *testing.T, ctx context.Context, s *core.Session, thread string) (client.Thread, []client.Task) {
	t.Helper()
	v, err := s.Thread(ctx, thread)
	if err != nil {
		t.Fatal(err)
	}
	return v.Thread, v.Tasks
}
