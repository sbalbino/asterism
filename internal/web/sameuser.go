package web

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"sync"
)

// The server only talks to processes of the same user: with a fixed port,
// another user of the machine could otherwise try the cookie or the link. The
// user of the process at the other end of a loopback connection comes from the
// kernel's TCP table (sameuser_linux.go, sameuser_windows.go); where there is
// no lookup, platformUsers returns nil and there is no check. Failing to find
// out is a refusal.

type peerKey struct{}

// peer is the connection of a request, checked once, on its first request.
type peer struct {
	conn net.Conn
	once sync.Once
	err  error
}

// peerErr is nil when the other end of the connection of r is of the same user
// (or there is no check on this system); otherwise the reason of the refusal.
func (w *Server) peerErr(r *http.Request) error {
	p, ok := r.Context().Value(peerKey{}).(*peer)
	if !ok {
		return errors.New("conexão sem verificação")
	}
	p.once.Do(func() { p.err = w.sameUser(p.conn) })
	return p.err
}

func (w *Server) sameUser(c net.Conn) error { return sameUserConn(w.peerUser, w.selfUser, c) }

// sameUserConn checks that the process at the other end of c is of the same user
// as this one. peer(local, remote) is the user of the socket at remote talking to
// local, so the same call serves the server (the client's socket) and the client
// (the server's socket). Both nil is a system without the check.
func sameUserConn(peer func(local, remote netip.AddrPort) (string, error), self func() (string, error), c net.Conn) error {
	if peer == nil || self == nil {
		return nil
	}
	local, ok1 := c.LocalAddr().(*net.TCPAddr)
	remote, ok2 := c.RemoteAddr().(*net.TCPAddr)
	if !ok1 || !ok2 {
		return errors.New("conexão que não é TCP")
	}
	me, err := self()
	if err != nil {
		return fmt.Errorf("usuário deste processo: %w", err)
	}
	other, err := peer(local.AddrPort(), remote.AddrPort())
	if err != nil {
		return fmt.Errorf("usuário do outro lado da conexão: %w", err)
	}
	if other != me {
		return errors.New("o outro lado da conexão é de outro usuário")
	}
	return nil
}
