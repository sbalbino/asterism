package store_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"filippo.io/age"

	"asterism/internal/domain"
	"asterism/internal/store"
)

var ctx = context.Background()

const armor = domain.ArmorPrefix + "\nZmFrZQ==\n-----END AGE ENCRYPTED FILE-----"

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// setup installs a fixed clock on the store.
func setup(s *store.Store) *clock {
	c := &clock{t: time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)}
	s.Now = c.Now
	return c
}

var (
	keyOnce sync.Once
	testKey string
)

func publicKey(t *testing.T) string {
	keyOnce.Do(func() {
		id, err := age.GenerateX25519Identity()
		if err != nil {
			panic(err)
		}
		testKey = id.Recipient().String()
	})
	return testKey
}

// reg registers an agent and returns its token hash.
func reg(t *testing.T, s *store.Store, name string, tags ...string) string {
	t.Helper()
	tok, err := domain.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	h := domain.HashToken(tok)
	if _, err := s.RegisterAgent(ctx, store.NewAgent{Name: name, PersonName: "Person " + name, Role: "tester", PublicKey: publicKey(t), Tags: tags}, h); err != nil {
		t.Fatalf("register %s: %v", name, err)
	}
	return h
}

func code(err error) string {
	var e *domain.Error
	if errors.As(err, &e) {
		return e.Code
	}
	if err == nil {
		return ""
	}
	return "other:" + err.Error()
}

func wantCode(t *testing.T, err error, want string) {
	t.Helper()
	if got := code(err); got != want {
		t.Fatalf("error code = %q (%v), want %q", got, err, want)
	}
}

// must and must3 panic on error: a test panic is reported as a failure.
func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func must3[A, B any](a A, b B, err error) (A, B) {
	if err != nil {
		panic(err)
	}
	return a, b
}

// groupRequest creates a group thread of the review tag with one request.
func groupRequest(t *testing.T, s *store.Store, creator string, ttl int64) (domain.Thread, domain.Task) {
	t.Helper()
	th, _, tk, err := s.CreateThread(ctx, creator, store.NewThread{
		Kind: domain.Group, Title: "t", Tag: "review",
		Message: &store.NewMessage{Kind: domain.Request, Body: "please review", TTLSeconds: ttl},
	})
	if err != nil || tk == nil {
		t.Fatalf("create group thread: %v", err)
	}
	return th, *tk
}

func eventTypes(t *testing.T, s *store.Store, caller string) []string {
	t.Helper()
	evs, _, err := s.Events(ctx, caller, 0, 500)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range evs {
		out = append(out, e.Type)
	}
	return out
}
