package store

import "testing"

func TestOpenStates(t *testing.T) {
	if want := "('submitted', 'working', 'input-required')"; openStates != want {
		t.Fatalf("openStates = %s, want %s", openStates, want)
	}
}
