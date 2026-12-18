// Command asterism-server runs the asterism HTTP server.
//
//	asterism-server [serve] [flags]
//	asterism-server fingerprint [flags]
//	asterism-server admin reregister --name N --public-key age1... [flags]
//	asterism-server version
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"asterism/internal/api"
	"asterism/internal/config"
	"asterism/internal/domain"
	"asterism/internal/memory"
	"asterism/internal/store"
	"asterism/internal/tlscert"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "asterism-server:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) error {
	cmd := "serve"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	var err error
	switch cmd {
	case "version":
		fmt.Fprintln(stdout, version)
	case "serve":
		err = serve(ctx, args, getenv, stderr)
	case "fingerprint":
		err = fingerprint(args, getenv, stdout, stderr)
	case "admin":
		err = admin(ctx, args, getenv, stdout, stderr)
	default:
		err = fmt.Errorf("unknown command %q (use serve, fingerprint, admin or version)", cmd)
	}
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	return err
}

func flagSet(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet("asterism-server "+name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	return fs
}

func fingerprint(args []string, getenv func(string) string, stdout, stderr io.Writer) error {
	cfg, err := config.Load(flagSet("fingerprint", stderr), args, getenv)
	if err != nil {
		return err
	}
	_, fp, _, err := tlscert.LoadOrCreate(cfg.TLSCert, cfg.TLSKey)
	if err != nil {
		return err
	}
	fmt.Fprintln(stdout, fp)
	return nil
}

// admin reregister replaces the public key and token of an agent and prints the new token.
func admin(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] != "reregister" {
		return errors.New("usage: asterism-server admin reregister --name N --public-key age1... [flags]")
	}
	fs := flagSet("admin reregister", stderr)
	name := fs.String("name", "", "agent name")
	key := fs.String("public-key", "", "new age public key")
	cfg, err := config.Load(fs, args[1:], getenv)
	if err != nil {
		return err
	}
	if *name == "" || *key == "" {
		return errors.New("--name and --public-key are required")
	}
	tok, err := domain.NewToken()
	if err != nil {
		return err
	}
	st, err := store.Open(ctx, cfg.DB)
	if err != nil {
		return err
	}
	defer st.Close()
	if err := st.ReregisterAgent(ctx, *name, *key, domain.HashToken(tok)); err != nil {
		return err
	}
	fmt.Fprintln(stdout, tok)
	return nil
}

func serve(ctx context.Context, args []string, getenv func(string) string, stderr io.Writer) error {
	cfg, err := config.Load(flagSet("serve", stderr), args, getenv)
	if err != nil {
		return err
	}
	log := slog.New(slog.NewTextHandler(stderr, nil))
	for _, w := range cfg.Warnings {
		log.Warn(w)
	}

	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return err
	}
	cert, fp, created, err := tlscert.LoadOrCreate(cfg.TLSCert, cfg.TLSKey)
	if err != nil {
		return err
	}
	log.Info("tls certificate", "sha256", fp, "generated", created)

	st, err := store.Open(ctx, cfg.DB)
	if err != nil {
		return err
	}
	defer st.Close()
	st.AutoArchive = cfg.AutoArchive
	log.Info("database ready", "dialect", st.Dialect(), "auto_archive", cfg.AutoArchive.String())

	apiSrv := &api.Server{
		Store: st, DefaultTTL: cfg.DefaultTTL, MaxTTL: cfg.MaxTTL, OnlineWindow: cfg.OnlineWindow,
		Fingerprint: fp, Version: version, Auth: cfg.Auth, AuthKey: cfg.AuthKey, Log: log,
	}
	tlsConfig := &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13}

	// The real-time channel has its own port and server: the REST server's
	// WriteTimeout would kill a stream. With the channel off there is no hub
	// and "online" falls back to the online window.
	var hub *api.Hub
	var streamLn net.Listener
	if cfg.StreamListen != "off" {
		if streamLn, err = net.Listen("tcp", cfg.StreamListen); err != nil {
			return err
		}
		defer streamLn.Close()
		hub = api.NewHub()
		apiSrv.Hub = hub
		apiSrv.StreamPort = streamLn.Addr().(*net.TCPAddr).Port
		st.OnCommit = hub.Notify
	}
	log.Info("access", "auth", cfg.Auth)

	sweepCtx, stopSweep := context.WithCancel(ctx)
	var sweeper sync.WaitGroup
	sweeper.Add(1)
	go func() {
		defer sweeper.Done()
		sweep(sweepCtx, st, cfg.SweepInterval, log)
	}()
	defer func() { stopSweep(); sweeper.Wait() }()

	engine := "basic"
	if cfg.MemorySearch == "meilisearch" {
		engine = "meilisearch"
		m := memory.NewMeili(cfg.MeiliURL, cfg.MeiliKey, st, log)
		apiSrv.Search = m
		apiSrv.OnNoteChanged = m.Changed
		memCtx, stopMem := context.WithCancel(ctx)
		var indexer sync.WaitGroup
		indexer.Add(1)
		go func() {
			defer indexer.Done()
			m.Run(memCtx)
		}()
		defer func() { stopMem(); indexer.Wait() }()
	}
	log.Info("memory search", "engine", engine)

	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}
	var fresh newConns
	servers := []*http.Server{{
		Handler:           apiSrv.Handler(),
		TLSConfig:         tlsConfig,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
		ConnState:         fresh.track,
	}}
	listeners := []net.Listener{ln}
	log.Info("listening", "addr", ln.Addr().String())
	if streamLn != nil {
		servers = append(servers, &http.Server{
			Handler:           apiSrv.StreamHandler(),
			TLSConfig:         tlsConfig,
			ReadHeaderTimeout: 10 * time.Second,
			IdleTimeout:       120 * time.Second,
			ConnState:         fresh.track,
		}) // no ReadTimeout or WriteTimeout: streams stay open
		listeners = append(listeners, streamLn)
		log.Info("stream listening", "addr", streamLn.Addr().String())
	}
	done := make(chan error, len(servers))
	for i, srv := range servers {
		go func() { done <- srv.ServeTLS(listeners[i], "", "") }()
	}

	select {
	case err := <-done: // a server died on its own
		if hub != nil {
			hub.Close()
		}
		for _, srv := range servers {
			srv.Close()
		}
		return err
	case <-ctx.Done():
	}
	if hub != nil {
		hub.Close() // ends the stream handlers, which Shutdown would wait for
	}
	fresh.closeAll() // connections without a request would hold Shutdown for up to 6 s
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, srv := range servers {
		if err := srv.Shutdown(shutdownCtx); err != nil {
			log.Warn("graceful shutdown incomplete, closing connections", "err", err)
			srv.Close()
		}
	}
	for range servers {
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	}
	log.Info("stopped")
	return nil
}

// sweep expires overdue tasks at start and then every interval until ctx ends.
func sweep(ctx context.Context, st *store.Store, interval time.Duration, log *slog.Logger) {
	once := func() {
		n, err := st.ExpireDue(ctx)
		switch {
		case err != nil && ctx.Err() == nil:
			log.Error("expiry sweep failed", "err", err)
		case n > 0:
			log.Info("tasks expired", "count", n)
		}
	}
	once()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			once()
		}
	}
}
