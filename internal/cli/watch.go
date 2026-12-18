package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"time"

	"asterism/internal/core"
	"asterism/internal/domain"
)

// watchMessage and the lines below are the JSON Lines of watch --json.
type watchMessage struct {
	ID        string             `json:"id"`
	Sender    string             `json:"sender"`
	Kind      domain.MessageKind `json:"kind"`
	Via       domain.Via         `json:"via,omitempty"`
	CreatedAt time.Time          `json:"created_at"`
	Body      string             `json:"body"`
}

type watchMessageLine struct {
	Type    string       `json:"type"`
	Thread  string       `json:"thread"`
	Title   string       `json:"title"`
	Task    string       `json:"task,omitempty"`
	Message watchMessage `json:"message"`
}

type watchTaskLine struct {
	Type      string       `json:"type"`
	Thread    string       `json:"thread"`
	Title     string       `json:"title"`
	Task      string       `json:"task"`
	State     domain.State `json:"state"`
	PrevState domain.State `json:"prev_state"`
}

// writeWatchJSON writes one line per item; the body of a request or context
// from someone else is already hidden by the core.
func writeWatchJSON(e *env, it core.FollowItem) error {
	var line any
	if it.Type == core.FollowMessage {
		m := it.Message
		line = watchMessageLine{"message", it.Thread.ID, it.Thread.Title, m.TaskID,
			watchMessage{m.ID, m.Sender, m.Kind, m.Via, m.CreatedAt, m.Body}}
	} else {
		line = watchTaskLine{"task", it.Thread.ID, it.Thread.Title, it.Task.ID, it.Task.State, it.PrevState}
	}
	b, err := json.Marshal(line)
	if err != nil {
		return err
	}
	_, err = e.stdout.Write(append(b, '\n')) // one write per line: nothing waits in a buffer
	return err
}

// writeWatchText writes one block per item, in the style of show. The body is
// indented, so that it can never pass for the header of another block.
func writeWatchText(e *env, it core.FollowItem) error {
	if it.Type == core.FollowTask {
		_, err := fmt.Fprintf(e.stdout, "[%s] %s task %s: %s → %s\n", stamp(it.Task.UpdatedAt), it.Thread.ID, it.Task.ID, orDash(string(it.PrevState)), it.Task.State)
		return err
	}
	m := it.Message
	via := ""
	if m.Via == domain.Person {
		via = " written by the person"
	} else if m.Via != "" {
		via = " via " + safe(string(m.Via), false)
	}
	task := ""
	if m.TaskID != "" {
		task = " task " + m.TaskID
	}
	_, err := fmt.Fprintf(e.stdout, "[%s] %s %s (%s)%s%s\n%s\n", stamp(m.CreatedAt), it.Thread.ID, safe(m.Sender, false), m.Kind, via, task, indent(safe(m.Body, true)))
	return err
}

func cmdWatch(e *env, args []string) error {
	var timeout string
	var replay, untilDone bool
	const use = "watch [THREAD...] [--replay] [--timeout D] [--until-done] [--json]"
	_, pos, err := e.parse("watch", args, func(fs *flag.FlagSet) {
		fs.BoolVar(&replay, "replay", false, "print the messages that already exist first")
		fs.StringVar(&timeout, "timeout", "", "stop (successfully) after this long, e.g. 10m (default: until interrupted)")
		fs.BoolVar(&untilDone, "until-done", false, "stop when every request of yours in the THREADs is over")
	})
	if err != nil {
		return err
	}
	if untilDone && len(pos) == 0 {
		return fmt.Errorf("usage: asterism %s: --until-done needs at least one THREAD", use)
	}
	ctx, cancel := context.WithCancel(e.ctx)
	defer cancel()
	if timeout != "" {
		d, err := time.ParseDuration(timeout)
		if err != nil || d <= 0 {
			return fmt.Errorf("invalid --timeout %q (example: 10m)", timeout)
		}
		var stop context.CancelFunc
		ctx, stop = context.WithTimeout(ctx, d)
		defer stop()
	}
	s, err := e.session()
	if err != nil {
		return err
	}
	write := writeWatchText
	if e.json {
		write = writeWatchJSON
	}
	var werr error
	opts := core.FollowOptions{Threads: pos, Replay: replay, UntilDone: untilDone,
		OnReady: func(n int) {
			notice := e.updateNotice()
			if e.json {
				_, werr = fmt.Fprintf(e.stdout, "{\"type\":\"ready\",\"threads\":%d}\n", n)
				if werr == nil && notice != "" {
					var b []byte
					if b, werr = json.Marshal(map[string]string{"type": "notice", "message": notice}); werr == nil {
						_, werr = e.stdout.Write(append(b, '\n'))
					}
				}
				if werr != nil {
					cancel() // nobody reads the output: there is nothing to watch for
				}
			} else {
				fmt.Fprintf(e.stderr, "watching %d thread(s); stop with Ctrl-C\n", n)
				if notice != "" {
					fmt.Fprintln(e.stdout, notice)
				}
			}
		},
		OnDrop: func(id string, err error) {
			fmt.Fprintf(e.stderr, "no longer following %s: %s\n", safe(id, false), safe(err.Error(), false))
		}}
	err = s.Follow(ctx, opts, func(it core.FollowItem) error { return write(e, it) })
	switch {
	case werr != nil:
		return werr
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return nil // SIGINT, SIGTERM or --timeout: a clean end
	}
	return err
}
