package config

import (
	"bytes"
	"flag"
	"path/filepath"
	"strings"
	"testing"
)

// The flag package prints the defaults on -h and on a parse error. Anything
// that can be secret must stay out of them, whatever the environment holds.
func TestSecretsNotPrintedByFlagErrors(t *testing.T) {
	secrets := map[string]string{
		"ASTERISM_AUTH_KEY":            "k3y-from-env",
		"ASTERISM_REGISTRATION_SECRET": "old-from-env",
		"ASTERISM_DB":                  "user:pw-from-env@db.example/asterism", // a URL with a password
	}
	for _, args := range [][]string{{"--no-such-flag"}, {"-h"}, {"--default-ttl", "x"}, {"--auth", "key", "--no-such-flag"}} {
		var out bytes.Buffer
		fs := flag.NewFlagSet("test", flag.ContinueOnError)
		fs.SetOutput(&out)
		if _, err := Load(fs, args, env(secrets)); err == nil {
			t.Fatalf("%v accepted", args)
		}
		if out.Len() == 0 {
			t.Fatalf("%v printed nothing: the test proves nothing", args)
		}
		for name, v := range secrets {
			if strings.Contains(out.String(), v) {
				t.Errorf("%v: %s leaked in the flag output:\n%s", args, name, out.String())
			}
		}
	}
}

func TestSecretsFromEnvAndFlags(t *testing.T) {
	e := map[string]string{"ASTERISM_AUTH_KEY": "envkey", "ASTERISM_DB": "/env.db"}
	c, err := load(t, e)
	if err != nil || c.AuthKey != "envkey" || c.DB != "/env.db" {
		t.Fatalf("env: %+v %v", c, err)
	}
	c, err = load(t, e, "--auth-key", "flagkey", "--db", "/flag.db")
	if err != nil || c.AuthKey != "flagkey" || c.DB != "/flag.db" {
		t.Fatalf("flag over env: %+v %v", c, err)
	}
	// an explicitly empty flag also wins over the environment
	if c, err = load(t, e, "--db", ""); err != nil || c.DB != filepath.Join("data", "asterism.db") {
		t.Fatalf("empty flag: %+v %v", c, err)
	}
}
