package core

import (
	"crypto/sha256"
	"fmt"

	"asterism/internal/client"
	"asterism/internal/domain"
	"asterism/internal/precheck"
	"asterism/internal/runner"
)

// CurrentTask devolve a task que representa a thread: a mais nova das que
// ainda não terminaram ou, se todas terminaram, a mais nova.
func CurrentTask(ts []client.Task) (client.Task, bool) {
	var best *client.Task
	for i := range ts {
		t := &ts[i]
		switch {
		case best == nil:
			best = t
		case best.State.Terminal() != t.State.Terminal():
			if !t.State.Terminal() {
				best = t
			}
		case t.CreatedAt.After(best.CreatedAt):
			best = t
		}
	}
	if best == nil {
		return client.Task{}, false
	}
	return *best, true
}

// RequestTexts are the texts of others that the local agent reads for task
// (the thread up to the request and the later messages of the task, as in
// runnerInput), which are what the pre-check looks at.
func RequestTexts(v ThreadView, task client.Task, me string) []string {
	var out []string
	atRequest := false
	for _, m := range v.Messages {
		if atRequest && m.TaskID != task.ID {
			continue
		}
		if m.Sender != me {
			out = append(out, m.Body)
		}
		if m.ID == task.MessageID {
			atRequest = true
		}
	}
	return out
}

// PrecheckRequest runs the pre-check on the title and the texts of others
// that the local agent reads for task.
func PrecheckRequest(v ThreadView, task client.Task, me string, myTags []string) []precheck.Finding {
	return precheck.Check(v.Thread.Title, RequestTexts(v, task, me), v.Thread.Kind == domain.Group, v.Thread.Tag, myTags)
}

// RequestDigest identifies the texts the pre-check reads for task (the title and
// the texts of others, as RequestTexts), to tell later whether the request changed.
func RequestDigest(v ThreadView, task client.Task, me string) string {
	h := sha256.New()
	for _, t := range append([]string{v.Thread.Title}, RequestTexts(v, task, me)...) {
		fmt.Fprintf(h, "%d:%s", len(t), t)
	}
	return string(h.Sum(nil))
}

// Review is what a screen needs to show a thread to its reader: the current
// task, whether it was received, and the pre-check findings (only for a
// received request; the one I made never goes through the pre-check).
type Review struct {
	Task     client.Task
	HasTask  bool
	Received bool
	Findings []precheck.Finding
	// MarkOthers: there are high or medium findings, so the texts of others
	// are marked (a message m is marked if MarkOthers && m.Sender != Me).
	MarkOthers bool
	Me         string
}

// Marked says whether the message m is marked: a text of others in a request
// with alerts.
func (r Review) Marked(m client.Message) bool { return r.MarkOthers && m.Sender != r.Me }

// OpenRaw says whether the marked message m opens as text with the marks. It
// does while the decision to accept is pending (submitted) or if the body has
// an invisible or direction character; otherwise it opens formatted, with a
// notice, and the marks are one switch away. A message that is not marked
// never opens raw because of this.
func (r Review) OpenRaw(m client.Message) bool {
	return r.Marked(m) && (r.Task.State == domain.Submitted || precheck.HasInvisible(m.Body))
}

// ReviewThread decides how the thread v is read by me.
func ReviewThread(v ThreadView, me string, myTags []string) Review {
	r := Review{Me: me}
	r.Task, r.HasTask = CurrentTask(v.Tasks)
	r.Received = r.HasTask && r.Task.Requester != me
	if r.Received {
		r.Findings = PrecheckRequest(v, r.Task, me, myTags)
	}
	hi, med := precheck.Alerts(r.Findings)
	r.MarkOthers = hi+med > 0
	return r
}

// AlertIns are the high and medium alerts as the evaluator gets them to
// comment on: code, level and excerpts ("title: ..." or "message N: ...").
func AlertIns(fs []precheck.Finding) []runner.AlertIn {
	var out []runner.AlertIn
	for _, f := range fs {
		if f.Level != precheck.High && f.Level != precheck.Medium {
			continue
		}
		a := runner.AlertIn{Code: f.Code, Level: string(f.Level)}
		for _, sp := range f.Spots {
			a.Excerpts = append(a.Excerpts, where(sp.Part)+": "+sp.Snippet)
		}
		out = append(out, a)
	}
	return out
}

// where says in what part of the request a spot was found.
func where(part int) string {
	if part == 0 {
		return "title"
	}
	return fmt.Sprintf("message %d", part)
}
