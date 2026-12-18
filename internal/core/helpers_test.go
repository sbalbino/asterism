package core_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"asterism/internal/client"
	"asterism/internal/core"
	"asterism/internal/domain"
)

func removeState(t *testing.T, s *core.Session) {
	t.Helper()
	if err := os.Remove(filepath.Join(s.Home.Dir, "state.json")); err != nil {
		t.Fatal(err)
	}
}

func stateExists(s *core.Session) bool {
	_, ok, _ := s.Home.LoadState()
	return ok
}

// ask opens a direct request from a to "bob"-like name in the given mode.
func ask(t *testing.T, a *core.Session, to string, mode domain.Mode, body string) (client.Thread, client.Task) {
	t.Helper()
	th, _, task, err := a.NewThread(context.Background(), core.NewThread{To: to, Title: "t", Body: body, Mode: mode})
	if err != nil || task == nil {
		t.Fatalf("NewThread = %v %v", task, err)
	}
	return th, *task
}

// take has b accept the task in mode and run Process with the fake claude.
func take(t *testing.T, b *core.Session, taskID string, mode domain.Mode) core.Outcome {
	t.Helper()
	ctx := context.Background()
	if _, err := b.AcceptWith(ctx, taskID, core.AcceptIn{Mode: mode}); err != nil {
		t.Fatal(err)
	}
	return process(t, b, taskID)
}

func process(t *testing.T, b *core.Session, taskID string) core.Outcome {
	t.Helper()
	out, err := b.Process(context.Background(), taskID, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func taskOf(t *testing.T, s *core.Session, id string) client.Task {
	t.Helper()
	task, err := s.API.Task(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return task
}

// lastMsg is the last message of the thread, as the server stores it.
func lastMsg(t *testing.T, s *core.Session, threadID string) client.Message {
	t.Helper()
	_, ms, _, err := s.API.Thread(context.Background(), threadID)
	if err != nil || len(ms) == 0 {
		t.Fatalf("thread = %v %v", ms, err)
	}
	return ms[len(ms)-1]
}
