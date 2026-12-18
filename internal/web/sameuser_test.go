package web

import (
	"errors"
	"net/http"
	"net/netip"
	"strings"
	"testing"
)

// TestMesmoUsuario: com o lookup injetado, o mesmo uid passa e outro uid ou um
// erro dão 403 em toda rota, inclusive /auth e /api/launch.
func TestMesmoUsuario(t *testing.T) {
	base := newFixture(t)
	cases := []struct {
		name string
		peer func(local, remote netip.AddrPort) (string, error)
		self func() (string, error)
		ok   bool
	}{
		{"mesmo uid", func(_, _ netip.AddrPort) (string, error) { return "1000", nil }, func() (string, error) { return "1000", nil }, true},
		{"outro uid", func(_, _ netip.AddrPort) (string, error) { return "1001", nil }, func() (string, error) { return "1000", nil }, false},
		{"root do outro lado", func(_, _ netip.AddrPort) (string, error) { return "0", nil }, func() (string, error) { return "1000", nil }, false},
		{"erro no lookup", func(_, _ netip.AddrPort) (string, error) { return "", errors.New("sem /proc") }, func() (string, error) { return "1000", nil }, false},
		{"erro no próprio usuário", func(_, _ netip.AddrPort) (string, error) { return "1000", nil }, func() (string, error) { return "", errors.New("sem uid") }, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var local, remote netip.AddrPort
			var called bool
			f := &fixture{t: t, alice: base.alice, ctx: base.ctx}
			f.tweak = func(w *Server) {
				w.selfUser = c.self
				w.peerUser = func(l, r netip.AddrPort) (string, error) { called, local, remote = true, l, r; return c.peer(l, r) }
			}
			f.serve(base.alice)
			// /auth: com token válido, passa (303) ou é 403
			link, _ := f.w.LaunchURL("/")
			if got := f.get(strings.TrimPrefix(link, f.base)).Status; c.ok && got != 303 || !c.ok && got != 403 {
				t.Errorf("/auth = %d", got)
			}
			// /api/launch/nonce e /api/launch com a prova certa
			r := f.post("/api/launch/nonce", "{}", nil)
			if c.ok && r.Status != 200 || !c.ok && r.Status != 403 {
				t.Errorf("/api/launch/nonce = %d", r.Status)
			}
			if c.ok {
				if r, _ = f.launch("/", nil); r.Status != 200 {
					t.Errorf("/api/launch = %d", r.Status)
				}
			} else if r = f.post("/api/launch", f.launchBody("/", "n", "c"), nil); r.Status != 403 {
				t.Errorf("/api/launch = %d", r.Status)
			}
			// uma rota de sessão: sem sessão seria 401, o 403 do peer vem antes
			r = f.get("/")
			if c.ok && r.Status != 200 || !c.ok && (r.Status != 403 || r.Header.Get("Content-Security-Policy") != wantCSP) {
				t.Errorf("/ = %d %v", r.Status, r.Header)
			}
			if !c.ok && r.Status == 403 && strings.Contains(r.Body, "Plano secreto") {
				t.Error("o 403 mostrou conteúdo")
			}
			// o lookup recebe as pontas como o servidor as vê: local é a porta dele
			if !called {
				return
			}
			if local.Port() != uint16(f.port) || remote.Port() == 0 || remote.Port() == uint16(f.port) || local.Addr() != netip.MustParseAddr("127.0.0.1") {
				t.Errorf("lookup(local=%v, remote=%v)", local, remote)
			}
		})
	}
}

// TestSemChecagem: num sistema sem lookup (peerUser nil) tudo passa.
func TestSemChecagem(t *testing.T) {
	base := newFixture(t)
	f := &fixture{t: t, alice: base.alice, ctx: base.ctx, tweak: func(w *Server) { w.peerUser, w.selfUser = nil, nil }}
	f.serve(base.alice)
	f.login("/")
	if r := f.get("/"); r.Status != http.StatusOK {
		t.Errorf("/ = %d", r.Status)
	}
}
