package seal

import (
	"strings"
	"testing"

	"filippo.io/age"

	"asterism/internal/domain"
)

func gen(t *testing.T) *age.X25519Identity {
	t.Helper()
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestRoundTrip(t *testing.T) {
	a, b, c := gen(t), gen(t), gen(t)
	out, err := Encrypt("olá, mundo", a.Recipient().String(), b.Recipient().String())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, domain.ArmorPrefix) {
		t.Fatalf("missing armor prefix: %.40q", out)
	}
	for _, id := range []*age.X25519Identity{a, b} {
		got, err := Decrypt(out, id)
		if err != nil || got != "olá, mundo" {
			t.Fatalf("Decrypt = %q, %v", got, err)
		}
	}
	if _, err := Decrypt(out, c); err == nil {
		t.Fatal("third party decrypted")
	}
}

func TestErrors(t *testing.T) {
	if _, err := Encrypt("x"); err == nil {
		t.Error("no recipients accepted")
	}
	if _, err := Encrypt("x", "age1bogus"); err == nil {
		t.Error("bad recipient accepted")
	}
	if _, err := Decrypt("not armor", gen(t)); err == nil {
		t.Error("garbage decrypted")
	}
}
