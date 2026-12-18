package core_test

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"asterism/internal/api"
	"asterism/internal/client"
	"asterism/internal/client/clienttest"
	"asterism/internal/core"
	"asterism/internal/domain"
)

func TestClassify(t *testing.T) {
	task := func(requester, assignee string) func(string) (client.Task, error) {
		return func(string) (client.Task, error) { return client.Task{Requester: requester, Assignee: assignee}, nil }
	}
	broken := func(string) (client.Task, error) { return client.Task{}, errors.New("x") }
	cases := []struct {
		name string
		ev   client.Event
		task func(string) (client.Task, error)
		want core.NoticeKind
		ok   bool
		st   domain.State
	}{
		{"created", client.Event{Type: "task.created", Actor: "bob"}, func(string) (client.Task, error) {
			return client.Task{Actions: []domain.Action{domain.Accept, domain.Reject}}, nil
		}, core.NoticeRequest, true, ""},
		{"created, claimed by another", client.Event{Type: "task.created", Actor: "bob"}, task("bob", ""), 0, false, ""},
		{"created, lookup fails", client.Event{Type: "task.created", Actor: "bob"}, broken, core.NoticeRequest, true, ""},
		{"own", client.Event{Type: "task.created", Actor: "me"}, broken, 0, false, ""},
		{"message of a task", client.Event{Type: "message.created", Actor: "bob", TaskID: "tsk_1"}, broken, 0, false, ""},
		{"message", client.Event{Type: "message.created", Actor: "bob"}, broken, core.NoticeMessage, true, ""},
		{"complement of a waiting request", client.Event{Type: "message.created", Actor: "bob", TaskID: "tsk_1"}, func(string) (client.Task, error) {
			return client.Task{State: domain.Submitted, Actions: []domain.Action{domain.Accept, domain.Reject}}, nil
		}, core.NoticeChanged, true, ""},
		{"complement, already taken", client.Event{Type: "message.created", Actor: "bob", TaskID: "tsk_1"}, func(string) (client.Task, error) {
			return client.Task{State: domain.Working, Actions: []domain.Action{domain.Complete}}, nil
		}, 0, false, ""},
		{"complement, nothing for me to accept", client.Event{Type: "message.created", Actor: "bob", TaskID: "tsk_1"}, func(string) (client.Task, error) {
			return client.Task{State: domain.Submitted, Actions: []domain.Action{domain.Cancel}}, nil
		}, 0, false, ""},
		{"input required mine", client.Event{Type: "task.input_required", Actor: "bob", ToState: domain.InputRequired}, task("me", "bob"), core.NoticeInputRequired, true, ""},
		{"input required other", client.Event{Type: "task.input_required", Actor: "bob"}, task("zed", "bob"), 0, false, ""},
		{"input required, lookup fails", client.Event{Type: "task.input_required", Actor: "bob"}, broken, 0, false, ""},
		{"resumed", client.Event{Type: "task.resumed", Actor: "bob"}, task("me", "bob"), 0, false, ""},
		{"mode changed", client.Event{Type: "task.mode_changed", Actor: "bob"}, task("me", "bob"), 0, false, ""},
		{"evaluated", client.Event{Type: "task.evaluated", Actor: "bob"}, task("me", "bob"), 0, false, ""},
		{"accepted mine", client.Event{Type: "task.accepted", Actor: "bob"}, task("me", "bob"), core.NoticeAccepted, true, ""},
		{"accepted other", client.Event{Type: "task.accepted", Actor: "bob"}, task("zed", "bob"), 0, false, ""},
		{"completed", client.Event{Type: "task.completed", Actor: "bob", ToState: domain.Completed}, task("me", "bob"), core.NoticeAnswered, true, domain.Completed},
		{"rejected", client.Event{Type: "task.rejected", Actor: "bob", ToState: domain.Rejected}, task("me", "bob"), core.NoticeAnswered, true, domain.Rejected},
		{"failed", client.Event{Type: "task.failed", Actor: "bob", ToState: domain.Failed}, task("me", "bob"), core.NoticeAnswered, true, domain.Failed},
		{"answered other", client.Event{Type: "task.failed", Actor: "bob"}, task("zed", "bob"), 0, false, ""},
		{"expired mine", client.Event{Type: "task.expired"}, task("me", ""), core.NoticeExpired, true, ""},
		{"expired other", client.Event{Type: "task.expired"}, task("zed", ""), 0, false, ""},
		{"canceled assignee", client.Event{Type: "task.canceled", Actor: "bob"}, task("bob", "me"), core.NoticeCanceled, true, ""},
		{"canceled other", client.Event{Type: "task.canceled", Actor: "bob"}, task("bob", "zed"), 0, false, ""},
		{"task lookup fails", client.Event{Type: "task.completed", Actor: "bob"}, broken, 0, false, ""},
		{"note published", client.Event{Type: "note.published", Actor: "bob", NoteID: "note_1"}, broken, 0, false, ""},
		{"note updated", client.Event{Type: "note.updated", Actor: "bob", NoteID: "note_1"}, broken, 0, false, ""},
		{"note retired", client.Event{Type: "note.retired", Actor: "bob", NoteID: "note_1"}, broken, 0, false, ""},
		{"other", client.Event{Type: "thread.created", Actor: "bob"}, broken, 0, false, ""},
	}
	for _, c := range cases {
		n, ok := core.Classify(c.ev, "me", c.task)
		if ok != c.ok || (ok && (n.Kind != c.want || n.State != c.st)) {
			t.Errorf("%s: got %+v %v", c.name, n, ok)
		}
	}
}

type collector struct {
	mu      sync.Mutex
	notices []core.Notice
	changes int
	err     error
	conns   []core.ConnState
	ports   []int
	events  int
}

func (c *collector) hasConn(st core.ConnState) bool {
	for _, s := range c.conns {
		if s == st {
			return true
		}
	}
	return false
}

func (c *collector) poller(s *core.Session) *core.Poller {
	return &core.Poller{S: s, Interval: 50 * time.Millisecond,
		Notify:   func(n []core.Notice) { c.mu.Lock(); c.notices = append(c.notices, n...); c.mu.Unlock() },
		OnChange: func() { c.mu.Lock(); c.changes++; c.mu.Unlock() },
		OnStatus: func(err error) { c.mu.Lock(); c.err = err; c.mu.Unlock() },
		OnConn: func(st core.ConnState, port int) {
			c.mu.Lock()
			c.conns, c.ports = append(c.conns, st), append(c.ports, port)
			c.mu.Unlock()
		},
		OnEvents: func(evs []client.Event) { c.mu.Lock(); c.events += len(evs); c.mu.Unlock() },
	}
}

func (c *collector) wait(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		ok := cond()
		c.mu.Unlock()
		if ok {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timeout waiting for the poller")
}

func run(ctx context.Context, p *core.Poller) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { p.Run(ctx); close(done) }()
	return func() { cancel(); <-done }
}

func TestPoller(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b := e.reg(t, "alice"), e.reg(t, "bob")

	// history before the first start must not notify
	if _, _, _, err := b.NewThread(ctx, core.NewThread{To: "alice", Title: "old", Body: "old"}); err != nil {
		t.Fatal(err)
	}
	removeState(t, a) // the poller sees a first start

	var c collector
	stop := run(ctx, c.poller(a))
	c.wait(t, func() bool { return c.err == nil && stateExists(a) })
	if _, _, _, err := b.NewThread(ctx, core.NewThread{To: "alice", Title: "new", Body: "new"}); err != nil {
		t.Fatal(err)
	}
	c.wait(t, func() bool { return len(c.notices) == 1 })
	stop()
	if n := c.notices[0]; n.Kind != core.NoticeRequest || n.Actor != "bob" || n.TaskID == "" {
		t.Fatalf("notice = %+v", n)
	}
	if c.changes == 0 {
		t.Error("OnChange not called")
	}
	st, ok, _ := a.Home.LoadState()
	if !ok || st.Cursor == 0 {
		t.Fatalf("state = %+v %v", st, ok)
	}

	// restart: nothing repeats; a new event still arrives
	var c2 collector
	stop = run(ctx, c2.poller(a))
	time.Sleep(300 * time.Millisecond)
	c2.mu.Lock()
	n := len(c2.notices)
	c2.mu.Unlock()
	if n != 0 {
		t.Fatalf("restart repeated %d notices", n)
	}
	if _, _, _, err := b.NewThread(ctx, core.NewThread{To: "alice", Title: "again", Body: "hello"}); err != nil {
		t.Fatal(err)
	}
	c2.wait(t, func() bool { return len(c2.notices) == 1 })
	stop()
	if c2.notices[0].Kind != core.NoticeRequest {
		t.Fatalf("notice = %+v", c2.notices[0])
	}
}

func TestPollerStopsOnPinChange(t *testing.T) {
	e := newEnv(t)
	a := e.reg(t, "alice")
	other := newEnv(t)
	a.API = client.New(other.addr, e.fp, a.ID.Token) // wrong pin for this server
	var c collector
	p := c.poller(a)
	done := make(chan struct{})
	go func() { p.Run(context.Background()); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("poller did not stop")
	}
	if !errors.Is(c.err, client.ErrFingerprintChanged) {
		t.Fatalf("status = %v", c.err)
	}
	if n := len(c.conns); n == 0 || c.conns[n-1] != core.ConnPinChanged {
		t.Fatalf("conn states = %v", c.conns)
	}
}

// The event must reach the poller through the stream: with a 60 s interval
// polling could not deliver it in time.
func TestPollerLive(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b := e.reg(t, "alice"), e.reg(t, "bob")

	var c collector
	p := c.poller(a)
	p.Interval = time.Minute
	stop := run(ctx, p)
	defer stop()
	c.wait(t, func() bool { return c.hasConn(core.ConnLive) && !c.hasConn(core.ConnPolling) })

	start := time.Now()
	if _, _, _, err := b.NewThread(ctx, core.NewThread{To: "alice", Title: "t", Body: "b"}); err != nil {
		t.Fatal(err)
	}
	c.wait(t, func() bool { return len(c.notices) == 1 })
	d := time.Since(start)
	c.mu.Lock()
	defer c.mu.Unlock()
	if d > 2*time.Second {
		t.Errorf("the event took %v", d)
	}
	if c.notices[0].Kind != core.NoticeRequest || c.events == 0 {
		t.Errorf("notice = %+v, events = %d", c.notices[0], c.events)
	}
	if c.conns[0] != core.ConnConnecting || !c.hasConn(core.ConnCatchingUp) || c.ports[1] == 0 {
		t.Errorf("conn states = %v ports = %v", c.conns, c.ports)
	}
	st, _, _ := a.Home.LoadState()
	if st.Cursor == 0 {
		t.Error("cursor not saved")
	}
}

// A server without the channel (or one whose channel cannot be reached) is
// followed by polling.
func TestPollerFallsBackToPolling(t *testing.T) {
	for name, port := range map[string]int{"no stream": 0, "stream unreachable": 1} {
		t.Run(name, func(t *testing.T) {
			addr, fp := clienttest.StartWith(t, func(s *api.Server) { s.StreamPort = port })
			e := env{addr, fp}
			ctx := context.Background()
			a, b := e.reg(t, "alice"), e.reg(t, "bob")

			var c collector
			stop := run(ctx, c.poller(a))
			defer stop()
			c.wait(t, func() bool { return c.hasConn(core.ConnPolling) && c.err == nil })
			if _, _, _, err := b.NewThread(ctx, core.NewThread{To: "alice", Title: "t", Body: "b"}); err != nil {
				t.Fatal(err)
			}
			c.wait(t, func() bool { return len(c.notices) == 1 })
			c.mu.Lock()
			defer c.mu.Unlock()
			if c.hasConn(core.ConnLive) || c.ports[len(c.ports)-1] != port {
				t.Errorf("conn states = %v ports = %v", c.conns, c.ports)
			}
		})
	}
}

// A request complemented before anyone took it tells the one who can accept.
func TestPollerComplement(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b := e.reg(t, "alice", "ops"), e.reg(t, "bob")

	var c collector
	stop := run(ctx, c.poller(a))
	defer stop()
	c.wait(t, func() bool { return c.hasConn(core.ConnLive) })
	_, _, task, err := b.NewThread(ctx, core.NewThread{Tag: "ops", Title: "t", Body: "b"})
	if err != nil {
		t.Fatal(err)
	}
	c.wait(t, func() bool { return len(c.notices) == 1 })
	if _, _, err := b.API.Act(ctx, task.ID, domain.ProvideInput, client.ActIn{Body: "more"}); err != nil {
		t.Fatal(err)
	}
	c.wait(t, func() bool { return len(c.notices) == 2 })
	c.mu.Lock()
	defer c.mu.Unlock()
	if k := c.notices[1].Kind; k != core.NoticeChanged || c.notices[1].TaskID != task.ID {
		t.Fatalf("notice = %+v", c.notices[1])
	}
}

// forward relays every connection accepted on ln to addr until the test ends.
func forward(t *testing.T, ln net.Listener, addr string) {
	t.Helper()
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				up, err := net.Dial("tcp", addr)
				if err != nil {
					return
				}
				defer up.Close()
				go io.Copy(up, c)
				io.Copy(c, up)
			}()
		}
	}()
}

// When the server does not answer (a restart), the poller retries with the
// short backoff, not once per Interval.
func TestPollerReconnectsWhenServerComesBack(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b := e.reg(t, "alice"), e.reg(t, "bob")

	// A relay that starts down: reserve its address, then close it.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	relay := ln.Addr().String()
	ln.Close()
	a.API = client.New(relay, e.fp, a.ID.Token)

	var c collector
	p := c.poller(a)
	p.Interval = time.Minute
	stop := run(ctx, p)
	defer stop()
	c.wait(t, func() bool { return c.hasConn(core.ConnPolling) && c.err != nil })

	ln, err = net.Listen("tcp", relay) // the server is back
	if err != nil {
		t.Skipf("cannot reuse the relay address: %v", err)
	}
	forward(t, ln, e.addr)
	start := time.Now()
	c.wait(t, func() bool { return c.hasConn(core.ConnLive) })
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("reconnected after %v", d)
	}
	if _, _, _, err := b.NewThread(ctx, core.NewThread{To: "alice", Title: "t", Body: "b"}); err != nil {
		t.Fatal(err)
	}
	c.wait(t, func() bool { return len(c.notices) == 1 && c.err == nil })
}
