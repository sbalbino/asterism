package api

import (
	"net"
	"net/http"
	"sync"
	"time"
)

const (
	maxKeyFailures = 10
	failureWindow  = 60 * time.Second
)

// limiter counts, per IP and in a fixed window, the access-key attempts that
// did not succeed (an attempt in flight counts until its key checks out).
// Every counter is dropped when the window ends, so the map cannot grow
// without bound. The zero value is ready to use.
type limiter struct {
	mu     sync.Mutex
	start  time.Time
	counts map[string]int
}

// roll starts a new window when the current one is over. mu must be held.
func (l *limiter) roll(now time.Time) {
	if l.counts == nil || now.Sub(l.start) >= failureWindow {
		l.start, l.counts = now, map[string]int{}
	}
}

// reserve takes one of the ip's attempts in the current window, or reports
// false when it has none left. Check and count happen under one lock, so
// parallel requests cannot exceed the limit. The returned window identifies
// the window of the reservation, for release.
func (l *limiter) reserve(ip string, now time.Time) (window time.Time, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.roll(now)
	if l.counts[ip] >= maxKeyFailures {
		return l.start, false
	}
	l.counts[ip]++
	return l.start, true
}

// release gives back a reservation (the key was right), unless its window is
// already over.
func (l *limiter) release(ip string, window time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.start.Equal(window) && l.counts[ip] > 0 {
		l.counts[ip]--
	}
}

// clientIP is the peer address without the port. Proxy headers are not
// trusted: anyone could forge them.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
