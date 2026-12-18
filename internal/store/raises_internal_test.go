package store

import "testing"

func TestRaises(t *testing.T) {
	for _, c := range []struct {
		v, cur string
		want   bool
	}{
		{"0.3.0", "", true},
		{"0.3.0", "v0.2.0", true}, // bad manual repair is replaced
		{"0.3.0", "garbage", true},
		{"0.3.0", "0.2.0", true},
		{"0.2.0", "0.2.0", false},
		{"0.1.0", "0.2.0", false},
	} {
		if got := raises(c.v, c.cur); got != c.want {
			t.Errorf("raises(%q, %q) = %v, want %v", c.v, c.cur, got, c.want)
		}
	}
}
