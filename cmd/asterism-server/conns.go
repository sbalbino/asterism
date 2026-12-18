package main

import (
	"net"
	"net/http"
	"sync"
)

// newConns tracks the connections that have not sent a request yet
// (http.StateNew). Server.Shutdown counts them as busy for up to 6 s
// (net/http, issue 22682), so the server closes them itself when stopping.
type newConns struct {
	mu      sync.Mutex
	conns   map[net.Conn]struct{}
	closing bool
}

// track is the http.Server.ConnState hook.
func (n *newConns) track(c net.Conn, st http.ConnState) {
	n.mu.Lock()
	if st != http.StateNew {
		delete(n.conns, c)
		n.mu.Unlock()
		return
	}
	if n.closing {
		n.mu.Unlock()
		c.Close()
		return
	}
	if n.conns == nil {
		n.conns = map[net.Conn]struct{}{}
	}
	n.conns[c] = struct{}{}
	n.mu.Unlock()
}

// closeAll closes the tracked connections and any that arrives from now on.
func (n *newConns) closeAll() {
	n.mu.Lock()
	n.closing = true
	conns := n.conns
	n.conns = nil
	n.mu.Unlock()
	for c := range conns {
		c.Close()
	}
}
