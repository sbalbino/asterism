package client_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"filippo.io/age"

	"asterism/internal/api"
	"asterism/internal/client"
	"asterism/internal/client/clienttest"
	"asterism/internal/core"
	"asterism/internal/domain"
	"asterism/internal/tlscert"
)

func pub(t *testing.T) string {
	t.Helper()
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	return id.Recipient().String()
}

func reg(t *testing.T, addr, fp, name string, tags ...string) *client.Client {
	t.Helper()
	_, tok, err := client.New(addr, fp, "").Register(context.Background(), client.RegisterIn{Name: name, PersonName: "Person " + name, Role: "dev", Tags: tags, PublicKey: pub(t)})
	if err != nil {
		t.Fatal(err)
	}
	return client.New(addr, fp, tok)
}

func apiErr(t *testing.T, err error, status int, code string) {
	t.Helper()
	var ae *client.APIError
	if !errors.As(err, &ae) || ae.Status != status || ae.Code != code {
		t.Fatalf("err = %v, want APIError %d %q", err, status, code)
	}
}

func TestFlow(t *testing.T) {
	ctx := context.Background()
	addr, fp := clienttest.Start(t)
	alice := reg(t, addr, fp, "alice", "review")
	bob := reg(t, addr, fp, "bob", "rev")

	me, err := alice.Me(ctx)
	if err != nil || me.Name != "alice" || len(me.Tags) != 1 {
		t.Fatalf("Me = %+v, %v", me, err)
	}
	role := "lead"
	tags := []string{"x", "y"}
	if me, err = alice.UpdateMe(ctx, client.AgentPatch{Role: &role, Tags: &tags}); err != nil || me.Role != "lead" || len(me.Tags) != 2 {
		t.Fatalf("UpdateMe = %+v, %v", me, err)
	}
	ag, err := alice.Agents(ctx, "x", nil)
	if err != nil || len(ag) != 1 {
		t.Fatalf("Agents(tag) = %v, %v", ag, err)
	}
	// "online" means an open stream: nobody is online until alice opens one
	off, on := false, true
	if ag, err = alice.Agents(ctx, "", &on); err != nil || len(ag) != 0 {
		t.Fatalf("Agents(online=true) before any stream = %v, %v", ag, err)
	}
	info, err := alice.Info(ctx)
	if err != nil || info.StreamPort == 0 {
		t.Fatalf("Info = %+v, %v", info, err)
	}
	sctx, stopStream := context.WithCancel(ctx)
	defer stopStream()
	ready := make(chan struct{})
	go alice.Stream(sctx, info.StreamPort, -1, func(ev client.StreamEvent) error {
		if ev.Kind == "ready" {
			close(ready)
		}
		return nil
	})
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("stream never became ready")
	}
	if ag, err = alice.Agents(ctx, "", &off); err != nil || len(ag) != 1 || ag[0].Name != "bob" {
		t.Fatalf("Agents(online=false) = %v, %v", ag, err)
	}
	if ag, err = alice.Agents(ctx, "", &on); err != nil || len(ag) != 1 || ag[0].Name != "alice" {
		t.Fatalf("Agents(online=true) = %v, %v", ag, err)
	}
	if _, err = alice.Agent(ctx, "bob"); err != nil {
		t.Fatal(err)
	}

	th, msg, task, err := alice.CreateThread(ctx, client.NewThreadIn{
		Kind: domain.Group, Tag: "x", Title: "t",
		Message: &client.MessageIn{Kind: domain.Request, Body: "b"},
	})
	if err != nil || msg == nil || task == nil || th.Tag != "x" {
		t.Fatalf("CreateThread = %+v %v %v %v", th, msg, task, err)
	}
	if ts, err := alice.Threads(ctx, 10); err != nil || len(ts) != 1 {
		t.Fatalf("Threads = %v, %v", ts, err)
	}
	if _, _, _, err := bob.Thread(ctx, th.ID); err == nil {
		t.Fatal("bob without tag saw the thread")
	} else {
		apiErr(t, err, 404, domain.CodeNotFound)
	}
	m2, t2, err := alice.PostMessage(ctx, th.ID, client.MessageIn{Kind: domain.Request, Body: "i"})
	if err != nil || t2 == nil || m2.Kind != domain.Request {
		t.Fatalf("PostMessage = %+v %v %v", m2, t2, err)
	}
	_, ms, tk, err := alice.Thread(ctx, th.ID)
	if err != nil || len(ms) != 2 || len(tk) != 2 {
		t.Fatalf("Thread = %v %v %v", ms, tk, err)
	}
	if ts, err := alice.Tasks(ctx, domain.Submitted, false, 5); err != nil || len(ts) != 2 {
		t.Fatalf("Tasks = %v, %v", ts, err)
	}
	if ts, err := alice.Tasks(ctx, "", true, 0); err != nil || len(ts) != 2 {
		t.Fatalf("Tasks(actionable) = %v, %v", ts, err) // requester can cancel
	}
	got, err := alice.Task(ctx, task.ID)
	if err != nil || got.ID != task.ID {
		t.Fatalf("Task = %+v, %v", got, err)
	}
	if _, _, err := alice.Act(ctx, task.ID, domain.Accept, client.ActIn{}); err == nil {
		t.Fatal("Act(accept) must be refused locally")
	}
	if ct, _, err := alice.Act(ctx, task.ID, domain.Cancel, client.ActIn{Body: "no"}); err != nil || ct.State != domain.Canceled {
		t.Fatalf("Act(cancel) = %+v, %v", ct, err)
	}
	evs, cur, more, err := alice.Events(ctx, 0, 500)
	if err != nil || len(evs) == 0 || more || cur != evs[len(evs)-1].ID {
		t.Fatalf("Events = %d cur=%d more=%v %v", len(evs), cur, more, err)
	}
	if _, cur2, _, err := alice.Events(ctx, cur, 0); err != nil || cur2 != cur {
		t.Fatalf("Events(cur) = %d, %v", cur2, err)
	}
}

func TestAcceptCompleteRelease(t *testing.T) {
	ctx := context.Background()
	addr, fp := clienttest.Start(t)
	alice := reg(t, addr, fp, "alice")
	bob := reg(t, addr, fp, "bob", "rev")
	_, _, task, err := alice.CreateThread(ctx, client.NewThreadIn{
		Kind: domain.Group, Tag: "rev", Title: "t",
		Message: &client.MessageIn{Kind: domain.Request, Body: "b"},
	})
	if err != nil {
		t.Fatal(err)
	}
	at, th, err := bob.Accept(ctx, task.ID, client.AcceptIn{})
	if err != nil || at.State != domain.Working || th.Responsible != "bob" {
		t.Fatalf("Accept = %+v %+v %v", at, th, err)
	}
	dt, m, err := bob.Act(ctx, task.ID, domain.Complete, client.ActIn{Body: "done"})
	if err != nil || dt.State != domain.Completed || m == nil || m.Body != "done" {
		t.Fatalf("Complete = %+v %+v %v", dt, m, err)
	}
	if th, err = bob.Release(ctx, th.ID); err != nil || th.Responsible != "" {
		t.Fatalf("Release = %+v, %v", th, err)
	}
}

func TestAuthAndErrors(t *testing.T) {
	ctx := context.Background()
	addr, fp := clienttest.Start(t)
	if _, err := client.New(addr, fp, "").Me(ctx); err == nil {
		t.Fatal("Me without token")
	} else {
		apiErr(t, err, 401, domain.CodeUnauthorized)
	}
	if _, err := client.New(addr, fp, "ast_nope").Me(ctx); err == nil {
		t.Fatal("Me with bad token")
	}
	c := reg(t, addr, fp, "alice")
	_, _, err := client.New(addr, fp, "").Register(ctx, client.RegisterIn{Name: "alice", PersonName: "Alice Souza", Role: "dev", PublicKey: pub(t)})
	apiErr(t, err, 409, domain.CodeNameTaken)
	_, err = c.Agent(ctx, "ghost")
	apiErr(t, err, 404, domain.CodeNotFound)
	_, err = c.Threads(ctx, -1) // not sent: server default
	if err != nil {
		t.Fatal(err)
	}
}

func TestPlainTextError(t *testing.T) {
	ts := httptest.NewTLSServer(http.NotFoundHandler())
	defer ts.Close()
	addr := strings.TrimPrefix(ts.URL, "https://")
	c := client.New(addr, observed(t, ts), "")
	_, err := c.Info(context.Background())
	var ae *client.APIError
	if !errors.As(err, &ae) || ae.Status != 404 || ae.Code != "" || !strings.Contains(ae.Message, "404 page not found") {
		t.Fatalf("err = %#v", err)
	}
	if ae.Error() != ae.Message {
		t.Fatalf("Error() = %q", ae.Error())
	}
}

func observed(t *testing.T, ts *httptest.Server) string {
	t.Helper()
	return fpOf(ts.Certificate().Raw)
}

func TestRegistrationSecret(t *testing.T) {
	ctx := context.Background()
	addr, fp := clienttest.StartWith(t, func(s *api.Server) { s.Auth, s.AuthKey = "key", "s3" })
	c := client.New(addr, fp, "")
	_, _, err := c.Register(ctx, client.RegisterIn{Name: "alice", PersonName: "Alice Souza", Role: "dev", PublicKey: pub(t), AuthKey: "wrong"})
	apiErr(t, err, 401, domain.CodeAuthKeyInvalid)
	if _, _, err := c.Register(ctx, client.RegisterIn{Name: "alice", PersonName: "Alice Souza", Role: "dev", PublicKey: pub(t), AuthKey: "s3"}); err != nil {
		t.Fatal(err)
	}
}

func TestWrongPin(t *testing.T) {
	addr1, _ := clienttest.Start(t)
	_, fp2 := clienttest.Start(t)
	_, err := client.New(addr1, fp2, "").Info(context.Background())
	if !errors.Is(err, client.ErrFingerprintChanged) {
		t.Fatalf("err = %v, want ErrFingerprintChanged", err)
	}
}

func TestProbe(t *testing.T) {
	addr, fp := clienttest.Start(t)
	got, info, err := client.Probe(context.Background(), addr)
	if err != nil || got != fp || info.TLSFingerprint != fp || info.Version != "test" {
		t.Fatalf("Probe = %q %+v %v", got, info, err)
	}
	// the correct pin works too
	if _, err := client.New(addr, strings.ToUpper(fp), "").Info(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestProbeMismatch(t *testing.T) {
	// A server whose /v1/info claims another fingerprint than its certificate.
	addr, _ := clienttest.StartWith(t, func(s *api.Server) { s.Fingerprint = strings.Repeat("ab", 32) })
	if _, _, err := client.Probe(context.Background(), addr); err == nil {
		t.Fatal("Probe accepted a mismatched claim")
	}
}

func fpOf(der []byte) string { return tlscert.Fingerprint(der) }

func TestModesAndInput(t *testing.T) {
	ctx := context.Background()
	addr, fp := clienttest.Start(t)
	alice := reg(t, addr, fp, "alice")
	bob := reg(t, addr, fp, "bob", "rev")
	_, _, task, err := alice.CreateThread(ctx, client.NewThreadIn{
		Kind: domain.Group, Tag: "rev", Title: "t",
		Message: &client.MessageIn{Kind: domain.Request, Body: "b", Mode: domain.Auto},
	})
	if err != nil || task == nil || task.RequesterMode != domain.Auto {
		t.Fatalf("CreateThread = %+v, %v", task, err)
	}
	at, _, err := bob.Accept(ctx, task.ID, client.AcceptIn{Mode: domain.Auto, Alerts: client.Alerts{High: 1}})
	if err != nil || at.AssigneeMode != domain.Auto || at.AcceptAlerts == nil || at.AcceptAlerts.High != 1 {
		t.Fatalf("Accept = %+v, %v", at, err)
	}
	if vt, err := bob.SetVerdict(ctx, task.ID, domain.Safe); err != nil || vt.Verdict != domain.Safe {
		t.Fatalf("SetVerdict = %+v, %v", vt, err)
	}
	if mt, err := alice.SetMode(ctx, task.ID, domain.Manual); err != nil || mt.RequesterMode != domain.Manual {
		t.Fatalf("SetMode = %+v, %v", mt, err)
	}
	it, m, err := bob.Act(ctx, task.ID, domain.RequestInput, client.ActIn{Body: "which?", Via: domain.AutoSent})
	if err != nil || it.State != domain.InputRequired || m == nil || m.Via != domain.AutoSent {
		t.Fatalf("Act(request-input) = %+v %+v, %v", it, m, err)
	}
	if _, _, err := alice.Act(ctx, task.ID, domain.ProvideInput, client.ActIn{Body: "this", Via: domain.Reviewed}); err != nil {
		t.Fatal(err)
	}
}

func TestClientVersion(t *testing.T) {
	ctx := context.Background()
	addr, fp := clienttest.Start(t)
	alice := reg(t, addr, fp, "alice")

	// Nothing reported yet: no newer version, with or without our own.
	alice.Version = "0.1.0"
	if _, err := alice.Me(ctx); err != nil || alice.NewerVersion() != "" {
		t.Fatalf("first call: newer = %q, %v", alice.NewerVersion(), err)
	}
	// Another client reports a newer release (only its X.Y.Z comes back).
	bob := reg(t, addr, fp, "bob")
	bob.Version = "0.2.0-2d4a794"
	if _, err := bob.Me(ctx); err != nil || bob.NewerVersion() != "" {
		t.Fatalf("bob: newer = %q, %v", bob.NewerVersion(), err)
	}
	if _, err := alice.Me(ctx); err != nil || alice.NewerVersion() != "0.2.0" {
		t.Fatalf("alice: newer = %q, %v", alice.NewerVersion(), err)
	}
	// dev never gets a notice and does not change what the server keeps.
	dev := reg(t, addr, fp, "carol")
	dev.Version = "dev"
	if _, err := dev.Me(ctx); err != nil || dev.NewerVersion() != "" {
		t.Fatalf("dev: newer = %q, %v", dev.NewerVersion(), err)
	}
	// A client that sends nothing (an old one) still works.
	old := reg(t, addr, fp, "dave")
	if _, err := old.Me(ctx); err != nil || old.NewerVersion() != "" {
		t.Fatalf("old client: newer = %q, %v", old.NewerVersion(), err)
	}
	// An equal or higher version is not "newer".
	alice.Version = "0.2.0"
	if alice.NewerVersion() != "" {
		t.Fatalf("equal: newer = %q", alice.NewerVersion())
	}
	info, err := alice.Info(ctx)
	if err != nil || info.LatestClientVersion != "0.2.0" {
		t.Fatalf("info = %+v, %v", info, err)
	}
}

// The stream answer carries the header too, so a client that only streams
// learns about the new version.
func TestClientVersionOnStream(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addr, fp := clienttest.Start(t)
	bob := reg(t, addr, fp, "bob")
	bob.Version = "0.5.0"
	if _, err := bob.Me(ctx); err != nil {
		t.Fatal(err)
	}
	alice := reg(t, addr, fp, "alice")
	alice.Version = "0.4.0"
	info, err := alice.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	errDone := errors.New("done")
	err = alice.Stream(ctx, info.StreamPort, -1, func(ev client.StreamEvent) error {
		if ev.Kind == "ready" {
			return errDone
		}
		return nil
	})
	if !errors.Is(err, errDone) || alice.NewerVersion() != "0.5.0" {
		t.Fatalf("stream: %v, newer = %q", err, alice.NewerVersion())
	}
}

func TestNotes(t *testing.T) {
	ctx := context.Background()
	addr, fp := clienttest.Start(t)
	alice := reg(t, addr, fp, "alice")
	bob := reg(t, addr, fp, "bob")

	n, err := alice.CreateNote(ctx, client.NoteIn{Title: "Deploy", Body: "restart the pods with kubectl", Tags: []string{"ops"}})
	if err != nil || n.ID == "" || n.Author != "alice" || n.Body == "" || len(n.Tags) != 1 {
		t.Fatalf("CreateNote = %+v, %v", n, err)
	}
	if _, err := alice.CreateNote(ctx, client.NoteIn{Title: " ", Body: "x"}); err == nil {
		t.Fatal("empty title accepted")
	} else {
		apiErr(t, err, 400, "invalid_request")
	}
	other, err := bob.CreateNote(ctx, client.NoteIn{Title: "Other", Body: "something else"})
	if err != nil {
		t.Fatal(err)
	}

	list, err := bob.Notes(ctx, "", "", 0)
	if err != nil || len(list) != 2 || list[0].Body != "" {
		t.Fatalf("Notes = %+v, %v", list, err)
	}
	if list, err = bob.Notes(ctx, "alice", "ops", 1); err != nil || len(list) != 1 || list[0].ID != n.ID {
		t.Fatalf("Notes(alice, ops) = %+v, %v", list, err)
	}
	if list, err = bob.Notes(ctx, "", "nope", 0); err != nil || len(list) != 0 {
		t.Fatalf("Notes(tag nope) = %+v, %v", list, err)
	}

	got, err := bob.Note(ctx, n.ID)
	if err != nil || got.Title != "Deploy" || got.Body != "restart the pods with kubectl" {
		t.Fatalf("Note = %+v, %v", got, err)
	}
	_, err = bob.Note(ctx, "note_missing")
	apiErr(t, err, 404, "not_found")

	title, tags := "Deploy v2", []string{"ops", "k8s"}
	up, err := alice.UpdateNote(ctx, n.ID, client.NotePatch{Title: &title, Tags: &tags})
	if err != nil || up.Title != title || len(up.Tags) != 2 || up.Body == "" {
		t.Fatalf("UpdateNote = %+v, %v", up, err)
	}
	_, err = bob.UpdateNote(ctx, n.ID, client.NotePatch{Title: &title})
	apiErr(t, err, 403, "forbidden")
	_, err = alice.UpdateNote(ctx, "note_missing", client.NotePatch{Title: &title})
	apiErr(t, err, 404, "not_found")

	res, err := bob.SearchNotes(ctx, "kubectl", 0, false)
	if err != nil || res.Engine != "basic" || len(res.Results) != 1 || res.Results[0].ID != n.ID || res.Results[0].Snippet == "" {
		t.Fatalf("SearchNotes = %+v, %v", res, err)
	}
	if res, err = bob.SearchNotes(ctx, "kubectl", 3, true); err != nil || len(res.Results) != 1 {
		t.Fatalf("SearchNotes(lex) = %+v, %v", res, err)
	}
	_, err = bob.SearchNotes(ctx, " ", 0, false)
	apiErr(t, err, 400, "invalid_request")

	_, err = bob.RetireNote(ctx, n.ID)
	apiErr(t, err, 403, "forbidden")
	ret, err := alice.RetireNote(ctx, n.ID)
	if err != nil || ret.RetiredAt == nil || ret.Title != "" || ret.Body != "" {
		t.Fatalf("RetireNote = %+v, %v", ret, err)
	}
	_, err = alice.RetireNote(ctx, n.ID)
	apiErr(t, err, 404, "not_found")
	_, err = bob.Note(ctx, n.ID)
	apiErr(t, err, 404, "not_found")
	if res, err = bob.SearchNotes(ctx, "kubectl", 0, false); err != nil || len(res.Results) != 0 {
		t.Fatalf("SearchNotes after retire = %+v, %v", res, err)
	}
	if list, err = bob.Notes(ctx, "", "", 0); err != nil || len(list) != 1 || list[0].ID != other.ID {
		t.Fatalf("Notes after retire = %+v, %v", list, err)
	}

	// the feed carries the note events (noteId, no contextId) and the rest of
	// the client reads them without noise
	evs, _, _, err := bob.Events(ctx, 0, 500)
	if err != nil {
		t.Fatal(err)
	}
	var seen []string
	for _, ev := range evs {
		if !strings.HasPrefix(ev.Type, "note.") {
			continue
		}
		seen = append(seen, ev.Type)
		if ev.NoteID == "" || ev.ContextID != "" || ev.TaskID != "" {
			t.Errorf("event %+v", ev)
		}
		if _, ok := core.Classify(ev, "bob", func(string) (client.Task, error) { return client.Task{}, errors.New("no task") }); ok {
			t.Errorf("Classify(%s) made a notice", ev.Type)
		}
	}
	if strings.Join(seen, ",") != "note.published,note.published,note.updated,note.retired" {
		t.Errorf("note events = %v", seen)
	}
}
