package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"filippo.io/age"

	"asterism/internal/domain"
	"asterism/internal/store"
	"asterism/internal/tlscert"
)

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func noEnv(string) string { return "" }

func freePort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
}

func pinned(fp string) *http.Client {
	return &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{
		InsecureSkipVerify: true,
		MinVersion:         tls.VersionTLS13,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if tlscert.Fingerprint(cs.PeerCertificates[0].Raw) != fp {
				return errors.New("fingerprint mismatch")
			}
			return nil
		},
	}}}
}

func fingerprintOf(t *testing.T, dir string) string {
	t.Helper()
	var out bytes.Buffer
	if err := run(context.Background(), []string{"fingerprint", "--data-dir", dir}, noEnv, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(out.String())
}

// startServe runs the server until the returned stop function is called.
func startServe(t *testing.T, dir, port string, logs *syncBuf, extra ...string) (stop func() error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	// The stream port is ephemeral unless a test says otherwise: the default,
	// :8444, could be taken on the machine running the tests.
	args := append([]string{"serve", "--data-dir", dir, "--listen", "127.0.0.1:" + port, "--stream-listen", "127.0.0.1:0"}, extra...)
	go func() { done <- run(ctx, args, noEnv, io.Discard, logs) }()
	t.Cleanup(cancel)
	return func() error {
		cancel()
		select {
		case err := <-done:
			return err
		case <-time.After(10 * time.Second):
			return errors.New("server did not stop")
		}
	}
}

func waitHealthy(t *testing.T, c *http.Client, port string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := c.Get("https://127.0.0.1:" + port + "/v1/health")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				return
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("server never became healthy")
}

func TestVersion(t *testing.T) {
	var out bytes.Buffer
	if err := run(context.Background(), []string{"version"}, noEnv, &out, io.Discard); err != nil || strings.TrimSpace(out.String()) != "dev" {
		t.Fatalf("%q %v", out.String(), err)
	}
	if err := run(context.Background(), []string{"bogus"}, noEnv, &out, io.Discard); err == nil {
		t.Fatal("unknown command accepted")
	}
}

func TestFingerprintStable(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	first := fingerprintOf(t, dir)
	if len(first) != 64 || first != strings.ToLower(first) {
		t.Fatalf("fingerprint %q", first)
	}
	if second := fingerprintOf(t, dir); second != first {
		t.Fatalf("changed: %s != %s", second, first)
	}
	st, err := os.Stat(filepath.Join(dir, "tls.key"))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("key mode: %v %v", st, err)
	}
}

func TestServeE2E(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	fp := fingerprintOf(t, dir)
	port := freePort(t)
	logs := &syncBuf{}
	stop := startServe(t, dir, port, logs)
	client := pinned(fp)
	waitHealthy(t, client, port)

	// the fingerprint is served too, and a wrong pin is refused
	resp, err := client.Get("https://127.0.0.1:" + port + "/v1/info")
	if err != nil {
		t.Fatal(err)
	}
	var info map[string]any
	json.NewDecoder(resp.Body).Decode(&info)
	resp.Body.Close()
	if info["tlsFingerprint"] != fp || info["version"] != "dev" || info["auth"] != "open" {
		t.Fatalf("info %v", info)
	}
	if r, err := pinned(tlscert.Fingerprint([]byte("other"))).Get("https://127.0.0.1:" + port + "/v1/health"); err == nil {
		r.Body.Close()
		t.Fatal("wrong fingerprint accepted")
	}

	// register through the real stack
	id, _ := age.GenerateX25519Identity()
	body, _ := json.Marshal(map[string]any{"name": "alice", "personName": "Alice Souza", "role": "tester", "tags": []string{}, "publicKey": id.Recipient().String()})
	resp, err = client.Post("https://127.0.0.1:"+port+"/v1/agents", "application/json", bytes.NewReader(body))
	if err != nil || resp.StatusCode != 201 {
		t.Fatalf("register: %v %v", resp, err)
	}
	resp.Body.Close()

	if err := stop(); err != nil {
		t.Fatalf("run returned %v", err)
	}
	if out := logs.String(); !strings.Contains(out, "sha256="+fp) || !strings.Contains(out, "generated=false") ||
		!strings.Contains(out, "listening") || strings.Contains(out, "alice") {
		t.Fatalf("logs:\n%s", out)
	}

	// second start on the same data dir: same fingerprint, data kept
	port = freePort(t)
	logs = &syncBuf{}
	stop = startServe(t, dir, port, logs)
	waitHealthy(t, client, port)
	if err := stop(); err != nil {
		t.Fatalf("second run returned %v", err)
	}
	if out := logs.String(); !strings.Contains(out, "sha256="+fp) || !strings.Contains(out, "generated=false") {
		t.Fatalf("second logs:\n%s", out)
	}
}

func TestServeGeneratesCertificateAndAuthKey(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	port := freePort(t)
	logs := &syncBuf{}
	stop := startServe(t, dir, port, logs, "--auth-key", "s3cret")
	// the fingerprint is only known from the generated certificate on disk
	var fp string
	for i := 0; i < 200 && fp == ""; i++ {
		if _, err := tls.LoadX509KeyPair(filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")); err == nil {
			fp = fingerprintOf(t, dir)
		} else {
			time.Sleep(25 * time.Millisecond)
		}
	}
	if fp == "" {
		t.Fatal("no certificate generated")
	}
	client := pinned(fp)
	waitHealthy(t, client, port)
	resp, err := client.Post("https://127.0.0.1:"+port+"/v1/agents", "application/json", strings.NewReader(`{}`))
	if err != nil || resp.StatusCode != 401 {
		t.Fatalf("registration without key: %v %v", resp, err)
	}
	var out struct{ Error struct{ Code string } }
	json.NewDecoder(resp.Body).Decode(&out)
	resp.Body.Close()
	if out.Error.Code != "auth_key_invalid" {
		t.Fatalf("code %q", out.Error.Code)
	}
	if info := infoOf(t, client, port); info["auth"] != "key" {
		t.Fatalf("info %v", info)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if out := logs.String(); !strings.Contains(out, "generated=true") || strings.Contains(out, "s3cret") {
		t.Fatalf("logs:\n%s", out)
	}
}

func infoOf(t *testing.T, c *http.Client, port string) map[string]any {
	t.Helper()
	resp, err := c.Get("https://127.0.0.1:" + port + "/v1/info")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var info map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		t.Fatal(err)
	}
	return info
}

// register creates an agent through the REST port (with an optional key) and
// returns its token.
func register(t *testing.T, c *http.Client, port, name, key string) string {
	t.Helper()
	id, _ := age.GenerateX25519Identity()
	body, _ := json.Marshal(map[string]any{"name": name, "personName": "Person " + name, "role": "tester", "tags": []string{}, "publicKey": id.Recipient().String()})
	req, _ := http.NewRequest("POST", "https://127.0.0.1:"+port+"/v1/agents", bytes.NewReader(body))
	if key != "" {
		req.Header.Set("X-Asterism-Auth-Key", key)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct{ Token string }
	json.NewDecoder(resp.Body).Decode(&out)
	if resp.StatusCode != 201 || out.Token == "" {
		t.Fatalf("register %s: %d", name, resp.StatusCode)
	}
	return out.Token
}

func TestAuthConfigWarningsAndErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		args []string
		warn string
	}{
		"old flag":     {[]string{"--registration-secret", "oldsecret"}, "deprecated"},
		"open and key": {[]string{"--auth", "open", "--auth-key", "oldsecret"}, "ignored"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "data")
			port := freePort(t)
			logs := &syncBuf{}
			stop := startServe(t, dir, port, logs, tc.args...)
			var fp string
			for i := 0; i < 200 && fp == ""; i++ {
				if _, err := tls.LoadX509KeyPair(filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")); err == nil {
					fp = fingerprintOf(t, dir)
				} else {
					time.Sleep(25 * time.Millisecond)
				}
			}
			waitHealthy(t, pinned(fp), port)
			if err := stop(); err != nil {
				t.Fatal(err)
			}
			if out := logs.String(); !strings.Contains(out, "level=WARN") || !strings.Contains(out, tc.warn) || strings.Contains(out, "oldsecret") {
				t.Fatalf("logs:\n%s", out)
			}
		})
	}
	for _, args := range [][]string{{"--auth", "key"}, {"--auth", "maybe"}} {
		err := run(context.Background(), append([]string{"serve", "--data-dir", t.TempDir(), "--listen", "127.0.0.1:0"}, args...), noEnv, io.Discard, io.Discard)
		if err == nil {
			t.Errorf("%v: serve started", args)
		}
	}
}

func TestStreamPort(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	fp := fingerprintOf(t, dir)
	port := freePort(t)
	logs := &syncBuf{}
	stop := startServe(t, dir, port, logs)
	client := pinned(fp)
	waitHealthy(t, client, port)

	info := infoOf(t, client, port)
	sp, ok := info["streamPort"].(float64)
	if !ok || sp <= 0 || strconv.Itoa(int(sp)) == port {
		t.Fatalf("info %v", info)
	}
	sport := strconv.Itoa(int(sp))
	// same certificate on the second port: the same pin works there, a wrong one does not
	waitHealthy(t, client, sport)
	if r, err := pinned(tlscert.Fingerprint([]byte("other"))).Get("https://127.0.0.1:" + sport + "/v1/health"); err == nil {
		r.Body.Close()
		t.Fatal("wrong fingerprint accepted on the stream port")
	}

	tok := register(t, client, port, "alice", "")
	streamClient := pinned(fp)
	streamClient.Timeout = 0
	req, _ := http.NewRequest("GET", "https://127.0.0.1:"+sport+"/v1/stream", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := streamClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("stream: %v %v", resp, err)
	}
	defer resp.Body.Close()
	lines := bufio.NewScanner(resp.Body)
	var got []string
	for len(got) < 2 && lines.Scan() {
		if l := lines.Text(); l != "" {
			got = append(got, l)
		}
	}
	if len(got) != 2 || got[0] != "event: ready" || !strings.HasPrefix(got[1], "data: {\"cursor\":") {
		t.Fatalf("frames %q", got)
	}
	// the stream makes the agent online
	areq, _ := http.NewRequest("GET", "https://127.0.0.1:"+port+"/v1/agents/alice", nil)
	areq.Header.Set("Authorization", "Bearer "+tok)
	aresp, err := client.Do(areq)
	if err != nil {
		t.Fatal(err)
	}
	var agent map[string]any
	json.NewDecoder(aresp.Body).Decode(&agent)
	aresp.Body.Close()
	if agent["online"] != true {
		t.Fatalf("agent %v", agent)
	}

	// connections that never send a request: net/http's Shutdown would count
	// them as busy for up to 6 s (StateNew)
	raw, err := net.Dial("tcp", "127.0.0.1:"+sport) // stuck before the TLS handshake
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	quiet, err := tls.Dial("tcp", "127.0.0.1:"+port, &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS13})
	if err != nil { // handshake done, no request: like an unused pooled conn
		t.Fatal(err)
	}
	defer quiet.Close()
	// a request on a fresh connection to each port proves the server already
	// accepted the ones above (the accept loop takes them in order)
	waitHealthy(t, pinned(fp), sport)
	waitHealthy(t, pinned(fp), port)

	// with a stream open, the shutdown ends it and does not wait for the timeout
	start := time.Now()
	if err := stop(); err != nil {
		t.Fatalf("run returned %v", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("shutdown took %v", d)
	}
	if out := logs.String(); strings.Contains(out, "graceful shutdown incomplete") || !strings.Contains(out, "stream listening") {
		t.Fatalf("logs:\n%s", out)
	}
	for lines.Scan() { // the server closed the stream
	}
	for _, c := range []net.Conn{raw, quiet} { // the server closed them
		c.SetReadDeadline(time.Now().Add(time.Second))
		if _, err := c.Read(make([]byte, 1)); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("connection still open: %v", err)
		}
	}
}

func TestStreamOff(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	fp := fingerprintOf(t, dir)
	port := freePort(t)
	logs := &syncBuf{}
	stop := startServe(t, dir, port, logs, "--stream-listen", "off")
	client := pinned(fp)
	waitHealthy(t, client, port)
	if info := infoOf(t, client, port); info["streamPort"] != nil {
		t.Fatalf("info %v", info)
	}
	// online falls back to the window since the last call
	tok := register(t, client, port, "alice", "")
	areq, _ := http.NewRequest("GET", "https://127.0.0.1:"+port+"/v1/agents/me", nil)
	areq.Header.Set("Authorization", "Bearer "+tok)
	aresp, err := client.Do(areq)
	if err != nil {
		t.Fatal(err)
	}
	var agent map[string]any
	json.NewDecoder(aresp.Body).Decode(&agent)
	aresp.Body.Close()
	if agent["online"] != true {
		t.Fatalf("agent %v", agent)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(logs.String(), "stream listening") {
		t.Fatalf("logs:\n%s", logs.String())
	}
}

func TestAdminReregister(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "asterism.db")
	oldID, _ := age.GenerateX25519Identity()
	newID, _ := age.GenerateX25519Identity()

	st, err := store.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	oldHash := domain.HashToken("ast_old")
	if _, err := st.RegisterAgent(ctx, store.NewAgent{Name: "alice", Role: "tester", PublicKey: oldID.Recipient().String()}, oldHash); err != nil {
		t.Fatal(err)
	}
	st.Close()

	var out bytes.Buffer
	args := []string{"admin", "reregister", "--data-dir", dir, "--name", "Alice", "--public-key", newID.Recipient().String()}
	if err := run(ctx, args, noEnv, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	tok := strings.TrimSpace(out.String())
	if !strings.HasPrefix(tok, "ast_") {
		t.Fatalf("token %q", tok)
	}
	st, err = store.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.AgentByTokenHash(ctx, oldHash); err == nil {
		t.Fatal("old token still valid")
	}
	a, err := st.AgentByTokenHash(ctx, domain.HashToken(tok))
	if err != nil || a.Name != "alice" || a.PublicKey != newID.Recipient().String() {
		t.Fatalf("%+v %v", a, err)
	}
	evs, _, _ := st.Events(ctx, "alice", 0, 100)
	if last := evs[len(evs)-1]; last.Type != "agent.key_changed" {
		t.Fatalf("last event %+v", last)
	}

	for _, bad := range [][]string{
		{"admin"},
		{"admin", "reregister", "--data-dir", dir},
		{"admin", "reregister", "--data-dir", dir, "--name", "ghost", "--public-key", newID.Recipient().String()},
		{"admin", "reregister", "--data-dir", dir, "--name", "alice", "--public-key", "bad"},
	} {
		if err := run(ctx, bad, noEnv, io.Discard, io.Discard); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

// A bad flag or -h makes the flag package print the defaults: the access key
// from the environment must not be among them, for any command.
func TestKeyNotPrintedOnFlagErrors(t *testing.T) {
	getenv := func(k string) string {
		if k == "ASTERISM_AUTH_KEY" || k == "ASTERISM_REGISTRATION_SECRET" || k == "ASTERISM_MEILI_KEY" {
			return "k3y-from-env"
		}
		return ""
	}
	for _, cmd := range [][]string{{"serve"}, {"fingerprint"}, {"admin", "reregister"}} {
		for _, bad := range []string{"--no-such-flag", "-h"} {
			var stderr syncBuf
			args := append(append([]string{}, cmd...), bad)
			run(context.Background(), args, getenv, io.Discard, &stderr)
			if stderr.String() == "" || strings.Contains(stderr.String(), "k3y-from-env") {
				t.Errorf("%v: stderr %q", args, stderr.String())
			}
		}
	}
}

// With Meilisearch configured but unreachable, search still answers 200 and
// falls back to the basic engine; neither the URL nor the key reaches the log.
func TestServeMeilisearchUnreachableFallsBack(t *testing.T) {
	const key = "meili-key-0123456789"
	dir := filepath.Join(t.TempDir(), "data")
	fp := fingerprintOf(t, dir)
	port := freePort(t)
	closed := freePort(t)
	logs := &syncBuf{}
	stop := startServe(t, dir, port, logs, "--memory-search", "meilisearch",
		"--meili-url", "http://127.0.0.1:"+closed, "--meili-key", key)
	client := pinned(fp)
	waitHealthy(t, client, port)
	tok := register(t, client, port, "alice", "")

	call := func(method, path, body string) map[string]any {
		t.Helper()
		req, _ := http.NewRequest(method, "https://127.0.0.1:"+port+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			t.Fatalf("%s %s: %d", method, path, resp.StatusCode)
		}
		var out map[string]any
		json.NewDecoder(resp.Body).Decode(&out)
		return out
	}
	call("POST", "/v1/notes", `{"title":"Deploy checklist","body":"rollback needs the previous image","tags":[]}`)
	out := call("GET", "/v1/notes/search?q=rollback", "")
	if out["engine"] != "basic" {
		t.Fatalf("engine %v", out["engine"])
	}
	if res, _ := out["results"].([]any); len(res) != 1 {
		t.Fatalf("results %v", out["results"])
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if l := logs.String(); !strings.Contains(l, "engine=meilisearch") || strings.Contains(l, key) || strings.Contains(l, closed) {
		t.Fatalf("logs:\n%s", l)
	}
}
