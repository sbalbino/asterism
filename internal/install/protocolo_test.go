package install

import "testing"

func TestProtocolCommand(t *testing.T) {
	for _, c := range []struct {
		bin   string
		extra []string
		want  string
	}{
		{`C:\Users\a\AppData\Local\Programs\asterism\asterism.exe`, nil, `C:\Users\a\AppData\Local\Programs\asterism\asterism.exe protocol "%1"`},
		{`C:\Program Files\asterism.exe`, []string{"--home", `C:\Meus Dados\asterism`}, `"C:\Program Files\asterism.exe" --home "C:\Meus Dados\asterism" protocol "%1"`},
		{`C:\a b\x.exe`, []string{"--home", `D:\dir com espaço\`}, `"C:\a b\x.exe" --home "D:\dir com espaço\\" protocol "%1"`},
		{`x.exe`, []string{"--home", `a"b`}, `x.exe --home "a\"b" protocol "%1"`},
	} {
		if got := ProtocolCommand(c.bin, c.extra); got != c.want {
			t.Errorf("ProtocolCommand(%q, %q)\n got %s\nwant %s", c.bin, c.extra, got, c.want)
		}
	}
}
