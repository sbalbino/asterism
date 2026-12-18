package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"asterism/internal/client"
	"asterism/internal/domain"
)

// waitTick is how often Wait looks at the thread without any stream signal.
const waitTick = time.Minute

// streamReadyWait is how long Wait waits for the stream before it goes on
// with polling alone.
const streamReadyWait = 5 * time.Second

// WaitResult is what Wait found when the task needed attention.
type WaitResult struct {
	Thread   client.Thread
	Task     client.Task
	Messages []client.Message // the peer's messages on the task after my last one
	Queued   bool             // a message of mine for the task is still in the outbox
}

// Wait blocks until the task is terminal or asks me for input, and returns
// the thread, the task and what the peer said since my last message. taskID
// may be empty: the task is then my latest request on the thread. A task in
// input-required whose answer already waits in the outbox does not wake it:
// I am the one to act. It returns ctx.Err() when ctx ends first.
func (s *Session) Wait(ctx context.Context, threadID, taskID string) (WaitResult, error) {
	v, err := s.Thread(ctx, threadID)
	if err != nil {
		return WaitResult{}, err
	}
	task, err := s.waitTask(v, taskID)
	if err != nil {
		return WaitResult{}, err
	}

	// The stream opens before the first look, so nothing that happens from
	// now on is missed.
	sctx, cancel := context.WithCancel(ctx)
	w := s.watch(sctx, []string{threadID}, false)
	defer func() { cancel(); <-w.done }()
	if err := w.waitReady(ctx); err != nil {
		return WaitResult{}, err
	}

	tick := time.NewTicker(waitTick)
	defer tick.Stop()
	for {
		if v, err = s.Thread(ctx, threadID); err != nil {
			return WaitResult{}, err
		}
		for _, t := range v.Tasks {
			if t.ID == task.ID {
				task = t
			}
		}
		_, oerr := s.Home.LoadOutbox(task.ID)
		queued := oerr == nil
		if oerr != nil && !errors.Is(oerr, os.ErrNotExist) {
			return WaitResult{}, oerr
		}
		if task.State.Terminal() || (task.State == domain.InputRequired && !queued) {
			return WaitResult{Thread: v.Thread, Task: task, Messages: s.peerMessages(v.Messages, task.ID), Queued: queued}, nil
		}
		select {
		case <-w.signal:
		case <-tick.C:
		case err := <-w.fatal:
			return WaitResult{}, err
		case <-ctx.Done():
			return WaitResult{}, ctx.Err()
		}
	}
}

// waitTask picks the task to wait for: taskID, or my latest request.
func (s *Session) waitTask(v ThreadView, taskID string) (client.Task, error) {
	var found *client.Task
	for i, t := range v.Tasks {
		switch {
		case taskID != "":
			if t.ID == taskID {
				found = &v.Tasks[i]
			}
		case t.Requester == s.ID.Name && (found == nil || !t.CreatedAt.Before(found.CreatedAt)):
			found = &v.Tasks[i]
		}
	}
	switch {
	case found != nil:
		return *found, nil
	case taskID != "":
		return client.Task{}, fmt.Errorf("task %s is not in thread %s", taskID, v.Thread.ID)
	}
	return client.Task{}, errors.New("no request of mine in this thread")
}

// peerMessages are the messages of the task from others after my last one.
func (s *Session) peerMessages(ms []client.Message, taskID string) []client.Message {
	var out []client.Message
	for _, m := range ms {
		if m.TaskID != taskID {
			continue
		}
		if m.Sender == s.ID.Name {
			out = nil
			continue
		}
		out = append(out, m)
	}
	return out
}

// watcher follows the stream in the background, for some threads or for all.
type watcher struct {
	signal chan struct{} // something happened, or the stream came back
	ready  chan struct{} // closed on the first "ready", or when there is no stream
	fatal  chan error    // the stream cannot go on (the pin changed)
	done   chan struct{} // closed when the goroutine has ended

	mu    sync.Mutex
	dirty map[string]bool // threads the events named since the last take
	all   bool            // something happened that no thread names
}

// mark records that a thread changed ("" means any of them) without waking
// the reader: it is how a failed look is remembered for the next signal.
func (w *watcher) mark(threadID string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if threadID == "" {
		w.all = true
	} else {
		w.dirty[threadID] = true
	}
}

func (w *watcher) ping(threadID string) {
	w.mark(threadID)
	select {
	case w.signal <- struct{}{}:
	default:
	}
}

// take returns what changed since the last take, and forgets it.
func (w *watcher) take() (threads map[string]bool, all bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	threads, all = w.dirty, w.all
	w.dirty, w.all = map[string]bool{}, false
	return threads, all
}

// eventThread says what an event of thread id (may be empty) means to a
// watcher of the threads in want (empty: all): the thread to mark, "" for any.
func eventThread(want map[string]bool, orphans bool, id string) (mark string, ok bool) {
	switch {
	case id == "":
		return "", orphans
	case len(want) == 0 || want[id]:
		return id, true
	}
	return "", false
}

// waitReady blocks until the stream is open, or has been given up for lack of
// it (streamReadyWait), so that nothing from now on is missed.
func (w *watcher) waitReady(ctx context.Context) error {
	select {
	case <-w.ready:
	case <-time.After(streamReadyWait):
	case err := <-w.fatal:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
	return nil
}

// watch opens the stream at the present and reconnects with backoff when it
// drops, until ctx ends. Only events of the given threads count (all of them
// when threads is empty). An event that names no thread counts as "any" when
// orphans is set, and is ignored otherwise. After a reconnection the signal
// also fires for any, because the events of the gap are lost.
func (s *Session) watch(ctx context.Context, threads []string, orphans bool) *watcher {
	w := &watcher{
		signal: make(chan struct{}, 1), ready: make(chan struct{}),
		fatal: make(chan error, 1), done: make(chan struct{}), dirty: map[string]bool{},
	}
	want := make(map[string]bool, len(threads))
	for _, id := range threads {
		want[id] = true
	}
	go func() {
		defer close(w.done)
		bo, opened := Backoff{Limit: waitTick}, false
		for ctx.Err() == nil {
			info, err := s.API.Info(ctx)
			if err == nil && info.StreamPort > 0 {
				err = s.API.Stream(ctx, info.StreamPort, -1, func(se client.StreamEvent) error {
					switch se.Kind {
					case "ready":
						bo.Reset()
						if !opened {
							opened = true
							close(w.ready)
						}
						w.ping("")
					case "event":
						if id, ok := eventThread(want, orphans, se.Event.ContextID); ok {
							w.ping(id)
						}
					}
					return nil
				})
			} else if err == nil {
				// No stream on this server: the caller polls on its tick.
				if !opened {
					close(w.ready)
				}
				return
			}
			if errors.Is(err, client.ErrFingerprintChanged) {
				w.fatal <- err
				return
			}
			select {
			case <-ctx.Done():
			case <-time.After(bo.Next()):
			}
		}
	}()
	return w
}
