package domain

import (
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"filippo.io/age"
)

const (
	// ArmorPrefix starts every age armored payload.
	ArmorPrefix = "-----BEGIN AGE ENCRYPTED FILE-----"
	MaxTitle    = 16384
	MaxBody     = 1 << 20
	MaxTags     = 32
	// MaxNoteBody is the largest memory note body, in bytes.
	MaxNoteBody = 64 << 10
)

var (
	nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{1,31}$`)
	tagRE  = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,31}$`)
)

func normalize(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

// Name normalizes and validates an agent name. "me" is reserved.
func Name(s string) (string, error) {
	n := normalize(s)
	if n == "me" || !nameRE.MatchString(n) {
		return "", E(CodeInvalidRequest, "invalid name: use 2-32 chars of a-z, 0-9, '.', '_', '-' (not %q)", "me")
	}
	return n, nil
}

// Tag normalizes and validates one tag.
func Tag(s string) (string, error) {
	n := normalize(s)
	if !tagRE.MatchString(n) {
		return "", E(CodeInvalidRequest, "invalid tag: use 1-32 chars of a-z, 0-9, '.', '_', '-'")
	}
	return n, nil
}

// Tags normalizes, validates and sorts a tag set. Never returns nil on success.
func Tags(in []string) ([]string, error) {
	if len(in) > MaxTags {
		return nil, E(CodeInvalidRequest, "too many tags (max %d)", MaxTags)
	}
	out := make([]string, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, s := range in {
		t, err := Tag(s)
		if err != nil {
			return nil, err
		}
		if seen[t] {
			return nil, E(CodeInvalidRequest, "duplicate tag %q", t)
		}
		seen[t] = true
		out = append(out, t)
	}
	sort.Strings(out)
	return out, nil
}

// Role validates the role text (1-200 bytes).
func Role(s string) error {
	if len(s) < 1 || len(s) > 200 {
		return E(CodeInvalidRequest, "role must have 1-200 bytes")
	}
	return nil
}

// PublicKey validates an age X25519 recipient.
func PublicKey(s string) error {
	if _, err := age.ParseX25519Recipient(s); err != nil {
		return E(CodeInvalidRequest, "invalid age public key")
	}
	return nil
}

// Title validates a thread title (1 byte to 16 KiB).
func Title(s string) error {
	if len(s) < 1 || len(s) > MaxTitle {
		return E(CodeInvalidRequest, "title must have 1-%d bytes", MaxTitle)
	}
	return nil
}

// Body validates a message body (1 byte to 1 MiB).
func Body(s string) error {
	if len(s) < 1 || len(s) > MaxBody {
		return E(CodeInvalidRequest, "body must have 1-%d bytes", MaxBody)
	}
	return nil
}

// DirectArmor checks that content of a direct thread is age armored.
func DirectArmor(s string) error {
	if !strings.HasPrefix(s, ArmorPrefix) {
		return E(CodeNotEncrypted, "content of direct threads must be age armored")
	}
	return nil
}

// displayName trims s and checks its length in runes and that it has no
// control or format (bidi, zero-width) characters.
func displayName(s string, min, max int) (string, bool) {
	s = strings.TrimSpace(s)
	if n := utf8.RuneCountInString(s); n < min || n > max {
		return "", false
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return "", false
		}
	}
	return s, true
}

// PersonName validates the name of the person behind an agent (2-80 runes).
func PersonName(s string) (string, error) {
	n, ok := displayName(s, 2, 80)
	if !ok {
		return "", E(CodeInvalidRequest, "invalid personName: use 2-80 characters, without control or invisible characters")
	}
	return n, nil
}

// AgentName validates the optional agent display name (0-40 runes).
func AgentName(s string) (string, error) {
	n, ok := displayName(s, 0, 40)
	if !ok {
		return "", E(CodeInvalidRequest, "invalid agentName: use up to 40 characters, without control or invisible characters")
	}
	return n, nil
}

// NoteTitle validates a memory note title (1-200 runes, no control or format
// characters) and returns it trimmed.
func NoteTitle(s string) (string, error) {
	n, ok := displayName(s, 1, 200)
	if !ok {
		return "", E(CodeInvalidRequest, "invalid title: use 1-200 characters, without control or invisible characters")
	}
	return n, nil
}

// NoteBody validates a memory note body (1 byte to 64 KiB of valid UTF-8,
// without NUL, which PostgreSQL text cannot hold).
func NoteBody(s string) error {
	if len(s) < 1 || len(s) > MaxNoteBody {
		return E(CodeInvalidRequest, "body must have 1-%d bytes", MaxNoteBody)
	}
	if !utf8.ValidString(s) || strings.ContainsRune(s, 0) {
		return E(CodeInvalidRequest, "body must be valid UTF-8 text without NUL")
	}
	return nil
}
