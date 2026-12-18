package api

import (
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestLimiter(t *testing.T) {
	var l limiter
	now := time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC)
	var win time.Time
	for i := 0; i < maxKeyFailures; i++ {
		var ok bool
		if win, ok = l.reserve("10.0.0.1", now); !ok {
			t.Fatalf("refused attempt %d", i+1)
		}
	}
	if _, ok := l.reserve("10.0.0.1", now); ok {
		t.Fatal("attempt over the limit accepted")
	}
	if _, ok := l.reserve("10.0.0.2", now); !ok {
		t.Fatal("another IP refused")
	}
	if _, ok := l.reserve("10.0.0.1", now.Add(failureWindow-time.Second)); ok {
		t.Fatal("window ended early")
	}
	// a right key gives its attempt back
	l.release("10.0.0.1", win)
	if _, ok := l.reserve("10.0.0.1", now); !ok {
		t.Fatal("released attempt not available")
	}
	if _, ok := l.reserve("10.0.0.1", now); ok {
		t.Fatal("over the limit after the release")
	}
	later := now.Add(failureWindow)
	if _, ok := l.reserve("10.0.0.1", later); !ok {
		t.Fatal("still blocked in a new window")
	}
	if len(l.counts) != 1 {
		t.Fatalf("old counters kept: %v", l.counts)
	}
	// a release from an old window must not touch the new one
	l.release("10.0.0.1", win)
	if l.counts["10.0.0.1"] != 1 {
		t.Fatalf("stale release changed the count: %v", l.counts)
	}
}

// Parallel requests from one IP: exactly the limit gets through to the key
// check, all the others are refused.
func TestLimiterConcurrent(t *testing.T) {
	var l limiter
	now := time.Now()
	var granted atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 200; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, ok := l.reserve("10.0.0.1", now); ok {
				granted.Add(1)
			}
		}()
	}
	wg.Wait()
	if granted.Load() != maxKeyFailures {
		t.Fatalf("granted %d, want %d", granted.Load(), maxKeyFailures)
	}
}

func TestClientIP(t *testing.T) {
	for in, want := range map[string]string{"192.0.2.1:5000": "192.0.2.1", "[2001:db8::1]:80": "2001:db8::1", "weird": "weird"} {
		if got := clientIP(&http.Request{RemoteAddr: in}); got != want {
			t.Errorf("clientIP(%q) = %q, want %q", in, got, want)
		}
	}
}
