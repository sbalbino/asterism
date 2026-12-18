package cli

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"strings"

	"asterism/internal/client"
)

const memoryUsage = "memory publish|edit|retire|list|show|search ..."

func cmdMemory(e *env, args []string) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		if len(args) > 0 && (args[0] == "-h" || args[0] == "-help" || args[0] == "--help") {
			fmt.Fprintln(e.stdout, "usage: asterism "+memoryUsage)
			return nil
		}
		return errors.New("usage: asterism " + memoryUsage)
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "publish":
		return memoryPublish(e, rest)
	case "edit":
		return memoryEdit(e, rest)
	case "retire":
		return memoryRetire(e, rest)
	case "list":
		return memoryList(e, rest)
	case "show":
		return memoryShow(e, rest)
	case "search":
		return memorySearch(e, rest)
	}
	return fmt.Errorf("unknown memory command %q\nusage: asterism %s", sub, memoryUsage)
}

// refuseSecrets prints the findings of text on stderr and fails unless force.
func (e *env) refuseSecrets(text string, force bool) error {
	fs := findingsOf(text)
	if len(fs) == 0 || force {
		return nil
	}
	for _, f := range fs {
		fmt.Fprintln(e.stderr, f)
	}
	return errors.New("refusing to publish text that looks like it has secrets or local data; edit it or pass --force")
}

// confirm asks the person to review what will be shared with everyone on the
// server. Without --yes it needs a terminal.
func (e *env) confirm(yes bool, action, review, question string) error {
	if yes {
		return nil
	}
	if !isTerminal(e.stdin) {
		return fmt.Errorf("%s needs the person's confirmation: run it in a terminal or pass --yes after they reviewed the text", action)
	}
	fmt.Fprintln(e.stderr, review)
	fmt.Fprintf(e.stderr, "%s [y/N] ", question)
	line, _ := bufio.NewReader(e.stdin).ReadString('\n')
	if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
		return errors.New("cancelled")
	}
	return nil
}

func noteReview(title string, tags []string, body string) string {
	return fmt.Sprintf("Title: %s\nTags: %s\n\n%s", safe(title, false), safe(strings.Join(tags, ", "), false), safe(body, true))
}

func memoryPublish(e *env, args []string) error {
	var title, tags, body, bodyFile string
	var force, yes bool
	fs, pos, err := e.parse("memory publish", args, func(fs *flag.FlagSet) {
		fs.StringVar(&title, "title", "", "note title")
		fs.StringVar(&tags, "tags", "", "comma separated tags")
		fs.StringVar(&body, "body", "", "note text")
		fs.StringVar(&bodyFile, "body-file", "", "read the text from a file (- is stdin)")
		fs.BoolVar(&force, "force", false, "publish even if the text looks like it has secrets or local data")
		fs.BoolVar(&yes, "yes", false, "the person already reviewed the text")
	})
	if err != nil {
		return err
	}
	if err := wantArgs(pos, "memory publish --title T [--tags a,b] (--body B | --body-file F) [--force] [--yes]", 0); err != nil {
		return err
	}
	text, err := e.readBody(body, bodyFile, isSet(fs, "body"), isSet(fs, "body-file"))
	if err != nil {
		return err
	}
	if strings.TrimSpace(title) == "" || strings.TrimSpace(text) == "" {
		return errors.New("--title and a text (--body or --body-file) are required")
	}
	tl := splitList(tags)
	if err := e.refuseSecrets(title+"\n"+strings.Join(tl, "\n")+"\n"+text, force); err != nil {
		return err
	}
	if err := e.confirm(yes, "publishing", noteReview(title, tl, text), "Publish this note for everyone on the server?"); err != nil {
		return err
	}
	s, err := e.session()
	if err != nil {
		return err
	}
	n, err := s.API.CreateNote(e.ctx, client.NoteIn{Title: title, Body: text, Tags: tl})
	if err != nil {
		return err
	}
	if e.json {
		return e.printJSON(map[string]any{"note": n})
	}
	fmt.Fprintf(e.stdout, "Note %s published\n", n.ID)
	return nil
}

func memoryEdit(e *env, args []string) error {
	var title, tags, body, bodyFile string
	var force, yes bool
	fs, pos, err := e.parse("memory edit", args, func(fs *flag.FlagSet) {
		fs.StringVar(&title, "title", "", "new title")
		fs.StringVar(&tags, "tags", "", "new comma separated tags (empty clears them)")
		fs.StringVar(&body, "body", "", "new text")
		fs.StringVar(&bodyFile, "body-file", "", "read the new text from a file (- is stdin)")
		fs.BoolVar(&force, "force", false, "publish even if the text looks like it has secrets or local data")
		fs.BoolVar(&yes, "yes", false, "the person already reviewed the text")
	})
	if err != nil {
		return err
	}
	if err := wantArgs(pos, "memory edit NOTE [--title T] [--tags a,b] [--body B | --body-file F] [--force] [--yes]", 1); err != nil {
		return err
	}
	var p client.NotePatch
	var scan, review []string
	if isSet(fs, "title") {
		p.Title = &title
		scan = append(scan, title)
		review = append(review, "Title: "+safe(title, false))
	}
	if isSet(fs, "tags") {
		tl := splitList(tags)
		p.Tags = &tl
		scan = append(scan, tl...)
		review = append(review, "Tags: "+safe(strings.Join(tl, ", "), false))
	}
	if isSet(fs, "body") || isSet(fs, "body-file") {
		text, err := e.readBody(body, bodyFile, isSet(fs, "body"), isSet(fs, "body-file"))
		if err != nil {
			return err
		}
		p.Body = &text
		scan = append(scan, text)
		review = append(review, "\n"+safe(text, true))
	}
	if p.Title == nil && p.Tags == nil && p.Body == nil {
		return errors.New("nothing to change: pass --title, --tags, --body or --body-file")
	}
	if err := e.refuseSecrets(strings.Join(scan, "\n"), force); err != nil {
		return err
	}
	if err := e.confirm(yes, "publishing", strings.Join(review, "\n"), "Publish this change to note "+pos[0]+" for everyone on the server?"); err != nil {
		return err
	}
	s, err := e.session()
	if err != nil {
		return err
	}
	n, err := s.API.UpdateNote(e.ctx, pos[0], p)
	if err != nil {
		return err
	}
	if e.json {
		return e.printJSON(map[string]any{"note": n})
	}
	fmt.Fprintf(e.stdout, "Note %s updated\n", n.ID)
	return nil
}

func memoryRetire(e *env, args []string) error {
	var yes bool
	_, pos, err := e.parse("memory retire", args, func(fs *flag.FlagSet) {
		fs.BoolVar(&yes, "yes", false, "the person already confirmed")
	})
	if err != nil {
		return err
	}
	if err := wantArgs(pos, "memory retire NOTE [--yes]", 1); err != nil {
		return err
	}
	if err := e.confirm(yes, "retiring", "Note "+safe(pos[0], false), "Retire this note for everyone on the server?"); err != nil {
		return err
	}
	s, err := e.session()
	if err != nil {
		return err
	}
	n, err := s.API.RetireNote(e.ctx, pos[0])
	if err != nil {
		return err
	}
	if e.json {
		return e.printJSON(map[string]any{"note": n})
	}
	fmt.Fprintf(e.stdout, "Note %s retired\n", n.ID)
	return nil
}

func memoryList(e *env, args []string) error {
	var author, tag string
	var mine bool
	var limit int
	_, pos, err := e.parse("memory list", args, func(fs *flag.FlagSet) {
		fs.StringVar(&author, "author", "", "only notes by this agent")
		fs.BoolVar(&mine, "mine", false, "only my notes")
		fs.StringVar(&tag, "tag", "", "only notes with this tag")
		fs.IntVar(&limit, "limit", 0, "max notes")
	})
	if err != nil {
		return err
	}
	if err := wantArgs(pos, "memory list [--mine | --author A] [--tag T] [--limit N]", 0); err != nil {
		return err
	}
	if mine && author != "" {
		return errors.New("use --mine or --author, not both")
	}
	s, err := e.session()
	if err != nil {
		return err
	}
	if mine {
		author = s.ID.Name
	}
	ns, err := s.API.Notes(e.ctx, author, tag, limit)
	if err != nil {
		return err
	}
	if ns == nil {
		ns = []client.Note{}
	}
	if e.json {
		return e.printJSON(map[string]any{"notes": ns})
	}
	rows := make([][]string, 0, len(ns))
	for _, n := range ns {
		rows = append(rows, []string{n.ID, stamp(n.UpdatedAt), cell(n.Author, 24), cell(strings.Join(n.Tags, ","), 30), cell(n.Title, 80)})
	}
	e.table([]string{"ID", "UPDATED", "AUTHOR", "TAGS", "TITLE"}, rows)
	return nil
}

func memoryShow(e *env, args []string) error {
	_, pos, err := e.parse("memory show", args, nil)
	if err != nil {
		return err
	}
	if err := wantArgs(pos, "memory show NOTE", 1); err != nil {
		return err
	}
	s, err := e.session()
	if err != nil {
		return err
	}
	n, err := s.API.Note(e.ctx, pos[0])
	if err != nil {
		return err
	}
	if e.json {
		return e.printJSON(map[string]any{"note": n})
	}
	fmt.Fprintf(e.stdout, "%s  %s\n", safe(n.ID, false), safe(n.Title, false))
	fmt.Fprintf(e.stdout, "author: %s  tags: %s\ncreated: %s  updated: %s\n\n%s\n",
		safe(n.Author, false), safe(strings.Join(n.Tags, ", "), false), stamp(n.CreatedAt), stamp(n.UpdatedAt), safe(n.Body, true))
	return nil
}

func memorySearch(e *env, args []string) error {
	var limit int
	var lex bool
	_, pos, err := e.parse("memory search", args, func(fs *flag.FlagSet) {
		fs.IntVar(&limit, "limit", 0, "max results")
		fs.BoolVar(&lex, "lex", false, "keywords only, no semantic search")
	})
	if err != nil {
		return err
	}
	q := strings.TrimSpace(strings.Join(pos, " "))
	if q == "" {
		return errors.New("usage: asterism memory search QUERY... [--limit N] [--lex]")
	}
	s, err := e.session()
	if err != nil {
		return err
	}
	res, err := s.API.SearchNotes(e.ctx, q, limit, lex)
	if err != nil {
		return err
	}
	if res.Results == nil {
		res.Results = []client.NoteHit{}
	}
	if e.json {
		return e.printJSON(res)
	}
	if res.Engine == "basic" {
		fmt.Fprintln(e.stdout, "engine: basic (semantic search unavailable)")
	}
	for _, h := range res.Results {
		fmt.Fprintf(e.stdout, "%.2f  %s  %s  %s\n", h.Score, safe(h.ID, false), cell(h.Author, 24), cell(h.Title, 80))
		if sn := strings.TrimSpace(safe(h.Snippet, true)); sn != "" {
			fmt.Fprintln(e.stdout, indent(sn))
		}
	}
	if len(res.Results) == 0 {
		fmt.Fprintln(e.stdout, "no notes found")
	}
	return nil
}
