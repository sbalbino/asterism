package core

import (
	"context"
	"errors"
	"regexp"
	"time"

	"asterism/internal/client"
	"asterism/internal/home"
)

// ConnState is where the poller stands with the server's real-time channel.
type ConnState int

const (
	ConnConnecting ConnState = iota // looking up the server
	ConnCatchingUp                  // stream open, replaying what was missed
	ConnLive                        // stream open and up to date
	ConnPolling                     // no stream: reading /events over REST
	ConnPinChanged                  // the server certificate changed; the poller stopped
)

// Poller follows the event feed and tells the caller what is new. It reads the
// real-time stream when the server offers one and falls back to polling
// /events otherwise. Callbacks run on the poller's goroutine; nil ones are
// ignored.
type Poller struct {
	S        *Session
	Interval time.Duration // polling period and longest reconnect wait; default 60s
	Notify   func([]Notice)
	OnChange func()
	OnStatus func(err error)
	OnConn   func(state ConnState, port int) // port is the stream port, 0 when there is none
	OnEvents func([]client.Event)
}

// Run follows the feed until ctx ends or the server fingerprint changes.
func (p *Poller) Run(ctx context.Context) {
	iv := p.Interval
	if iv <= 0 {
		iv = time.Minute
	}
	st, exists, err := p.S.Home.LoadState()
	cursor := st.Cursor
	ready := exists && err == nil
	if err != nil {
		p.status(err)
	}
	bo := Backoff{Limit: iv}
	var last FailureFilter // repeats of a failure are not reported again
	for {
		if ctx.Err() != nil {
			return
		}
		p.conn(ConnConnecting, 0)
		var err error
		if !ready {
			// First start: the history must not notify.
			if cursor, err = p.S.DrainCursor(ctx); err == nil {
				if err = p.S.Home.SaveState(home.State{Cursor: cursor}); err == nil {
					ready = true
				}
			}
		}
		port, noStream := 0, false
		if err == nil {
			var info client.Info
			if info, err = p.S.API.Info(ctx); err == nil {
				port, noStream = info.StreamPort, info.StreamPort == 0
			}
		}
		if err == nil && port > 0 {
			p.conn(ConnCatchingUp, port)
			err = p.S.API.Stream(ctx, port, cursor, func(se client.StreamEvent) error {
				switch se.Kind {
				case "ready":
					bo.Reset()
					p.conn(ConnLive, port)
					p.report(&last, nil)
				case "event":
					if se.Event.ID <= cursor {
						return nil // already seen
					}
					var err error
					cursor, err = p.deliver(cursor, []client.Event{se.Event}, se.Event.ID, p.taskCache(ctx))
					return err
				}
				return nil
			})
		}
		if ctx.Err() != nil {
			return
		}
		if p.pinChanged(err) {
			return
		}
		// No stream, or it ended: one REST read closes the gap.
		p.conn(ConnPolling, port)
		if ready {
			cursor, err = p.poll(ctx, cursor)
			if ctx.Err() != nil {
				return
			}
		}
		p.report(&last, err)
		if p.pinChanged(err) {
			return
		}
		wait := iv // the server answered that it has no stream: just poll on the period
		if !noStream {
			// Stream ended or the server did not answer: try again soon.
			wait = bo.Next()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// Backoff is the wait before something is tried again: 1s, doubling up to
// Limit, back to 1s after Reset (the first success). Fail/Blocked turn it into
// a gate: after a failure nothing should be tried until the wait is over.
type Backoff struct {
	Limit time.Duration
	cur   time.Duration
	until time.Time
}

// Next returns the next wait and doubles the following one.
func (b *Backoff) Next() time.Duration {
	if b.cur <= 0 {
		b.cur = min(time.Second, b.Limit)
	}
	w := b.cur
	b.cur = min(b.cur*2, b.Limit)
	return w
}

// Reset goes back to the first wait and opens the gate.
func (b *Backoff) Reset() { b.cur, b.until = 0, time.Time{} }

// Fail records a failure at now: the gate stays closed for Next().
func (b *Backoff) Fail(now time.Time) { b.until = now.Add(b.Next()) }

// Blocked reports whether the gate is still closed at now.
func (b *Backoff) Blocked(now time.Time) bool { return now.Before(b.until) }

// FailureFilter tells which failures are worth reporting: the first, a
// different one, and the recovery after a failure. Repeats are not. Failures
// are compared by message without the local port ("read tcp 10.0.0.5:54012->"),
// which changes at every attempt.
type FailureFilter struct {
	last   string
	failed bool
}

var localPort = regexp.MustCompile(`:\d+->`)

// Report records err (nil is a success) and says whether to tell about it.
func (f *FailureFilter) Report(err error) bool {
	if err == nil {
		was := f.failed
		f.last, f.failed = "", false
		return was
	}
	key := localPort.ReplaceAllString(err.Error(), "->")
	if f.failed && key == f.last {
		return false
	}
	f.last, f.failed = key, true
	return true
}

// report passes err to OnStatus unless it repeats the last reported failure;
// a success after a failure is reported once (nil), a success after a success
// not at all.
func (p *Poller) report(f *FailureFilter, err error) {
	if f.Report(err) {
		p.status(err)
	}
}

func (p *Poller) pinChanged(err error) bool {
	if !errors.Is(err, client.ErrFingerprintChanged) {
		return false
	}
	p.conn(ConnPinChanged, 0)
	p.status(err)
	return true
}

func (p *Poller) status(err error) {
	if p.OnStatus != nil {
		p.OnStatus(err)
	}
}

func (p *Poller) conn(s ConnState, port int) {
	if p.OnConn != nil {
		p.OnConn(s, port)
	}
}

// taskCache returns a task lookup that asks the server once per task.
func (p *Poller) taskCache(ctx context.Context) func(string) (client.Task, error) {
	cache := map[string]client.Task{}
	return func(id string) (client.Task, error) {
		if t, ok := cache[id]; ok {
			return t, nil
		}
		t, err := p.S.API.Task(ctx, id)
		if err == nil {
			cache[id] = t
		}
		return t, err
	}
}

// deliver classifies evs, persists the cursor cur and reports them. It returns
// the cursor to continue from.
func (p *Poller) deliver(cursor int64, evs []client.Event, cur int64, task func(string) (client.Task, error)) (int64, error) {
	var notices []Notice
	for _, ev := range evs {
		if n, ok := Classify(ev, p.S.ID.Name, task); ok {
			notices = append(notices, n)
		}
	}
	if cur != cursor {
		if err := p.S.Home.SaveState(home.State{Cursor: cur}); err != nil {
			return cursor, err
		}
		cursor = cur
	}
	if len(notices) > 0 && p.Notify != nil {
		p.Notify(notices)
	}
	if len(evs) > 0 {
		if p.OnEvents != nil {
			p.OnEvents(evs)
		}
		if p.OnChange != nil {
			p.OnChange()
		}
	}
	return cursor, nil
}

// poll reads every pending page, persisting the cursor after each one.
func (p *Poller) poll(ctx context.Context, cursor int64) (int64, error) {
	task := p.taskCache(ctx)
	for {
		evs, cur, more, err := p.S.API.Events(ctx, cursor, 500)
		if err != nil {
			return cursor, err
		}
		if cursor, err = p.deliver(cursor, evs, cur, task); err != nil {
			return cursor, err
		}
		if !more {
			return cursor, nil
		}
	}
}
