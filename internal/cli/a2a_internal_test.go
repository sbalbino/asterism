package cli

import (
	"bytes"
	"strings"
	"testing"

	"asterism/internal/core"
	"asterism/internal/home"
	"asterism/internal/runner"
)

// TestWriteOutcome covers what Outcome.Held can be: "" (a refusal by the
// evaluator, or an error), "manual", "secret" and "rounds", and a send.
func TestWriteOutcome(t *testing.T) {
	d := func(kind, body string) *home.Draft { return &home.Draft{TaskID: "tsk_1", Kind: kind, Body: body} }
	for _, c := range []struct {
		name string
		out  core.Outcome
		want []string
		not  []string
	}{
		{"refusal", core.Outcome{Draft: &home.Draft{TaskID: "tsk_1", Kind: home.DraftRefusal, Body: "no", Verdict: "suspeito", Reasons: []string{"why"}},
			Verdict: &runner.Verdict{Value: "suspeito"}}, []string{"evaluator suggests refusing", "- why", "did not run"}, []string{"held:"}},
		{"evaluator error", core.Outcome{Draft: &home.Draft{TaskID: "tsk_1", Kind: home.DraftRefusal, Error: "boom"}}, []string{"evaluator failed", "boom"}, nil},
		{"agent error", core.Outcome{Draft: &home.Draft{TaskID: "tsk_1", Error: "boom"}}, []string{"local agent failed"}, nil},
		{"manual", core.Outcome{Draft: d(home.DraftResponse, "text"), Held: "manual"}, []string{"Draft:", "held: manual", "asterism complete tsk_1"}, nil},
		{"secret", core.Outcome{Draft: d(home.DraftResponse, "text"), Held: "secret"}, []string{"held: secret", "secret or local data", "review it in the app"}, []string{"Sent automatically"}},
		{"rounds", core.Outcome{Draft: d(home.DraftInput, "q?"), Held: "rounds"}, []string{"held: rounds", "5 rounds", "request for more context"}, []string{"asterism complete"}},
		{"sent", core.Outcome{Draft: d(home.DraftResponse, "text"), Sent: true}, []string{"Sent automatically", "the answer"}, []string{"held:"}},
		{"nothing", core.Outcome{}, []string{"Nothing was produced"}, nil},
	} {
		var b bytes.Buffer
		writeOutcome(&b, "tsk_1", c.out)
		for _, w := range c.want {
			if !strings.Contains(b.String(), w) {
				t.Errorf("%s: output lacks %q:\n%s", c.name, w, b.String())
			}
		}
		for _, w := range c.not {
			if strings.Contains(b.String(), w) {
				t.Errorf("%s: output has %q:\n%s", c.name, w, b.String())
			}
		}
	}
}

func TestWarnPerson(t *testing.T) {
	var b bytes.Buffer
	e := &env{stderr: &b}
	e.warnPerson("Alice")
	if b.Len() != 0 {
		t.Fatalf("warned for a set name: %q", b.String())
	}
	e.warnPerson("")
	if !strings.Contains(b.String(), "--person-name") {
		t.Fatalf("no warning for an empty name: %q", b.String())
	}
}

func TestIndentKeepsDelimitersOut(t *testing.T) {
	got := indent("a\n--- end ---\nb")
	for _, l := range strings.Split(got, "\n") {
		if strings.HasPrefix(l, "---") {
			t.Fatalf("a body line looks like a delimiter: %q", l)
		}
	}
}
