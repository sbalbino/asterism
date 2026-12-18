package config

import (
	"flag"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func load(t *testing.T, e map[string]string, args ...string) (Config, error) {
	t.Helper()
	return Load(flag.NewFlagSet("test", flag.ContinueOnError), args, env(e))
}

func TestDefaults(t *testing.T) {
	c, err := load(t, nil, "--data-dir", "/var/x")
	if err != nil {
		t.Fatal(err)
	}
	want := Config{
		Listen: ":8443", DataDir: "/var/x",
		DB:      filepath.Join("/var/x", "asterism.db"),
		TLSCert: filepath.Join("/var/x", "tls.crt"), TLSKey: filepath.Join("/var/x", "tls.key"),
		Auth: "open", StreamListen: ":8444",
		MemorySearch: "basic", MeiliURL: "http://127.0.0.1:7700",
		DefaultTTL: 7 * time.Hour, MaxTTL: 168 * time.Hour,
		OnlineWindow: 45 * time.Second, SweepInterval: 30 * time.Second,
		AutoArchive: 720 * time.Hour,
	}
	if !reflect.DeepEqual(c, want) {
		t.Fatalf("got %+v\nwant %+v", c, want)
	}
}

func TestEnvOverridesDefault(t *testing.T) {
	c, err := load(t, map[string]string{
		"ASTERISM_LISTEN": "127.0.0.1:1", "ASTERISM_DATA_DIR": "/d", "ASTERISM_DEFAULT_TTL": "2h",
		"ASTERISM_AUTH_KEY": "s3", "ASTERISM_TLS_CERT": "/c.crt", "ASTERISM_STREAM_LISTEN": "off",
	})
	if err != nil {
		t.Fatal(err)
	}
	if c.Listen != "127.0.0.1:1" || c.DataDir != "/d" || c.DefaultTTL != 2*time.Hour ||
		c.Auth != "key" || c.AuthKey != "s3" || c.StreamListen != "off" || c.TLSCert != "/c.crt" || c.TLSKey != filepath.Join("/d", "tls.key") {
		t.Fatalf("got %+v", c)
	}
}

func TestFlagOverridesEnv(t *testing.T) {
	c, err := load(t, map[string]string{"ASTERISM_LISTEN": ":1", "ASTERISM_DATA_DIR": "/env"},
		"--listen", ":2", "--data-dir", "/flag")
	if err != nil {
		t.Fatal(err)
	}
	if c.Listen != ":2" || c.DataDir != "/flag" || c.DB != filepath.Join("/flag", "asterism.db") {
		t.Fatalf("got %+v", c)
	}
}

func TestPostgresDSNKept(t *testing.T) {
	for _, dsn := range []string{"postgres://u:p@h/db?sslmode=disable", "postgresql://h/db"} {
		c, err := load(t, map[string]string{"ASTERISM_DB": dsn})
		if err != nil || c.DB != dsn {
			t.Fatalf("got %q, %v", c.DB, err)
		}
	}
}

func TestInvalidTTL(t *testing.T) {
	bad := [][]string{
		{"--default-ttl", "200h"},
		{"--default-ttl", "30s"},
		{"--online-window", "0s"},
		{"--sweep-interval", "-1s"},
	}
	for _, args := range bad {
		if _, err := load(t, nil, args...); err == nil {
			t.Errorf("%v accepted", args)
		}
	}
	if _, err := load(t, map[string]string{"ASTERISM_MAX_TTL": "nonsense"}); err == nil {
		t.Error("bad env duration accepted")
	}
}

func TestFlagOverridesInvalidEnv(t *testing.T) {
	e := map[string]string{"ASTERISM_MAX_TTL": "abc"}
	c, err := load(t, e, "--max-ttl", "100h")
	if err != nil || c.MaxTTL != 100*time.Hour {
		t.Fatalf("got %+v, %v", c, err)
	}
	if _, err := load(t, e); err == nil {
		t.Fatal("invalid env without flag accepted")
	}
}

func TestAuth(t *testing.T) {
	const deprecated = "deprecated"
	cases := []struct {
		name      string
		env       map[string]string
		args      []string
		auth, key string
		warn      string // substring of the only warning ("" = none)
		wantErr   bool
	}{
		{name: "default is open", auth: "open"},
		{name: "key implies key", args: []string{"--auth-key", "k"}, auth: "key", key: "k"},
		{name: "explicit key", env: map[string]string{"ASTERISM_AUTH": "key", "ASTERISM_AUTH_KEY": "k"}, auth: "key", key: "k"},
		{name: "flag over env", env: map[string]string{"ASTERISM_AUTH": "key", "ASTERISM_AUTH_KEY": "k"}, args: []string{"--auth", "open"}, auth: "open", warn: "ignored"},
		{name: "key without key", args: []string{"--auth", "key"}, wantErr: true},
		{name: "invalid", args: []string{"--auth", "maybe"}, wantErr: true},
		{name: "open with key warns and drops it", args: []string{"--auth", "open", "--auth-key", "k"}, auth: "open", warn: "ignored"},
		{name: "old flag", args: []string{"--registration-secret", "old"}, auth: "key", key: "old", warn: deprecated},
		{name: "old env", env: map[string]string{"ASTERISM_REGISTRATION_SECRET": "old"}, auth: "key", key: "old", warn: deprecated},
		{name: "new key wins over old", env: map[string]string{"ASTERISM_REGISTRATION_SECRET": "old", "ASTERISM_AUTH_KEY": "new"}, auth: "key", key: "new", warn: deprecated},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, err := load(t, tc.env, tc.args...)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("accepted: %+v", c)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if c.Auth != tc.auth || c.AuthKey != tc.key {
				t.Fatalf("auth=%q key=%q, want %q %q", c.Auth, c.AuthKey, tc.auth, tc.key)
			}
			switch {
			case tc.warn == "" && len(c.Warnings) != 0, tc.warn != "" && len(c.Warnings) == 0:
				t.Fatalf("warnings %q, want %q", c.Warnings, tc.warn)
			case tc.warn != "" && !slices.ContainsFunc(c.Warnings, func(w string) bool { return strings.Contains(w, tc.warn) }):
				t.Fatalf("warnings %q lack %q", c.Warnings, tc.warn)
			}
		})
	}
}

func TestWarningsDoNotLeakTheKey(t *testing.T) {
	for _, args := range [][]string{
		{"--registration-secret", "s3cr3t-value"},
		{"--auth", "open", "--auth-key", "s3cr3t-value"},
	} {
		c, err := load(t, nil, args...)
		if err != nil || len(c.Warnings) == 0 {
			t.Fatalf("%v: %+v %v", args, c, err)
		}
		for _, w := range c.Warnings {
			if strings.Contains(w, "s3cr3t-value") {
				t.Fatalf("warning leaks the key: %q", w)
			}
		}
	}
}

func TestStreamListen(t *testing.T) {
	c, err := load(t, map[string]string{"ASTERISM_STREAM_LISTEN": "127.0.0.1:1"})
	if err != nil || c.StreamListen != "127.0.0.1:1" {
		t.Fatalf("env: %+v %v", c, err)
	}
	if c, err = load(t, map[string]string{"ASTERISM_STREAM_LISTEN": ":1"}, "--stream-listen", "off"); err != nil || c.StreamListen != "off" {
		t.Fatalf("flag: %+v %v", c, err)
	}
}

func TestMemorySearch(t *testing.T) {
	const key = "meili-key-0123456789"
	c, err := load(t, nil)
	if err != nil || c.MemorySearch != "basic" || c.MeiliURL != "http://127.0.0.1:7700" || c.MeiliKey != "" {
		t.Fatalf("defaults: %+v %v", c, err)
	}
	c, err = load(t, map[string]string{"ASTERISM_MEMORY_SEARCH": "meilisearch", "ASTERISM_MEILI_KEY": key, "ASTERISM_MEILI_URL": "https://m.example:7700/"})
	if err != nil || c.MemorySearch != "meilisearch" || c.MeiliKey != key || c.MeiliURL != "https://m.example:7700" {
		t.Fatalf("meilisearch: %+v %v", c, err)
	}
	c, err = load(t, map[string]string{"ASTERISM_MEILI_KEY": key})
	if err != nil || c.MeiliKey != "" {
		t.Fatalf("basic ignores the key: %+v %v", c, err)
	}
	for name, args := range map[string][]string{
		"invalid mode": {"--memory-search", "qmd"},
		"no key":       {"--memory-search", "meilisearch"},
		"ftp":          {"--memory-search", "meilisearch", "--meili-key", key, "--meili-url", "ftp://x"},
		"no host":      {"--memory-search", "meilisearch", "--meili-key", key, "--meili-url", "http://"},
	} {
		if _, err := load(t, nil, args...); err == nil {
			t.Errorf("%s: no error", name)
		} else if strings.Contains(err.Error(), key) {
			t.Errorf("%s: error leaks the key: %v", name, err)
		}
	}
}

func TestAutoArchive(t *testing.T) {
	if c, err := load(t, map[string]string{"ASTERISM_AUTO_ARCHIVE": "72h"}); err != nil || c.AutoArchive != 72*time.Hour {
		t.Fatalf("env: %v %v", c.AutoArchive, err)
	}
	if c, err := load(t, nil, "--auto-archive", "0"); err != nil || c.AutoArchive != 0 {
		t.Fatalf("off: %v %v", c.AutoArchive, err)
	}
	if _, err := load(t, nil, "--auto-archive", "-1h"); err == nil {
		t.Fatal("negative accepted")
	}
	if _, err := load(t, map[string]string{"ASTERISM_AUTO_ARCHIVE": "uma semana"}); err == nil {
		t.Fatal("bad env accepted")
	}
}
