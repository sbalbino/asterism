// Package memory searches the shared memory notes. Basic scans the notes in
// Go; Meili keeps a derived Meilisearch index in sync with the database and
// queries it. Error messages and logs never carry the query, a note's title or
// body, the key or the server URL.
package memory

import (
	"context"
	"errors"
	"unicode/utf8"

	"asterism/internal/domain"
)

// Hit is one search result. Score only compares within the same response.
type Hit struct {
	ID, Snippet string
	Score       float64
}

// Searcher finds notes. lexOnly asks for keyword matching only. The string is
// the engine that actually answered (EngineMeili or EngineBasic), which can
// differ from the searcher's own when it falls back.
type Searcher interface {
	Search(ctx context.Context, q string, limit int, lexOnly bool) ([]Hit, string, error)
}

// Notes is the part of the store the searchers read. *store.Store satisfies it.
type Notes interface {
	// ActiveNotes returns every active note, with Body.
	ActiveNotes(ctx context.Context) ([]domain.Note, error)
	// GetNote returns a *domain.Error with Code not_found for an unknown or retired note.
	GetNote(ctx context.Context, id string) (domain.Note, error)
}

// ErrNotReady means the index has not finished its first synchronization.
var ErrNotReady = errors.New("memory index not ready")

// cut returns s cut to at most n bytes, at a rune boundary.
func cut(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
