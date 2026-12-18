package desktop

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestChimeWAV(t *testing.T) {
	b := sintetizarAviso()
	if string(b[:4]) != "RIFF" || string(b[8:16]) != "WAVEfmt " || string(b[36:40]) != "data" {
		t.Fatalf("cabeçalho = %q", b[:44])
	}
	le := binary.LittleEndian
	if int(le.Uint32(b[4:]))+8 != len(b) || int(le.Uint32(b[40:])) != len(b)-44 {
		t.Errorf("tamanhos: riff %d, data %d, arquivo %d", le.Uint32(b[4:]), le.Uint32(b[40:]), len(b))
	}
	if le.Uint16(b[20:]) != 1 || le.Uint16(b[22:]) != 1 || le.Uint32(b[24:]) != taxaAmostra || le.Uint16(b[34:]) != 16 {
		t.Errorf("formato: pcm %d, canais %d, taxa %d, bits %d", le.Uint16(b[20:]), le.Uint16(b[22:]), le.Uint32(b[24:]), le.Uint16(b[34:]))
	}
	n := (len(b) - 44) / 2
	dur := time.Duration(n) * time.Second / taxaAmostra
	if dur < 250*time.Millisecond || dur > 400*time.Millisecond {
		t.Errorf("duração = %v", dur)
	}
	var pico int
	amostra := func(i int) int { return int(int16(le.Uint16(b[44+2*i:]))) }
	for i := 0; i < n; i++ {
		pico = max(pico, abs(amostra(i)))
	}
	if pico < 32767/4 || pico > 32767*9/10 { // audível, mas longe do clipping
		t.Errorf("pico = %d", pico)
	}
	// começa e termina em zero: sem clique
	if abs(amostra(0)) > 50 || abs(amostra(n-1)) > 50 {
		t.Errorf("bordas: %d %d", amostra(0), amostra(n-1))
	}
	// e sem saltos bruscos entre amostras vizinhas
	for i := 1; i < n; i++ {
		if d := abs(amostra(i) - amostra(i-1)); d > 32767/4 {
			t.Fatalf("salto de %d na amostra %d", d, i)
		}
	}
}

func abs(x int) int { return max(x, -x) }

func TestGravarAviso(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	path, err := gravarAviso()
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(path) != "aviso.wav" || filepath.Base(filepath.Dir(path)) != "asterism" {
		t.Errorf("caminho = %s", path)
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, sintetizarAviso()) {
		t.Fatalf("conteúdo: %v", err)
	}
	if err := os.WriteFile(path, []byte("velho"), 0o600); err != nil { // um arquivo diferente é regravado
		t.Fatal(err)
	}
	if _, err := gravarAviso(); err != nil {
		t.Fatal(err)
	}
	if got, _ = os.ReadFile(path); !bytes.Equal(got, sintetizarAviso()) {
		t.Error("não regravou")
	}
}

// TestSomIntervalo: uma rajada vira um som só, e o intervalo conta do último que tocou.
func TestSomIntervalo(t *testing.T) {
	agora := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	toques := 0
	s := &Som{Agora: func() time.Time { return agora }, Tocar: func() { toques++ }}
	if !s.Toque() || s.Toque() || toques != 1 {
		t.Fatalf("primeiro toque: %d", toques)
	}
	agora = agora.Add(time.Second)
	if s.Toque() {
		t.Error("dentro do intervalo")
	}
	agora = agora.Add(IntervaloSom)
	if !s.Toque() || toques != 2 {
		t.Errorf("depois do intervalo: %d", toques)
	}
}
