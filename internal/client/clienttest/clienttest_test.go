package clienttest_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"filippo.io/age"

	"asterism/internal/client"
	"asterism/internal/client/clienttest"
)

// The test server announces the real-time port and serves the stream there,
// with the same pinned certificate.
func TestStreamOnTestServer(t *testing.T) {
	addr, fp := clienttest.Start(t)
	ctx := context.Background()
	id, _ := age.GenerateX25519Identity()
	_, tok, err := client.New(addr, fp, "").Register(ctx, client.RegisterIn{Name: "alice", PersonName: "Alice Souza", Role: "dev", PublicKey: id.Recipient().String()})
	if err != nil {
		t.Fatal(err)
	}
	c := client.New(addr, fp, tok)
	info, err := c.Info(ctx)
	if err != nil || info.StreamPort == 0 || info.Auth != "open" {
		t.Fatalf("Info = %+v, %v", info, err)
	}

	sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var kinds []string
	err = c.Stream(sctx, info.StreamPort, 0, func(ev client.StreamEvent) error {
		kinds = append(kinds, ev.Kind)
		if ev.Kind != "ready" {
			return nil
		}
		if me, err := c.Me(ctx); err != nil || !me.Online {
			t.Errorf("Me during the stream = %+v, %v", me, err)
		}
		cancel()
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Stream = %v", err)
	}
	if len(kinds) < 2 || kinds[0] != "event" || kinds[len(kinds)-1] != "ready" { // the registration, then ready
		t.Fatalf("frames %v", kinds)
	}

	// a wrong pin fails on the stream port too
	bad := client.New(addr, strings.Repeat("ab", 32), tok)
	if err := bad.Stream(ctx, info.StreamPort, -1, func(client.StreamEvent) error { return nil }); !errors.Is(err, client.ErrFingerprintChanged) {
		t.Fatalf("wrong pin: %v", err)
	}
}
