package memory

import (
	"context"
	"sort"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"asterism/internal/domain"
)

// fakeNotes is an in-memory Notes. Retired notes are removed from the map.
type fakeNotes struct{ notes map[string]domain.Note }

func newFakeNotes(ns ...domain.Note) *fakeNotes {
	f := &fakeNotes{notes: map[string]domain.Note{}}
	for _, n := range ns {
		f.notes[n.ID] = n
	}
	return f
}

func (f *fakeNotes) ActiveNotes(context.Context) ([]domain.Note, error) {
	var out []domain.Note
	for _, n := range f.notes {
		out = append(out, n)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (f *fakeNotes) GetNote(_ context.Context, id string) (domain.Note, error) {
	if n, ok := f.notes[id]; ok {
		return n, nil
	}
	return domain.Note{}, domain.E(domain.CodeNotFound, "note not found")
}

func note(id, title, body string, at time.Time) domain.Note {
	return domain.Note{ID: id, Title: title, Body: body, UpdatedAt: at}
}

func TestBasicOrderAndScore(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	notes := newFakeNotes(
		note("a", "Backup nightly", "nothing here", t0),
		note("b", "Other", "backup backup backup", t0),            // 3 in body = 3
		note("c", "Unrelated", "nothing", t0),                     // no match
		note("d", "Other", "one backup", t0.Add(time.Hour)),       // 1
		note("e", "Other", "one backup too", t0.Add(2*time.Hour)), // 1, newer than d
		note("f", "Backup", "backup backup backup backup", t0),    // 3 + 4 = 7
	)
	hits, err := Basic{notes}.Search(context.Background(), "Backup, x", 10, true)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, h := range hits {
		ids = append(ids, h.ID)
	}
	if got := strings.Join(ids, ""); got != "fabed" {
		t.Fatalf("order = %q, want fabed", got)
	}
	if hits[0].Score != 1 {
		t.Fatalf("top score = %v, want 1", hits[0].Score)
	}
	for i := 1; i < len(hits); i++ {
		if hits[i].Score <= 0 || hits[i].Score > hits[i-1].Score {
			t.Fatalf("scores not in (0,1] and descending: %+v", hits)
		}
	}
	if hits[1].Score != 3.0/7 || hits[2].Score != 3.0/7 || hits[3].Score != 1.0/7 {
		t.Fatalf("unexpected scores: %+v", hits)
	}
	if limited, _ := (Basic{notes}).Search(context.Background(), "backup", 2, false); len(limited) != 2 {
		t.Fatalf("limit 2 returned %d", len(limited))
	}
}

func TestBasicNoTokens(t *testing.T) {
	notes := newFakeNotes(note("a", "x y", "x y z", time.Now()))
	for _, q := range []string{"", "   ", "x", "a b -"} {
		hits, err := Basic{notes}.Search(context.Background(), q, 5, false)
		if err != nil || len(hits) != 0 {
			t.Fatalf("q=%q: hits=%v err=%v", q, hits, err)
		}
	}
}

func TestBasicSnippet(t *testing.T) {
	long := strings.Repeat("ação ", 200) + "needle " + strings.Repeat("fim ", 200)
	notes := newFakeNotes(note("a", "t", long, time.Now()), note("b", "needle", "short body", time.Now()))
	hits, err := Basic{notes}.Search(context.Background(), "needle", 5, false)
	if err != nil || len(hits) != 2 {
		t.Fatalf("hits=%v err=%v", hits, err)
	}
	byID := map[string]Hit{hits[0].ID: hits[0], hits[1].ID: hits[1]}
	s := byID["a"].Snippet
	if !strings.Contains(s, "needle") || len(s) > 300 || !utf8.ValidString(s) {
		t.Fatalf("snippet around match is wrong (len %d, valid %v)", len(s), utf8.ValidString(s))
	}
	if byID["b"].Snippet != "short body" {
		t.Fatalf("title-only match snippet = %q", byID["b"].Snippet)
	}
}

func TestCut(t *testing.T) {
	cases := []struct {
		in   string
		n    int
		want string
	}{
		{"abc", 5, "abc"},
		{"abc", 3, "abc"},
		{"abc", 2, "ab"},
		{"abc", 0, ""},
		{"çç", 3, "ç"}, // 4 bytes; byte 3 is mid-rune
		{"çç", 4, "çç"},
		{"日本語", 4, "日"},
	}
	for _, c := range cases {
		if got := cut(c.in, c.n); got != c.want {
			t.Errorf("cut(%q,%d) = %q, want %q", c.in, c.n, got, c.want)
		}
	}
}

func TestBasicSnippetAfterSizeChangingLowercase(t *testing.T) {
	// U+212A (Kelvin) is 3 bytes and lower-cases to the 1-byte "k"; U+0130 is 2 bytes and becomes "i".
	body := strings.Repeat("\u212a", 150) + strings.Repeat("\u0130 ", 60) + "needle end"
	notes := newFakeNotes(note("a", "t", body, time.Now()))
	hits, err := Basic{notes}.Search(context.Background(), "needle", 5, false)
	if err != nil || len(hits) != 1 {
		t.Fatalf("hits=%v err=%v", hits, err)
	}
	if s := hits[0].Snippet; !strings.Contains(s, "needle") || !utf8.ValidString(s) {
		t.Fatalf("snippet misses the term: %q", s)
	}
}
