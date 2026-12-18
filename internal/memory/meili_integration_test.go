package memory

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"os"
	"testing"
	"time"

	"asterism/internal/domain"
)

// TestMeiliIntegration runs against a real Meilisearch. It needs
// ASTERISM_TEST_MEILI_URL and ASTERISM_TEST_MEILI_KEY. Syncing configures the
// embedder, which downloads a model of about 480 MB, so the test turns that off
// unless ASTERISM_TEST_MEILI_SEMANTIC=1.
func TestMeiliIntegration(t *testing.T) {
	url, key := os.Getenv("ASTERISM_TEST_MEILI_URL"), os.Getenv("ASTERISM_TEST_MEILI_KEY")
	if url == "" || key == "" {
		t.Skip("set ASTERISM_TEST_MEILI_URL and ASTERISM_TEST_MEILI_KEY to run against a Meilisearch")
	}
	semantic := os.Getenv("ASTERISM_TEST_MEILI_SEMANTIC") == "1"
	var rnd [6]byte
	rand.Read(rnd[:])
	ctx := context.Background()

	dayID, nightID, otherID := memID('a'), memID('b'), memID('c')
	now := time.Now()
	notes := newFakeNotes(
		domain.Note{ID: dayID, Title: "Restaurar o banco de dados", Body: "Para restaurar o backup do banco de dados, rode o script de restauração e confira as tabelas.", UpdatedAt: now},
		domain.Note{ID: nightID, Title: "Janela de deploy", Body: "O deploy acontece na sexta, depois do almoço, com a equipe de plantão.", UpdatedAt: now},
		domain.Note{ID: otherID, Title: "Cardápio", Body: "Arroz, feijão e salada para o almoço de quarta.", UpdatedAt: now},
	)
	m := NewMeili(url, key, notes, nil)
	m.Index = "asterism_test_" + hex.EncodeToString(rnd[:])
	m.skipEmbedder = !semantic
	t.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := m.do(cctx, http.MethodDelete, m.idx(), nil, nil); err != nil {
			t.Logf("cleanup: %v", err)
		}
	})

	if err := m.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	hits, _, err := m.Search(ctx, "backup", 5, true)
	if err != nil || len(hits) == 0 || hits[0].ID != dayID {
		t.Fatalf("keyword search: hits=%+v err=%v", hits, err)
	}

	delete(notes.notes, dayID) // retired
	if err := m.syncOne(ctx, dayID); err != nil {
		t.Fatal(err)
	}
	idle := time.Minute
	if semantic {
		idle = 30 * time.Minute // the model download is queued ahead
	}
	waitIdle(t, m, idle)
	hits, _, err = m.Search(ctx, "backup", 5, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range hits {
		if h.ID == dayID {
			t.Fatalf("retired note still found: %+v", hits)
		}
	}

	if !semantic {
		return
	}
	var failed struct{ Total int }
	if err := m.do(ctx, http.MethodGet, "/tasks?statuses=failed&indexUids="+m.Index, nil, &failed); err != nil || failed.Total != 0 {
		t.Fatalf("failed tasks=%d err=%v (the embedder task may have failed)", failed.Total, err)
	}
	// A paraphrase with no word in common with the deploy note.
	hits, _, err = m.Search(ctx, "quando a nova versão vai para produção", 3, false)
	if err != nil || len(hits) == 0 || hits[0].ID != nightID {
		t.Fatalf("semantic search: hits=%+v err=%v", hits, err)
	}
}

// waitIdle waits until the index has no enqueued or processing task.
func waitIdle(t *testing.T, m *Meili, timeout time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	for {
		var out struct{ Total int }
		path := "/tasks?indexUids=" + m.Index + "&statuses=enqueued,processing"
		if err := m.do(ctx, http.MethodGet, path, nil, &out); err != nil {
			t.Fatal(err)
		}
		if out.Total == 0 {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal("tasks did not finish in time")
		case <-time.After(500 * time.Millisecond):
		}
	}
}
