package core

import (
	"errors"
	"testing"
	"time"
)

func TestBackoff(t *testing.T) {
	b := Backoff{Limit: 10 * time.Second}
	var got []time.Duration
	for i := 0; i < 6; i++ {
		got = append(got, b.Next())
	}
	want := []time.Duration{1, 2, 4, 8, 10, 10}
	for i, w := range want {
		if got[i] != w*time.Second {
			t.Fatalf("waits = %v", got)
		}
	}
	b.Reset()
	if w := b.Next(); w != time.Second {
		t.Fatalf("after reset = %v", w)
	}
	if s := (&Backoff{Limit: 100 * time.Millisecond}); s.Next() != 100*time.Millisecond {
		t.Fatal("limit below 1s not honored")
	}
}

func TestReportDedup(t *testing.T) {
	var seen []error
	p := &Poller{OnStatus: func(err error) { seen = append(seen, err) }}
	var last FailureFilter
	down, other := errors.New("connection refused"), errors.New("timeout")
	for _, e := range []error{down, errors.New("connection refused"), down, other, nil, nil, down,
		errors.New("read tcp 192.168.1.5:54012->1.2.3.4:8443: reset"), errors.New("read tcp 192.168.1.5:54999->1.2.3.4:8443: reset")} {
		p.report(&last, e)
	}
	if len(seen) != 5 || seen[0] != down || seen[1] != other || seen[2] != nil || seen[3] != down {
		t.Fatalf("reported %v", seen)
	}
}

func TestBackoffGate(t *testing.T) {
	b := Backoff{Limit: time.Minute}
	t0 := time.Unix(1000, 0)
	if b.Blocked(t0) {
		t.Fatal("blocked before any failure")
	}
	b.Fail(t0) // 1s
	b.Fail(t0) // 2s
	if !b.Blocked(t0.Add(1900*time.Millisecond)) || b.Blocked(t0.Add(2*time.Second)) {
		t.Fatal("gate does not follow the doubling wait")
	}
	b.Reset()
	if b.Blocked(t0) {
		t.Fatal("still blocked after Reset")
	}
}
