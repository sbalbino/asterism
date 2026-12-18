package domain

import (
	"fmt"
	"strconv"
)

// maxVersionLen bounds a client version: it travels in a header and is stored.
const maxVersionLen = 64

// ParseVersion reads a client version "X.Y.Z" with an optional suffix after a
// "-" or "+" ("0.2.0-2d4a794"). The suffix is never compared; it only has to
// be made of letters, digits, ".", "-" and "+". Anything else, "dev" included,
// is not a version.
func ParseVersion(s string) (v [3]int, ok bool) {
	if s == "" || len(s) > maxVersionLen {
		return v, false
	}
	i := 0
	for n := 0; n < 3; n++ {
		if n > 0 {
			if i >= len(s) || s[i] != '.' {
				return v, false
			}
			i++
		}
		start := i
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		if i == start || i-start > 9 { // 9 digits cannot overflow an int
			return v, false
		}
		v[n], _ = strconv.Atoi(s[start:i])
	}
	if i == len(s) {
		return v, true
	}
	if s[i] != '-' && s[i] != '+' {
		return v, false
	}
	for _, c := range []byte(s[i+1:]) {
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c == '.', c == '-', c == '+':
		default:
			return v, false
		}
	}
	return v, i+1 < len(s)
}

// CanonicalVersion returns the "X.Y.Z" of a client version, built from the
// parsed numbers and never from the text received: the suffix is free text of
// whoever sent it and must not travel any further.
func CanonicalVersion(s string) (string, bool) {
	v, ok := ParseVersion(s)
	if !ok {
		return "", false
	}
	return fmt.Sprintf("%d.%d.%d", v[0], v[1], v[2]), true
}

// NewerVersion reports whether a is a higher version than b by X.Y.Z. It is
// false when either is not a version.
func NewerVersion(a, b string) bool {
	va, ok := ParseVersion(a)
	if !ok {
		return false
	}
	vb, ok := ParseVersion(b)
	if !ok {
		return false
	}
	for i := range va {
		if va[i] != vb[i] {
			return va[i] > vb[i]
		}
	}
	return false
}
