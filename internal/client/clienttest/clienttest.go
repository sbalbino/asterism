// Package clienttest starts a real asterism server in process, with TLS, for tests.
package clienttest

import (
	"context"
	"crypto/tls"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"asterism/internal/api"
	"asterism/internal/store"
	"asterism/internal/tlscert"
)

// Start serves a fresh server (SQLite and certificate in temp dirs) and returns
// its "IP:port" and certificate fingerprint. It stops with the test.
func Start(t testing.TB) (addr, fp string) {
	return StartWith(t, nil)
}

// StartWith is Start with a hook to adjust the api.Server (for example the
// access key) before it starts. The server has a hub and a second TLS port for
// the real-time channel, announced in /v1/info; the hook may change both.
func StartWith(t testing.TB, mod func(*api.Server)) (addr, fp string) {
	t.Helper()
	return StartWithHandler(t, mod, nil)
}

// StartWithHandler is StartWith with a hook to wrap the handler of the API (for
// example to make some routes fail); a nil wrap leaves it as it is.
func StartWithHandler(t testing.TB, mod func(*api.Server), wrap func(http.Handler) http.Handler) (addr, fp string) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cert, fp, _, err := tlscert.LoadOrCreate(filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key"))
	if err != nil {
		st.Close()
		t.Fatal(err)
	}
	tlsConf := &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13}
	// The listener of an unstarted httptest server is already bound, so the
	// stream port is known before anything starts.
	stream := httptest.NewUnstartedServer(nil)
	stream.Config.ErrorLog = log.New(io.Discard, "", 0)
	stream.TLS = tlsConf
	hub := api.NewHub()
	st.OnCommit = hub.Notify
	srv := &api.Server{
		Store: st, DefaultTTL: 7 * time.Hour, MaxTTL: 168 * time.Hour, OnlineWindow: 45 * time.Second,
		Fingerprint: fp, Version: "test", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Hub: hub, StreamPort: stream.Listener.Addr().(*net.TCPAddr).Port,
	}
	if mod != nil {
		mod(srv)
	}
	stream.Config.Handler = srv.StreamHandler()
	h := srv.Handler()
	if wrap != nil {
		h = wrap(h)
	}
	ts := httptest.NewUnstartedServer(h)
	ts.Config.ErrorLog = log.New(io.Discard, "", 0) // pin failures are expected in tests
	ts.TLS = tlsConf
	stream.StartTLS()
	ts.StartTLS()
	t.Cleanup(func() {
		hub.Close() // open streams would keep the servers' Close waiting
		stream.Close()
		ts.Close()
		st.Close()
	})
	return ts.Listener.Addr().String(), fp
}
