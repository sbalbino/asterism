package core

import "testing"

// The Wait ignores an event that names no thread; Follow reads again.
func TestEventThread(t *testing.T) {
	one := map[string]bool{"thr_a": true}
	for _, c := range []struct {
		want    map[string]bool
		orphans bool
		id      string
		mark    string
		ok      bool
	}{
		{one, false, "", "", false},
		{one, true, "", "", true},
		{one, false, "thr_a", "thr_a", true},
		{one, true, "thr_b", "", false},
		{nil, false, "thr_b", "thr_b", true},
	} {
		if mark, ok := eventThread(c.want, c.orphans, c.id); mark != c.mark || ok != c.ok {
			t.Errorf("eventThread(%v, %v, %q) = %q %v", c.want, c.orphans, c.id, mark, ok)
		}
	}
}
