package desktop

import "testing"

func TestThreadFromURI(t *testing.T) {
	for in, want := range map[string]string{
		"asterism:thread/abc_12": "abc_12",
		"ASTERISM:thread/abc_12": "abc_12", // Windows hands over the scheme as typed
		"Asterism:Thread/abc_12": "abc_12",
	} {
		if id, ok := ThreadFromURI(in); !ok || id != want {
			t.Errorf("ThreadFromURI(%q) = %q, %v", in, id, ok)
		}
	}
	for _, in := range []string{
		"", "abc_12", "asterism:thread//", "ASTERISM:thread/ABC", "asterism:thread/ABC", "asterism:thread/../x", "asterism:thread/a b", "asterism:thread/a\"b",
		"asterism:thread/a/b", "http://evil.invalid", "asterism:other/abc", "asterism:thread/" + string(make([]byte, 81)),
		"asterism:thread/a?x=1", "asterism:thread/a\n",
	} {
		if id, ok := ThreadFromURI(in); ok {
			t.Errorf("ThreadFromURI(%q) aceitou %q", in, id)
		}
	}
	if !ValidThreadID("abc_12") || ValidThreadID("ABC") || ValidThreadID("") || ValidThreadID("a b") {
		t.Error("ValidThreadID")
	}
	if id, ok := ThreadFromURI("ASTERISM:thread/"); !ok || id != "" {
		t.Errorf("a lista = %q, %v", id, ok)
	}
	if ThreadURI("t1") != "asterism:thread/t1" {
		t.Errorf("ThreadURI = %q", ThreadURI("t1"))
	}
}
