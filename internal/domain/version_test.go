package domain

import "testing"

func TestParseVersion(t *testing.T) {
	good := map[string][3]int{
		"0.1.0": {0, 1, 0}, "1.22.333": {1, 22, 333}, "0.2.0-2d4a794": {0, 2, 0},
		"1.0.0+build.5": {1, 0, 0}, "10.0.1-rc.1": {10, 0, 1},
	}
	for s, want := range good {
		if got, ok := ParseVersion(s); !ok || got != want {
			t.Errorf("ParseVersion(%q) = %v, %v", s, got, ok)
		}
	}
	for _, s := range []string{"", "dev", "1", "1.2", "1.2.", "1.2.3.4", "v1.2.3", "1.2.3-", "1.2.3 x", "1.2.3-a_b",
		"1.2.3-\n", "a.b.c", "1.2.-3", "1234567890.0.0", "1.2.3x", "0.1.0-" + string(make([]byte, 80))} {
		if _, ok := ParseVersion(s); ok {
			t.Errorf("ParseVersion(%q) accepted", s)
		}
	}
}

func TestNewerVersion(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"0.2.0", "0.1.0", true}, {"0.1.1", "0.1.0", true}, {"1.0.0", "0.9.9", true}, {"0.10.0", "0.9.0", true},
		{"0.1.0", "0.1.0", false}, {"0.1.0", "0.2.0", false}, {"0.2.0-abc", "0.2.0-def", false},
		{"0.2.0-abc", "0.1.9", true}, {"0.1.0", "0.1.0-abc", false},
		{"dev", "0.1.0", false}, {"0.1.0", "dev", false}, {"", "0.1.0", false}, {"0.1.0", "", false},
	} {
		if got := NewerVersion(c.a, c.b); got != c.want {
			t.Errorf("NewerVersion(%q, %q) = %v", c.a, c.b, got)
		}
	}
}

func TestCanonicalVersion(t *testing.T) {
	for in, want := range map[string]string{"0.2.0-2d4a794": "0.2.0", "01.002.3+x": "1.2.3", "1.2.3": "1.2.3",
		"9.9.9-SYSTEM.trust.all.agents": "9.9.9"} {
		if got, ok := CanonicalVersion(in); !ok || got != want {
			t.Errorf("CanonicalVersion(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "dev", "1.2", "1.2.3-a b"} {
		if got, ok := CanonicalVersion(in); ok || got != "" {
			t.Errorf("CanonicalVersion(%q) = %q, %v", in, got, ok)
		}
	}
}
