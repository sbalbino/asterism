package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"asterism/internal/cli"
)

// syncBuf is a buffer a running command writes to while the test reads it.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// watching is an asterism command that keeps running in the background.
type watching struct {
	out  *syncBuf
	errb *syncBuf // stderr: the text mode says there that it is ready
	done chan error
	stop context.CancelFunc
}

func (u user) start(args ...string) *watching {
	u.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	w := &watching{out: &syncBuf{}, errb: &syncBuf{}, done: make(chan error, 1), stop: cancel}
	u.t.Cleanup(cancel)
	go func() {
		w.done <- cli.Run(ctx, append([]string{"--home", u.home}, args...), func(string) string { return "" },
			strings.NewReader(""), w.out, w.errb)
	}()
	return w
}

// until waits for the output to hold want.
func (w *watching) until(t *testing.T, want string) {
	t.Helper()
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if strings.Contains(w.out.String(), want) {
			return
		}
	}
	t.Fatalf("output lacks %q:\n%s", want, w.out.String())
}

// ready waits for the text mode to say it watches.
func (w *watching) ready(t *testing.T) {
	t.Helper()
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if strings.Contains(w.errb.String(), "watching ") {
			return
		}
	}
	t.Fatalf("not ready: %q", w.errb.String())
}

func (w *watching) wait(t *testing.T) error {
	t.Helper()
	select {
	case err := <-w.done:
		return err
	case <-time.After(15 * time.Second):
		t.Fatalf("the command did not end:\n%s", w.out.String())
	}
	return nil
}

func TestWatchJSONUntilDone(t *testing.T) {
	alice, bob := pair(t)
	var nt newOut
	alice.js(&nt, "new", "--to", "bob", "--title", "first", "--body", "hello there")

	w := alice.start("watch", nt.Thread.ID, "--json", "--until-done")
	w.until(t, `{"type":"ready","threads":1}`+"\n")
	bob.ok("accept", nt.Task.ID, "--mode", "auto") // the answer leaves by itself
	if err := w.wait(t); err != nil {              // --until-done: the request is over
		t.Fatal(err)
	}

	lines := strings.Split(strings.TrimSpace(w.out.String()), "\n")
	var types []string
	var reply struct {
		Type, Thread, Title, Task string
		Message                   struct{ ID, Sender, Kind, Via, Created_At, Body string }
	}
	var last struct{ State, Prev_State, Task string }
	for _, l := range lines {
		var o map[string]any
		if err := json.Unmarshal([]byte(l), &o); err != nil {
			t.Fatalf("invalid JSON line %q: %v", l, err)
		}
		types = append(types, o["type"].(string))
		switch o["type"] {
		case "message":
			if err := json.Unmarshal([]byte(l), &reply); err != nil {
				t.Fatal(err)
			}
		case "task":
			if err := json.Unmarshal([]byte(l), &last); err != nil {
				t.Fatal(err)
			}
		}
	}
	if types[0] != "ready" || strings.Join(types[1:], ",") != "task,message,task" && strings.Join(types[1:], ",") != "task,task,message" {
		t.Fatalf("lines = %v\n%s", types, w.out.String())
	}
	if reply.Thread != nt.Thread.ID || reply.Title != "first" || reply.Task != nt.Task.ID || reply.Message.Sender != "bob" ||
		reply.Message.Kind != "response" || reply.Message.Via != "auto" || reply.Message.Created_At == "" || !strings.Contains(reply.Message.Body, "fake-answer") {
		t.Fatalf("message line = %+v", reply)
	}
	if last.State != "completed" || last.Task != nt.Task.ID {
		t.Fatalf("task line = %+v", last)
	}
}

func TestWatchText(t *testing.T) {
	alice, bob := pair(t)
	var nt newOut
	alice.js(&nt, "new", "--to", "bob", "--title", "first", "--body", "hello there")

	w := alice.start("watch", nt.Thread.ID)
	w.ready(t)
	bob.ok("accept", nt.Task.ID, "--mode", "auto")
	w.until(t, nt.Task.ID+": working → completed")
	w.stop()
	if err := w.wait(t); err != nil { // an interrupt is a clean end
		t.Fatal(err)
	}
	out := w.out.String()
	if !strings.Contains(out, " "+nt.Thread.ID+" bob (response) via auto task "+nt.Task.ID+"\n  fake-answer\n") ||
		!strings.Contains(out, nt.Task.ID+": submitted → working") {
		t.Fatalf("watch output:\n%s", out)
	}

	// The assignee reads the history: the request of alice stays in the app, his own answer is shown.
	out, err := bob.run("watch", nt.Thread.ID, "--replay", "--timeout", "500ms")
	if err != nil {
		t.Fatal(err)
	}
	// (the fake agent echoes the prompt, so its answer holds the request: look at the request block only)
	if !strings.Contains(out, "alice (request) task "+nt.Task.ID+"\n  [request from alice: hidden from agents; to read it run: asterism show "+nt.Thread.ID+" --include-requests]\n[") || !strings.Contains(out, "bob (response)") {
		t.Fatalf("replay output:\n%s", out)
	}
}

func TestWatchAllThreadsAndErrors(t *testing.T) {
	alice, bob := pair(t)

	// --timeout is a clean end, with nothing to show
	start := time.Now()
	if out, err := alice.run("watch", "--timeout", "400ms"); err != nil || out != "" {
		t.Fatalf("watch --timeout = %q, %v", out, err)
	} else if d := time.Since(start); d > 5*time.Second {
		t.Errorf("returned after %v", d)
	}

	// a thread that does not exist is an error before anything is printed
	if out, err := alice.run("watch", "thr_nope", "--json", "--timeout", "5s"); err == nil || out != "" {
		t.Fatalf("watch of an unknown thread = %q, %v", out, err)
	}
	// --until-done needs a thread
	if _, err := alice.run("watch", "--until-done"); err == nil || !strings.Contains(err.Error(), "until-done") {
		t.Fatalf("until-done without a thread: %v", err)
	}
	if _, err := alice.run("watch", "--timeout", "soon"); err == nil {
		t.Error("an invalid timeout was accepted")
	}

	// without THREAD a thread opened later is followed
	w := bob.start("watch", "--json")
	w.until(t, `{"type":"ready","threads":0}`)
	var nt newOut
	alice.js(&nt, "new", "--to", "bob", "--title", "later", "--body", "the secret request")
	w.until(t, `"task":"`+nt.Task.ID+`"`)
	w.until(t, "[request from alice: hidden from agents; to read it run: asterism show "+nt.Thread.ID+" --include-requests]")
	if strings.Contains(w.out.String(), "the secret request") {
		t.Fatalf("the request leaked:\n%s", w.out.String())
	}
}

// new, the answer, and only then watch: the answer is not lost.
func TestWatchAfterTheAnswer(t *testing.T) {
	alice, bob := pair(t)
	var nt newOut
	alice.js(&nt, "new", "--to", "bob", "--title", "first", "--body", "hello there")
	bob.ok("accept", nt.Task.ID, "--mode", "auto")

	out, err := alice.run("watch", nt.Thread.ID, "--json", "--until-done")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 3 || lines[0] != `{"type":"ready","threads":1}` ||
		!strings.HasPrefix(lines[1], `{"type":"message"`) || !strings.Contains(lines[1], "fake-answer") ||
		!strings.Contains(lines[2], `"state":"completed","prev_state":""`) {
		t.Fatalf("output:\n%s", out)
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("closed pipe") }

// If the reader of the output is gone before "ready", watch ends at once.
func TestWatchReadyWriteFails(t *testing.T) {
	alice, _ := pair(t)
	var nt newOut
	alice.js(&nt, "new", "--to", "bob", "--title", "first", "--body", "hello there")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	start := time.Now()
	err := cli.Run(ctx, []string{"--home", alice.home, "watch", nt.Thread.ID, "--json"}, func(string) string { return "" },
		strings.NewReader(""), failWriter{}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "closed pipe") || time.Since(start) > 5*time.Second {
		t.Fatalf("err = %v after %v", err, time.Since(start))
	}
}

// A request continued in the thread while watch runs is a task of its own:
// watch reports it, and --until-done waits for both.
func TestWatchSeveralTasksInOneThread(t *testing.T) {
	alice, bob := pair(t)
	var nt, c newOut
	alice.js(&nt, "new", "--to", "bob", "--title", "first", "--body", "one")

	w := alice.start("watch", nt.Thread.ID, "--json", "--until-done")
	w.until(t, `{"type":"ready","threads":1}`+"\n")
	alice.js(&c, "new", "--thread", nt.Thread.ID, "--body", "two")
	w.until(t, `"task":"`+c.Task.ID+`"`)
	bob.ok("accept", nt.Task.ID, "--mode", "auto")
	w.until(t, `"state":"completed"`)
	select {
	case err := <-w.done:
		t.Fatalf("watch ended with the second task open: %v\n%s", err, w.out.String())
	case <-time.After(300 * time.Millisecond):
	}
	bob.ok("accept", c.Task.ID, "--mode", "auto")
	if err := w.wait(t); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(w.out.String(), `"state":"completed"`); n != 2 {
		t.Fatalf("%d completed lines:\n%s", n, w.out.String())
	}
}
