package home

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

func newHome(t *testing.T) Home {
	t.Helper()
	return Home{Dir: filepath.Join(t.TempDir(), "h")}
}

func TestResolvePrecedence(t *testing.T) {
	cfg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfg)
	t.Setenv("HOME", cfg)
	t.Setenv("AppData", cfg)
	env := map[string]string{"ASTERISM_HOME": filepath.Join(cfg, "env")}
	get := func(k string) string { return env[k] }

	h, err := Resolve(filepath.Join(cfg, "flag"), get)
	if err != nil || h.Dir != filepath.Join(cfg, "flag") {
		t.Fatalf("flag: %v %v", h, err)
	}
	h, _ = Resolve("", get)
	if h.Dir != filepath.Join(cfg, "env") {
		t.Fatalf("env: %v", h)
	}
	h, err = Resolve("", func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(h.Dir) != "asterism" || !filepath.IsAbs(h.Dir) {
		t.Fatalf("default: %v", h)
	}
	h, _ = Resolve("rel", get)
	if !filepath.IsAbs(h.Dir) {
		t.Fatalf("not absolute: %v", h)
	}
}

func TestIdentity(t *testing.T) {
	h := newHome(t)
	if _, err := h.LoadIdentity(); !errors.Is(err, ErrNotRegistered) {
		t.Fatalf("want ErrNotRegistered, got %v", err)
	}
	want := Identity{Server: "1.2.3.4:8443", Fingerprint: "ab", Name: "alice", Token: "t", SecretKey: "s", PublicKey: "p", CreatedAt: time.Now().UTC().Truncate(time.Second)}
	if err := h.SaveIdentity(want); err != nil {
		t.Fatal(err)
	}
	got, err := h.LoadIdentity()
	if err != nil || got != want {
		t.Fatalf("round-trip: %v %v", got, err)
	}
	if err := h.SaveIdentity(want); err == nil {
		t.Fatal("second SaveIdentity must fail")
	}
	if runtime.GOOS == "windows" {
		return
	}
	fi, _ := os.Stat(filepath.Join(h.Dir, "identity.json"))
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("file mode %v", fi.Mode().Perm())
	}
	di, _ := os.Stat(h.Dir)
	if di.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v", di.Mode().Perm())
	}
	p := filepath.Join(h.Dir, "identity.json")
	if err := os.Chmod(p, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = h.LoadIdentity()
	if err == nil || !strings.Contains(err.Error(), "chmod 600 "+p) {
		t.Fatalf("want chmod hint, got %v", err)
	}
}

func TestState(t *testing.T) {
	h := newHome(t)
	if _, ok, err := h.LoadState(); ok || err != nil {
		t.Fatalf("absent: %v %v", ok, err)
	}
	if err := h.SaveState(State{Cursor: 42}); err != nil {
		t.Fatal(err)
	}
	s, ok, err := h.LoadState()
	if err != nil || !ok || s.Cursor != 42 {
		t.Fatalf("%v %v %v", s, ok, err)
	}
}

func TestDismissed(t *testing.T) {
	h := newHome(t)
	m, err := h.Dismissed()
	if err != nil || len(m) != 0 {
		t.Fatalf("%v %v", m, err)
	}
	for _, id := range []string{"tsk_b", "tsk_a", "tsk_b"} {
		if err := h.Dismiss(id); err != nil {
			t.Fatal(err)
		}
	}
	m, _ = h.Dismissed()
	if len(m) != 2 || !m["tsk_a"] || !m["tsk_b"] {
		t.Fatalf("%v", m)
	}
}

func TestProfile(t *testing.T) {
	h := newHome(t)
	p, err := h.LoadProfile()
	if err != nil || p != (Profile{}) {
		t.Fatalf("absent: %v %v", p, err)
	}
	want := Profile{Workdir: "/w", Command: "claude", Guidance: "g", TimeoutMinutes: 7}
	if err := h.SaveProfile(want); err != nil {
		t.Fatal(err)
	}
	if got, _ := h.LoadProfile(); got != want {
		t.Fatalf("%v", got)
	}
	// an old profile.json has no notice switches: both stay on (zero = on)
	if got, _ := h.LoadProfile(); got.SoundOff || got.DesktopOff {
		t.Fatalf("old profile turned notices off: %+v", got)
	}
	want.SoundOff, want.DesktopOff = true, true
	if err := h.SaveProfile(want); err != nil {
		t.Fatal(err)
	}
	if got, _ := h.LoadProfile(); got != want {
		t.Fatalf("switches lost: %+v", got)
	}
}

func TestDrafts(t *testing.T) {
	h := newHome(t)
	if l, err := h.ListDrafts(); err != nil || len(l) != 0 {
		t.Fatalf("%v %v", l, err)
	}
	if _, err := h.LoadDraft("tsk_x"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("want ErrNotExist, got %v", err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	d1 := Draft{TaskID: "tsk_1", ThreadID: "th_1", Body: "b", CreatedAt: now}
	d2 := Draft{TaskID: "tsk_2", ThreadID: "th_1", Error: "boom", CreatedAt: now.Add(-time.Minute)}
	for _, d := range []Draft{d1, d2} {
		if err := h.SaveDraft(d); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := h.LoadDraft("tsk_1"); !reflect.DeepEqual(got, d1) {
		t.Fatalf("%v", got)
	}
	l, err := h.ListDrafts()
	if err != nil || len(l) != 2 || l[0].TaskID != "tsk_2" {
		t.Fatalf("%v %v", l, err)
	}
	if err := h.DeleteDraft("tsk_1"); err != nil {
		t.Fatal(err)
	}
	if err := h.DeleteDraft("tsk_1"); err != nil {
		t.Fatalf("delete must be idempotent: %v", err)
	}
	if l, _ := h.ListDrafts(); len(l) != 1 {
		t.Fatalf("%v", l)
	}
	for _, bad := range []string{"", "../x", "a/b", `a\b`} {
		if err := h.SaveDraft(Draft{TaskID: bad}); err == nil {
			t.Fatalf("task id %q must be rejected", bad)
		}
	}
}

func TestLock(t *testing.T) {
	h := Home{Dir: filepath.Join(t.TempDir(), "h")}
	release, err := h.Lock()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Lock(); !errors.Is(err, ErrLocked) {
		t.Fatalf("second Lock err = %v", err)
	}
	other := Home{Dir: t.TempDir()}
	r2, err := other.Lock()
	if err != nil {
		t.Fatalf("another home must lock independently: %v", err)
	}
	r2()
	release()
	r3, err := h.Lock()
	if err != nil {
		t.Fatalf("Lock after release: %v", err)
	}
	r3()
}

func TestLockName(t *testing.T) {
	h := Home{Dir: filepath.Join(t.TempDir(), "h")}
	web, err := h.LockName("web.lock")
	if err != nil {
		t.Fatal(err)
	}
	app, err := h.Lock()
	if err != nil {
		t.Fatalf("app.lock must not exclude web.lock: %v", err)
	}
	if _, err := h.LockName("web.lock"); !errors.Is(err, ErrLocked) {
		t.Fatalf("second web.lock err = %v", err)
	}
	if _, err := h.Lock(); !errors.Is(err, ErrLocked) {
		t.Fatalf("second app.lock err = %v", err)
	}
	app()
	web()
	again, err := h.LockName("web.lock")
	if err != nil {
		t.Fatalf("web.lock after release: %v", err)
	}
	again()
}

func TestOutbox(t *testing.T) {
	h := newHome(t)
	if l, err := h.ListOutbox(); err != nil || len(l) != 0 {
		t.Fatalf("empty: %v %v", l, err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	b := Outbox{TaskID: "b", ThreadID: "th", Body: "x", Reason: "manual", CreatedAt: now}
	a := Outbox{TaskID: "a", ThreadID: "th", Body: "y", Reason: "manual", CreatedAt: now.Add(time.Minute)}
	for _, o := range []Outbox{a, b} {
		if err := h.SaveOutbox(o); err != nil {
			t.Fatal(err)
		}
	}
	got, err := h.LoadOutbox("b")
	if err != nil || got != b {
		t.Fatalf("round-trip: %v %v", got, err)
	}
	l, _ := h.ListOutbox()
	if len(l) != 2 || l[0].TaskID != "b" || l[1].TaskID != "a" {
		t.Fatalf("order: %v", l)
	}
	if err := h.SaveOutbox(Outbox{TaskID: "../x"}); err == nil {
		t.Fatal("id with .. accepted")
	}
	if err := h.SaveOutbox(Outbox{TaskID: "a/b"}); err == nil {
		t.Fatal("id with / accepted")
	}
	if runtime.GOOS != "windows" {
		st, _ := os.Stat(h.path("outbox", "a.json"))
		if st.Mode().Perm() != 0o600 {
			t.Fatalf("file perm %v", st.Mode().Perm())
		}
		st, _ = os.Stat(h.path("outbox"))
		if st.Mode().Perm() != 0o700 {
			t.Fatalf("dir perm %v", st.Mode().Perm())
		}
	}
	if err := h.DeleteOutbox("a"); err != nil {
		t.Fatal(err)
	}
	if err := h.DeleteOutbox("a"); err != nil {
		t.Fatal("not idempotent:", err)
	}
	if _, err := h.LoadOutbox("a"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("want ErrNotExist, got %v", err)
	}
}

func TestOldJSONLoads(t *testing.T) {
	h := newHome(t)
	if err := os.MkdirAll(h.path("drafts"), 0o700); err != nil {
		t.Fatal(err)
	}
	old := `{"taskId":"t1","threadId":"th","body":"hi","createdAt":"2026-01-01T00:00:00Z"}`
	if err := os.WriteFile(h.path("drafts", "t1.json"), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := h.LoadDraft("t1")
	if err != nil || d.Body != "hi" || d.Kind != "" || d.Held != "" || d.Reasons != nil {
		t.Fatalf("draft: %+v %v", d, err)
	}
	oldP := `{"workdir":"/w","command":"c","guidance":"g","timeoutMinutes":5}`
	if err := os.WriteFile(h.path("profile.json"), []byte(oldP), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := h.LoadProfile()
	if err != nil || p.Workdir != "/w" || p.TimeoutMinutes != 5 || p.EvalModel != "" || p.DefaultMode != "" {
		t.Fatalf("profile: %+v %v", p, err)
	}
	if err := h.SaveProfile(Profile{EvalModel: "same", DefaultMode: "auto"}); err != nil {
		t.Fatal(err)
	}
	if p, _ = h.LoadProfile(); p.EvalModel != "same" || p.DefaultMode != "auto" {
		t.Fatalf("new fields: %+v", p)
	}
}
