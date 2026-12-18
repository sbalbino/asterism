package memory

import (
	"context"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	snippetWindow = 300 // bytes of body around the first match
	snippetBefore = 100 // bytes of body kept before the first match
)

// Basic searches the active notes in Go, with no index.
type Basic struct{ Notes Notes }

// Search scores each note by how often the tokens of q occur in it (the title
// counts three times) and returns the best limit, scaled to 0..1. lexOnly is
// ignored: there is only keyword matching.
func (b Basic) Search(ctx context.Context, q string, limit int, _ bool) ([]Hit, error) {
	tokens := tokenize(q)
	if len(tokens) == 0 || limit <= 0 {
		return nil, nil
	}
	notes, err := b.Notes.ActiveNotes(ctx)
	if err != nil {
		return nil, err
	}
	type scored struct {
		hit Hit
		at  int64
	}
	var found []scored
	var top float64
	for _, n := range notes {
		title, body := strings.ToLower(n.Title), strings.ToLower(n.Body)
		var score float64
		first := -1
		for _, t := range tokens {
			score += float64(3*strings.Count(title, t) + strings.Count(body, t))
			if i := strings.Index(body, t); i >= 0 && (first < 0 || i < first) {
				first = i
			}
		}
		if score == 0 {
			continue
		}
		if first > 0 {
			first = originalOffset(n.Body, first)
		}
		top = max(top, score)
		found = append(found, scored{Hit{ID: n.ID, Score: score, Snippet: snippet(n.Body, first)}, n.UpdatedAt.UnixNano()})
	}
	sort.Slice(found, func(i, j int) bool {
		a, c := found[i], found[j]
		if a.hit.Score != c.hit.Score {
			return a.hit.Score > c.hit.Score
		}
		if a.at != c.at {
			return a.at > c.at
		}
		return a.hit.ID < c.hit.ID
	})
	out := make([]Hit, 0, min(limit, len(found)))
	for _, f := range found[:min(limit, len(found))] {
		f.hit.Score /= top
		out = append(out, f.hit)
	}
	return out, nil
}

// tokenize lower-cases q and splits it on anything that is not a letter or
// digit. Tokens shorter than 2 runes and repeats are dropped.
func tokenize(q string) []string {
	seen := map[string]bool{}
	var out []string
	for _, t := range strings.FieldsFunc(strings.ToLower(q), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		if len([]rune(t)) >= 2 && !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}

// originalOffset maps a byte offset in strings.ToLower(s) to the offset of the
// same rune in s. Lower-casing can change a rune's size (U+212A is 3 bytes and
// becomes the 1-byte "k"), so the offsets only match when counted rune by rune.
func originalOffset(s string, lower int) int {
	n := 0
	for off, r := range s {
		if n >= lower {
			return off
		}
		n += utf8.RuneLen(unicode.ToLower(r))
	}
	return len(s)
}

// snippet returns about snippetWindow bytes of body around byte offset first
// (the start of the body when first < 0).
func snippet(body string, first int) string {
	start := 0
	if first > snippetBefore {
		start = min(first-snippetBefore, len(body))
	}
	for start < len(body) && !utf8.RuneStart(body[start]) {
		start++
	}
	return cut(strings.TrimSpace(cut(body[start:], snippetWindow)), maxSnippet)
}
