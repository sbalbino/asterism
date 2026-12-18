package core

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"asterism/internal/client"
	"asterism/internal/domain"
)

// followTick is how often Follow looks at the threads without any stream
// signal. It is a variable so tests can shorten it.
var followTick = waitTick

// FollowOptions chooses what Follow follows.
type FollowOptions struct {
	// Threads are the threads to follow, each one visible to me. Empty means
	// every thread I take part in or see (the ones of the thread list),
	// including those created later.
	Threads []string
	// Replay emits the messages that already exist before the new ones.
	Replay bool
	// UntilDone ends Follow (with nil) once every task of mine as requester in
	// the followed threads is terminal. It needs Threads, and at least one such
	// task to exist when it starts.
	UntilDone bool
	// OnReady, when set, is called once the stream is open and the threads
	// have been read, before anything is emitted: the caller may send now.
	OnReady func(threads int)
	// OnDrop, when set, is told once of a thread of the all-threads mode that
	// can no longer be read (403 or 404): it leaves the followed set. With
	// explicit Threads such a failure ends Follow instead.
	OnDrop func(threadID string, err error)
}

// FollowItem is one novelty of a followed thread.
type FollowItem struct {
	Type      string // "message" or "task"
	Thread    client.Thread
	Task      client.Task    // the task, as it stands now; zero when a message has none
	Message   client.Message // Type "message"; the body is already safe to show an agent
	PrevState domain.State   // Type "task": the state before ("" for a task seen for the first time)
}

const (
	FollowMessage = "message"
	FollowTask    = "task"
)

// Readable is the message as an agent may read it: a request or a context
// sent by someone else is for the person to read, not for an agent session.
// Everything else (answers, the peer's context requests, refusals, my own
// messages) keeps its body. Every output that reaches an agent goes through it.
func (s *Session) Readable(m client.Message) client.Message {
	if (m.Kind == domain.Request || m.Kind == domain.Context) && m.Sender != s.ID.Name {
		m.Body = fmt.Sprintf("[%s from %s: hidden from agents; to read it run: asterism show %s --include-requests]", m.Kind, m.Sender, m.ContextID)
	}
	return m
}

// seenThread is what Follow knows of a thread: the messages and task states
// already seen, and when the thread last changed.
type seenThread struct {
	msgs    map[string]bool
	tasks   map[string]domain.State
	mine    map[string]bool // my tasks as requester
	open    bool            // some task was not terminal at the last look
	updated time.Time
}

type follower struct {
	s     *Session
	opts  FollowOptions
	all   bool
	known map[string]*seenThread
	gone  map[string]bool // threads of the all-threads mode that cannot be read any more
	fail  error           // a failure that ends Follow
	// baseline is the latest change the first snapshot saw (server clock). In
	// the all-threads mode a thread that shows up later was either created
	// since or only now entered the list; what is not newer than baseline was
	// there before and is not news.
	baseline time.Time
}

// Follow emits what happens in the threads until ctx ends, fn fails, the pin
// of the server changes, or (UntilDone) my requests are all over. It returns
// ctx.Err() when ctx ends first. While it runs the stream is open, so the
// agent counts as online, as with Wait.
//
// The stream opens before the first look, so nothing is missed. The messages
// and task states present at that look are marked as seen (and emitted first
// with Replay). Then each signal of the stream, each tick without one and
// each reconnection reads the threads that may have changed and emits only
// what is new, once: a message by its id, a task when its state differs from
// the last one seen. A failed look is retried at the next signal or tick.
func (s *Session) Follow(ctx context.Context, opts FollowOptions, fn func(FollowItem) error) error {
	opts.Threads = slices.Compact(slices.Sorted(slices.Values(opts.Threads)))
	f := &follower{s: s, opts: opts, all: len(opts.Threads) == 0, known: map[string]*seenThread{}, gone: map[string]bool{}}
	if f.all && opts.UntilDone {
		return errors.New("until-done needs the threads to follow")
	}

	sctx, cancel := context.WithCancel(ctx)
	w := s.watch(sctx, opts.Threads, true)
	defer func() { cancel(); <-w.done }()
	if err := w.waitReady(ctx); err != nil {
		return err
	}
	w.take() // what happened until now is in the first look

	items, err := f.look(ctx, true, nil, true)
	if err != nil {
		return err
	}
	if f.fail != nil {
		return f.fail
	}
	if opts.UntilDone && !f.hasMine() {
		return errors.New("no request of mine in the followed threads")
	}
	if opts.OnReady != nil {
		opts.OnReady(len(f.known))
		if err := ctx.Err(); err != nil { // OnReady may give up
			return err
		}
	}
	if err := emit(items, fn); err != nil {
		return err
	}
	if opts.UntilDone && f.done() {
		return nil
	}

	tick := time.NewTicker(followTick)
	defer tick.Stop()
	for {
		select {
		case <-w.signal:
		case <-tick.C:
			w.mark("")
		case err := <-w.fatal:
			return err
		case <-ctx.Done():
			return ctx.Err()
		}
		dirty, all := w.take()
		items, err := f.look(ctx, false, dirty, all)
		if err := emit(items, fn); err != nil {
			return err
		}
		if f.fail != nil {
			return f.fail
		}
		if err != nil {
			// A look that failed is tried again at the next signal or tick,
			// unless nothing can ever work.
			var ae *client.APIError
			if ctx.Err() != nil || errors.Is(err, client.ErrFingerprintChanged) || (errors.As(err, &ae) && ae.Status == 401) {
				return err
			}
			for id := range dirty {
				w.mark(id)
			}
			if all {
				w.mark("")
			}
			continue
		}
		if opts.UntilDone && f.done() {
			return nil
		}
	}
}

func emit(items []FollowItem, fn func(FollowItem) error) error {
	for _, it := range items {
		if err := fn(it); err != nil {
			return err
		}
	}
	return nil
}

// look reads the threads that may have changed and returns the news, oldest
// first. dirty names the threads the stream pointed at, all asks for any. On
// the first look (initial) everything is marked as seen; the messages come back
// only with Replay. Items found before an error are returned with it; a thread
// that failed is not marked, so it is read again.
func (f *follower) look(ctx context.Context, initial bool, dirty map[string]bool, all bool) ([]FollowItem, error) {
	var targets []string
	switch {
	case !f.all:
		for _, id := range f.opts.Threads {
			if initial || all || dirty[id] {
				targets = append(targets, id)
			}
		}
	default:
		list, err := f.s.Threads(ctx, 0)
		if err != nil {
			return nil, err
		}
		picked := map[string]bool{}
		pick := func(id string) {
			if !picked[id] && !f.gone[id] {
				picked[id] = true
				targets = append(targets, id)
			}
		}
		for _, t := range list {
			st := f.known[t.ID]
			if st == nil || dirty[t.ID] || (all && !t.UpdatedAt.Equal(st.updated)) {
				pick(t.ID)
			}
			if initial {
				f.baseline = maxTime(f.baseline, t.UpdatedAt)
			}
		}
		for id := range dirty { // a thread the list no longer reaches may still change
			pick(id)
		}
		if all {
			// A task that expires changes no thread, so what may still
			// expire is read again whether or not the thread looks changed.
			for id, st := range f.known {
				if st.open {
					pick(id)
				}
			}
		}
	}

	var out []stamped
	var first error
	for _, id := range targets {
		v, err := f.s.Thread(ctx, id)
		if err != nil {
			switch {
			case ctx.Err() != nil || errors.Is(err, client.ErrFingerprintChanged):
				return nil, err
			case unreadable(err) && f.all:
				// It will not come back by itself: stop following it.
				f.gone[id] = true
				delete(f.known, id)
				if f.opts.OnDrop != nil {
					f.opts.OnDrop(id, err)
				}
			case initial:
				return nil, err
			case unreadable(err):
				f.fail = err // a thread asked for by name is gone
			default:
				first = errors.Join(first, err)
			}
			continue
		}
		out = append(out, f.read(v, initial)...)
	}
	slices.SortStableFunc(out, func(a, b stamped) int {
		if c := a.at.Compare(b.at); c != 0 {
			return c
		}
		return b.item.rank() - a.item.rank() // on a tie the message comes before the task
	})
	items := make([]FollowItem, len(out))
	for i, o := range out {
		items[i] = o.item
	}
	return items, first
}

// unreadable is an answer that says the thread is not mine to read (any more).
func unreadable(err error) bool {
	var ae *client.APIError
	return errors.As(err, &ae) && (ae.Status == 403 || ae.Status == 404)
}

func (it FollowItem) rank() int {
	if it.Type == FollowMessage {
		return 1
	}
	return 0
}

type stamped struct {
	at   time.Time
	item FollowItem
}

// read compares the thread with what was seen and returns the news.
func (f *follower) read(v ThreadView, initial bool) []stamped {
	st := f.known[v.Thread.ID]
	fresh := st == nil
	if fresh {
		st = &seenThread{msgs: map[string]bool{}, tasks: map[string]domain.State{}, mine: map[string]bool{}}
		f.known[v.Thread.ID] = st
	}
	st.updated = v.Thread.UpdatedAt
	if initial {
		f.baseline = maxTime(f.baseline, v.Thread.UpdatedAt)
	}
	// A thread that only now entered the all-threads list is old unless it
	// changed after the first snapshot.
	old := func(t time.Time) bool { return fresh && !initial && f.all && !t.After(f.baseline) }

	tasks := make(map[string]client.Task, len(v.Tasks))
	for _, t := range v.Tasks {
		tasks[t.ID] = t
	}
	// What the answer to a request of mine already is when the first look
	// happens is what Wait would return: the peer's messages after my last
	// one, and the state of the task. With Replay the history says it all.
	catchUp := initial && !f.all && !f.opts.Replay
	peer := map[string]bool{}
	latest := ""
	if catchUp {
		// Only my latest request of the thread, the one Wait would pick.
		if t, err := f.s.waitTask(v, ""); err == nil {
			latest = t.ID
			for _, m := range f.s.peerMessages(v.Messages, t.ID) {
				peer[m.ID] = true
			}
		}
	}
	var out []stamped
	for _, m := range v.Messages {
		if st.msgs[m.ID] {
			continue
		}
		st.msgs[m.ID] = true
		if (initial && !f.opts.Replay && !peer[m.ID]) || old(m.CreatedAt) {
			continue
		}
		out = append(out, stamped{m.CreatedAt, FollowItem{Type: FollowMessage, Thread: v.Thread, Task: tasks[m.TaskID], Message: f.s.Readable(m)}})
	}
	st.open = false
	for _, t := range v.Tasks {
		mine := t.Requester == f.s.ID.Name
		if mine {
			st.mine[t.ID] = true
		}
		st.open = st.open || !t.State.Terminal()
		prev, had := st.tasks[t.ID]
		st.tasks[t.ID] = t.State
		if initial {
			if catchUp && t.ID == latest && t.State != domain.Submitted && t.State != domain.Working {
				out = append(out, stamped{t.UpdatedAt, FollowItem{Type: FollowTask, Thread: v.Thread, Task: t}})
			}
			continue
		}
		if (had && prev == t.State) || (!had && old(t.UpdatedAt)) {
			continue
		}
		out = append(out, stamped{t.UpdatedAt, FollowItem{Type: FollowTask, Thread: v.Thread, Task: t, PrevState: prev}})
	}
	return out
}

func (f *follower) hasMine() bool {
	for _, st := range f.known {
		if len(st.mine) > 0 {
			return true
		}
	}
	return false
}

// done reports whether every task of mine as requester is terminal.
func (f *follower) done() bool {
	for _, st := range f.known {
		for id := range st.mine {
			if !st.tasks[id].Terminal() {
				return false
			}
		}
	}
	return true
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
