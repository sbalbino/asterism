package cli_test

import (
	"context"
	"strings"
	"testing"

	"asterism/internal/cli"
	"asterism/internal/client"
)

// runIn is run with a given stdin and the stderr.
func (u user) runIn(stdin string, args ...string) (string, string, error) {
	u.t.Helper()
	var out, errb strings.Builder
	err := cli.Run(context.Background(), append([]string{"--home", u.home}, args...), func(string) string { return "" },
		strings.NewReader(stdin), &out, &errb)
	return out.String(), errb.String(), err
}

func publish(t *testing.T, u user, title, body string, extra ...string) client.Note {
	t.Helper()
	var out struct{ Note client.Note }
	u.js(&out, append([]string{"memory", "publish", "--title", title, "--body", body, "--yes"}, extra...)...)
	return out.Note
}

func TestMemoryPublishRefusals(t *testing.T) {
	alice, _ := mcpPair(t)
	secret := "token AKIAIOSFODNN7EXAMPLE aqui"
	_, stderr, err := alice.runIn("", "memory", "publish", "--title", "t", "--body", secret, "--yes")
	if err == nil || !strings.Contains(err.Error(), "refusing to publish text that looks like it has secrets or local data; edit it or pass --force") || stderr == "" {
		t.Fatalf("secret: err=%v stderr=%q", err, stderr)
	}
	_, _, err = alice.runIn("", "memory", "publish", "--title", "t", "--body", "texto limpo")
	if err == nil || !strings.Contains(err.Error(), "publishing needs the person's confirmation: run it in a terminal or pass --yes after they reviewed the text") {
		t.Fatalf("no terminal: %v", err)
	}
	// nothing was published
	var list struct{ Notes []client.Note }
	alice.js(&list, "memory", "list")
	if len(list.Notes) != 0 {
		t.Fatalf("notes = %+v", list.Notes)
	}
	if _, _, err := alice.runIn("", "memory", "publish", "--title", "t", "--body", secret, "--yes", "--force"); err != nil {
		t.Fatalf("--force: %v", err)
	}
}

func TestMemoryFlow(t *testing.T) {
	alice, bob := mcpPair(t)
	n := publish(t, alice, "Deploy do cache", "Reinicie o cache depois do deploy.", "--tags", "ops,cache")
	if !strings.HasPrefix(n.ID, "mem_") || n.Author != "alice" || len(n.Tags) != 2 {
		t.Fatalf("note = %+v", n)
	}
	if out := alice.ok("memory", "publish", "--title", "Outra", "--body", "x", "--yes"); !strings.Contains(out, "published") {
		t.Fatalf("out = %q", out)
	}
	// list filters
	var list struct{ Notes []client.Note }
	bob.js(&list, "memory", "list", "--author", "alice", "--tag", "cache")
	if len(list.Notes) != 1 || list.Notes[0].ID != n.ID {
		t.Fatalf("list = %+v", list.Notes)
	}
	bob.js(&list, "memory", "list", "--mine")
	if len(list.Notes) != 0 {
		t.Fatalf("bob mine = %+v", list.Notes)
	}
	alice.js(&list, "memory", "list", "--mine", "--limit", "1")
	if len(list.Notes) != 1 {
		t.Fatalf("alice mine = %+v", list.Notes)
	}
	if out := bob.ok("memory", "list"); !strings.Contains(out, "Deploy do cache") || !strings.Contains(out, "TITLE") {
		t.Fatalf("table = %q", out)
	}
	// show
	out := bob.ok("memory", "show", n.ID)
	if !strings.Contains(out, "Reinicie o cache") || !strings.Contains(out, "author: alice") {
		t.Fatalf("show = %q", out)
	}
	var shown struct{ Note client.Note }
	bob.js(&shown, "memory", "show", n.ID)
	if shown.Note.Body != "Reinicie o cache depois do deploy." {
		t.Fatalf("json show = %+v", shown.Note)
	}
	// edit: refusals, then ok
	if _, _, err := alice.runIn("", "memory", "edit", n.ID, "--body", "AKIAIOSFODNN7EXAMPLE", "--yes"); err == nil || !strings.Contains(err.Error(), "refusing to publish") {
		t.Fatalf("edit secret: %v", err)
	}
	if _, _, err := alice.runIn("", "memory", "edit", n.ID, "--title", "Novo"); err == nil || !strings.Contains(err.Error(), "publishing needs the person's confirmation") {
		t.Fatalf("edit no tty: %v", err)
	}
	if _, _, err := alice.runIn("", "memory", "edit", n.ID, "--yes"); err == nil || !strings.Contains(err.Error(), "nothing to change") {
		t.Fatalf("edit empty: %v", err)
	}
	alice.js(&shown, "memory", "edit", n.ID, "--title", "Novo título", "--yes")
	if shown.Note.Title != "Novo título" || shown.Note.Body == "" {
		t.Fatalf("edited = %+v", shown.Note)
	}
	// search
	out = bob.ok("memory", "search", "cache", "--lex")
	if !strings.Contains(out, "engine: basic (semantic search unavailable)") || !strings.Contains(out, n.ID) || !strings.Contains(out, "alice") {
		t.Fatalf("search = %q", out)
	}
	var res client.NoteSearch
	bob.js(&res, "memory", "search", "cache")
	if len(res.Results) == 0 || res.Results[0].ID != n.ID {
		t.Fatalf("search json = %+v", res)
	}
	// retire
	if _, _, err := alice.runIn("", "memory", "retire", n.ID); err == nil || !strings.Contains(err.Error(), "retiring needs the person's confirmation") {
		t.Fatalf("retire no tty: %v", err)
	}
	var ret struct{ Note client.Note }
	alice.js(&ret, "memory", "retire", n.ID, "--yes")
	if ret.Note.RetiredAt == nil {
		t.Fatalf("retired = %+v", ret.Note)
	}
	if _, err := bob.run("memory", "show", n.ID); err == nil {
		t.Fatal("retired note still shown")
	}
	if _, _, err := alice.runIn("", "memory", "nada"); err == nil {
		t.Fatal("unknown subcommand accepted")
	}
}

func TestMemoryEditDetails(t *testing.T) {
	alice, bob := mcpPair(t)
	n := publish(t, alice, "Com tags", "texto", "--tags", "a,b")
	var out struct{ Note client.Note }
	alice.js(&out, "memory", "edit", n.ID, "--tags", "", "--yes")
	if len(out.Note.Tags) != 0 {
		t.Fatalf("tags = %v", out.Note.Tags)
	}
	// a tag that looks like a key is refused, in publish and in edit
	key := "AKIAIOSFODNN7EXAMPLE"
	if _, _, err := alice.runIn("", "memory", "publish", "--title", "t", "--body", "x", "--tags", key, "--yes"); err == nil || !strings.Contains(err.Error(), "refusing to publish") {
		t.Fatalf("publish tag: %v", err)
	}
	if _, _, err := alice.runIn("", "memory", "edit", n.ID, "--tags", key, "--yes"); err == nil || !strings.Contains(err.Error(), "refusing to publish") {
		t.Fatalf("edit tag: %v", err)
	}
	// an unchanged field is not scanned
	f := publish(t, alice, "Antiga", "chave "+key, "--force")
	alice.js(&out, "memory", "edit", f.ID, "--title", "Nova", "--yes")
	if out.Note.Title != "Nova" {
		t.Fatalf("edit = %+v", out.Note)
	}
	if _, _, err := alice.runIn("", "memory", "list", "--mine", "--author", "bob"); err == nil || !strings.Contains(err.Error(), "not both") {
		t.Fatalf("mine+author: %v", err)
	}
	_ = bob
}

func TestMemoryControlCharacters(t *testing.T) {
	alice, bob := mcpPair(t)
	n := publish(t, alice, "titulo", "corpo\x1b[31m vermelho\rsobrescrito cache")
	for _, args := range [][]string{{"memory", "show", n.ID}, {"memory", "search", "cache", "--lex"}, {"memory", "list"}} {
		out := bob.ok(args...)
		if strings.ContainsAny(out, "\x1b\r") {
			t.Errorf("%v leaked control characters: %q", args, out)
		}
	}
}
