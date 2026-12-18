package desktop

import (
	"bytes"
	"context"
	"encoding/binary"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

const (
	taxaAmostra  = 44100
	IntervaloSom = 2 * time.Second // no máximo um som a cada 2 s: uma rajada de eventos não vira barulho
	prazoPlayer  = 5 * time.Second
	nomeSom      = "aviso.wav"
)

// nota é um tom do chime: freq em Hz, começando em inicio, com amp de pico (0 a 1).
type nota struct {
	freq   float64
	inicio time.Duration
	dur    time.Duration
	amp    float64
}

// sintetizarAviso gera o chime de aviso como WAV PCM 16-bit mono: dois tons
// suaves (mi5 e lá5) que se sobrepõem, cada um com ataque curto, queda
// exponencial e soltura final, para começar e acabar em zero, sem clique.
func sintetizarAviso() []byte {
	const (
		total  = 340 * time.Millisecond
		ataque = 0.006 // s
		solta  = 0.030 // s
		queda  = 0.070 // s: constante de tempo da queda exponencial
	)
	notas := []nota{
		{freq: 659.25, inicio: 0, dur: 200 * time.Millisecond, amp: 0.5},
		{freq: 880, inicio: 130 * time.Millisecond, dur: 210 * time.Millisecond, amp: 0.45},
	}
	n := int(total.Seconds() * taxaAmostra)
	mix := make([]float64, n)
	for _, nt := range notas {
		i0, m := int(nt.inicio.Seconds()*taxaAmostra), int(nt.dur.Seconds()*taxaAmostra)
		for i := 0; i < m && i0+i < n; i++ {
			t := float64(i) / taxaAmostra
			env := math.Exp(-t / queda)
			if t < ataque {
				env *= math.Pow(math.Sin(math.Pi/2*t/ataque), 2)
			}
			if resta := float64(m-i) / taxaAmostra; resta < solta {
				env *= math.Pow(math.Sin(math.Pi/2*resta/solta), 2)
			}
			w := 2 * math.Pi * nt.freq * t
			mix[i0+i] += nt.amp * env * (math.Sin(w) + 0.25*math.Sin(2*w)) / 1.25
		}
	}
	dados := make([]byte, 2*n)
	for i, v := range mix {
		v = math.Max(-1, math.Min(1, v))
		binary.LittleEndian.PutUint16(dados[2*i:], uint16(int16(math.Round(v*32767))))
	}
	var b bytes.Buffer
	b.WriteString("RIFF")
	_ = binary.Write(&b, binary.LittleEndian, uint32(36+len(dados)))
	b.WriteString("WAVEfmt ")
	_ = binary.Write(&b, binary.LittleEndian, struct {
		Tamanho           uint32
		Formato, Canais   uint16
		Taxa, BytesPorSeg uint32
		Alinhamento, Bits uint16
	}{16, 1, 1, taxaAmostra, taxaAmostra * 2, 2, 16})
	b.WriteString("data")
	_ = binary.Write(&b, binary.LittleEndian, uint32(len(dados)))
	b.Write(dados)
	return b.Bytes()
}

// gravarAviso deixa o chime em os.UserCacheDir()/asterism/aviso.wav (só regrava
// se o arquivo difere) e devolve o caminho.
func gravarAviso() (string, error) {
	base, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(base, "asterism")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	path, wav := filepath.Join(dir, nomeSom), sintetizarAviso()
	if cur, err := os.ReadFile(path); err == nil && bytes.Equal(cur, wav) {
		return path, nil
	}
	tmp, err := os.CreateTemp(dir, nomeSom+".*")
	if err != nil {
		return "", err
	}
	_, werr := tmp.Write(wav)
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(tmp.Name(), path)
	}
	if werr != nil {
		os.Remove(tmp.Name())
		return "", werr
	}
	return path, nil
}

// players, em ordem de preferência: o primeiro instalado que toca vence.
var players = [][]string{{"pw-play"}, {"paplay"}, {"aplay", "-q"}}

// tocarAviso toca o chime em segundo plano, sem bloquear. Sem player (ou se
// todos falham) o app fica em silêncio, sem erro na tela.
func tocarAviso() {
	go func() {
		path, err := gravarAviso()
		if err != nil {
			return
		}
		for _, p := range players {
			bin, err := exec.LookPath(p[0])
			if err != nil {
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), prazoPlayer)
			err = exec.CommandContext(ctx, bin, append(p[1:len(p):len(p)], path)...).Run()
			cancel()
			if err == nil {
				return
			}
		}
	}()
}

// PlayerPadrao é o que se usa para tocar; os testes o trocam por um falso.
var PlayerPadrao = tocarAviso

// Som limita o chime a um por IntervaloSom. Quem chama serializa o uso (a web, o seu
// motor, com o próprio mutex).
type Som struct {
	Agora  func() time.Time // time.Now; os testes o trocam
	Tocar  func()           // PlayerPadrao; os testes o trocam
	ultimo time.Time
}

// NovoSom é o chime com o relógio e o player padrão.
func NovoSom() *Som { return &Som{Agora: time.Now, Tocar: PlayerPadrao} }

// Toque toca o chime, a menos que o anterior seja recente. Devolve se tocou.
func (s *Som) Toque() bool {
	t := s.Agora()
	if !s.ultimo.IsZero() && t.Sub(s.ultimo) < IntervaloSom {
		return false
	}
	s.ultimo = t
	s.Tocar()
	return true
}
