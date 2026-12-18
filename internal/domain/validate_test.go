package domain

import (
	"strings"
	"testing"

	"filippo.io/age"
)

func TestValidateName(t *testing.T) {
	good := map[string]string{"alice": "alice", "  Bob.Smith ": "bob.smith", "a-1_b": "a-1_b"}
	for in, want := range good {
		got, err := Name(in)
		if err != nil || got != want {
			t.Errorf("Name(%q) = %q, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "a", "me", "ME", "-ab", "a b", "ab/cd", strings.Repeat("a", 33)} {
		if _, err := Name(in); code(err) != CodeInvalidRequest {
			t.Errorf("Name(%q) should be invalid, got %v", in, err)
		}
	}
}

func TestValidateTags(t *testing.T) {
	got, err := Tags([]string{"Review", "a", "build"})
	if err != nil || strings.Join(got, ",") != "a,build,review" {
		t.Fatalf("got %v, %v", got, err)
	}
	if got, err := Tags(nil); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("nil input: %#v %v", got, err)
	}
	if _, err := Tags([]string{"x", "X"}); err == nil {
		t.Fatal("duplicate accepted")
	}
	if _, err := Tags([]string{""}); err == nil {
		t.Fatal("empty tag accepted")
	}
	many := make([]string, 33)
	for i := range many {
		many[i] = "t" + strings.Repeat("a", i%5) + string(rune('a'+i%26)) + string(rune('a'+i/26))
	}
	if _, err := Tags(many); err == nil {
		t.Fatal("33 tags accepted")
	}
}

func TestValidatePublicKey(t *testing.T) {
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	if err := PublicKey(id.Recipient().String()); err != nil {
		t.Fatal(err)
	}
	if err := PublicKey("age1notakey"); err == nil {
		t.Fatal("invalid key accepted")
	}
}

func TestValidateText(t *testing.T) {
	if Role("") == nil || Role(strings.Repeat("x", 201)) == nil || Role("reviewer") != nil {
		t.Fatal("role bounds")
	}
	if Title("") == nil || Title(strings.Repeat("x", MaxTitle+1)) == nil || Title("t") != nil {
		t.Fatal("title bounds")
	}
	if Body("") == nil || Body(strings.Repeat("x", MaxBody+1)) == nil || Body("b") != nil {
		t.Fatal("body bounds")
	}
}

func TestDirectRequiresArmor(t *testing.T) {
	if err := DirectArmor("hello"); code(err) != CodeNotEncrypted {
		t.Fatalf("got %v", err)
	}
	if err := DirectArmor(ArmorPrefix + "\nabc"); err != nil {
		t.Fatal(err)
	}
}

func TestTokenHash(t *testing.T) {
	tok, err := NewToken()
	if err != nil || !strings.HasPrefix(tok, "ast_") {
		t.Fatalf("token %q %v", tok, err)
	}
	h := HashToken(tok)
	if len(h) != 64 || h != HashToken(tok) || h == HashToken(tok+"x") || h != strings.ToLower(h) {
		t.Fatalf("hash %q", h)
	}
	other, _ := NewToken()
	if other == tok {
		t.Fatal("tokens repeat")
	}
}

func TestNewID(t *testing.T) {
	id := NewID("thr")
	if !strings.HasPrefix(id, "thr_") || len(id) != len("thr_")+24 || id != strings.ToLower(id) {
		t.Fatalf("id %q", id)
	}
	if id == NewID("thr") {
		t.Fatal("ids repeat")
	}
}

func TestPersonName(t *testing.T) {
	for _, bad := range []string{"A", "", "   ", strings.Repeat("a", 81), "\u202eabc", "Maria\u200b", "Ma\x00ria", "Ma\nria"} {
		if _, err := PersonName(bad); err == nil {
			t.Errorf("PersonName(%q) accepted", bad)
		}
	}
	if got, err := PersonName("  Maria Souza "); err != nil || got != "Maria Souza" {
		t.Fatalf("got %q, %v", got, err)
	}
	if _, err := PersonName(strings.Repeat("é", 80)); err != nil {
		t.Fatalf("80 runes: %v", err)
	}
}

func TestAgentName(t *testing.T) {
	if got, err := AgentName(""); err != nil || got != "" {
		t.Fatalf("empty: %q, %v", got, err)
	}
	if got, err := AgentName(" Helper "); err != nil || got != "Helper" {
		t.Fatalf("got %q, %v", got, err)
	}
	for _, bad := range []string{strings.Repeat("a", 41), "x\u200dy", "\u2066x"} {
		if _, err := AgentName(bad); err == nil {
			t.Errorf("AgentName(%q) accepted", bad)
		}
	}
}

func TestNoteTitle(t *testing.T) {
	if got, err := NoteTitle("  Deploy notes \t"); err != nil || got != "Deploy notes" {
		t.Fatalf("got %q, %v", got, err)
	}
	if got, err := NoteTitle(strings.Repeat("é", 200)); err != nil || len([]rune(got)) != 200 {
		t.Fatalf("200 runes: %v", err)
	}
	bad := map[string]string{
		"empty": "", "blank": " \t ", "newline": "a\nb", "zero width": "a​b",
		"201 runes": strings.Repeat("a", 201), "nul": "a\x00b",
	}
	for name, in := range bad {
		if _, err := NoteTitle(in); code(err) != CodeInvalidRequest {
			t.Errorf("%s: want invalid_request, got %v", name, err)
		}
	}
}

func TestNoteBody(t *testing.T) {
	for name, in := range map[string]string{"one byte": "x", "max": strings.Repeat("a", MaxNoteBody), "markdown": "# t\n\ntext\n"} {
		if err := NoteBody(in); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	bad := map[string]string{
		"empty": "", "max+1": strings.Repeat("a", MaxNoteBody+1),
		"invalid utf8": "ok\xff\xfe", "nul": "a\x00b",
	}
	for name, in := range bad {
		if err := NoteBody(in); code(err) != CodeInvalidRequest {
			t.Errorf("%s: want invalid_request, got %v", name, err)
		}
	}
}
