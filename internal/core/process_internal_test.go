package core

import (
	"context"
	"errors"
	"testing"

	"asterism/internal/client"
	"asterism/internal/home"
	"asterism/internal/runner"
)

// TestEvaluateMeFailure: a failure to load my own profile comes back as a
// meError (which Process returns as an error, with no refusal draft, and
// AcceptEvaluated does not blame on the evaluator), without running anything.
func TestEvaluateMeFailure(t *testing.T) {
	s := &Session{API: client.New("127.0.0.1:1", "", "tok"), Home: home.Home{Dir: t.TempDir()}}
	_, err := s.evaluate(context.Background(), home.Profile{}, runner.Input{}, nil)
	var me *meError
	if err == nil || !errors.As(err, &me) {
		t.Fatalf("err = %v, want a meError", err)
	}
	var ef *EvalFailedError
	if errors.As(err, &ef) {
		t.Fatal("blamed the evaluator")
	}
}
