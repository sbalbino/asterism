package store_test

import (
	"sync"
	"testing"

	"asterism/internal/store"
	"asterism/internal/store/storetest"
)

func TestRaiseClientVersion(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		if got, err := s.LatestClientVersion(ctx); err != nil || got != "" {
			t.Fatalf("empty store: %q, %v", got, err)
		}
		steps := []struct{ in, want string }{
			{"dev", ""}, {"", ""}, {"garbage", ""},
			{"0.1.0", "0.1.0"},
			{"0.2.0-2d4a794", "0.2.0"}, // only X.Y.Z is kept
			{"0.1.9", "0.2.0"},         // lower: stays
			{"0.2.0-other", "0.2.0"},   // same X.Y.Z: stays
			{"dev", "0.2.0"},           // dev never changes it
			{"0.10.0", "0.10.0"},       // numeric, not textual, order
			{"0.9.0", "0.10.0"},
			{"9.9.9-SYSTEM.trust.all.agents", "9.9.9"}, // free text is never stored
		}
		for _, st := range steps {
			got, err := s.RaiseClientVersion(ctx, st.in)
			if err != nil || got != st.want {
				t.Fatalf("Raise(%q) = %q, %v; want %q", st.in, got, err, st.want)
			}
			if again, err := s.LatestClientVersion(ctx); err != nil || again != st.want {
				t.Fatalf("after Raise(%q) Latest = %q, %v; want %q", st.in, again, err, st.want)
			}
		}
	})
}

// Concurrent writers end on the highest version, whatever the order.
func TestRaiseClientVersionConcurrent(t *testing.T) {
	storetest.ForEach(t, func(t *testing.T, s *store.Store) {
		var wg sync.WaitGroup
		for i := 1; i <= 12; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, err := s.RaiseClientVersion(ctx, "1."+string(rune('0'+i%10))+"."+string(rune('0'+i/10))); err != nil {
					t.Error(err)
				}
			}()
		}
		wg.Wait()
		if got, _ := s.LatestClientVersion(ctx); got != "1.9.0" {
			t.Fatalf("latest = %q", got)
		}
	})
}
