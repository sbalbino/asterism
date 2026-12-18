package brand

import (
	"bytes"
	"image/png"
	"testing"
)

func TestPNGSize(t *testing.T) {
	for _, n := range []int{16, 22, 32, 64, 128, 256} {
		img, err := png.Decode(bytes.NewReader(PNGSize(n)))
		if err != nil || img.Bounds().Dx() != n || img.Bounds().Dy() != n {
			t.Fatalf("size %d: %v", n, err)
		}
		// centre of the biggest star (17, 4.5) must be light; the corner transparent.
		k := float64(n) / 24 * 1.05
		x, y := int(float64(n)/2+(17-12.2)*k), int(float64(n)/2+(4.5-11.05)*k)
		if r, g, b, _ := img.At(x, y).RGBA(); r>>8 < 200 || g>>8 < 200 || b>>8 < 200 {
			t.Errorf("size %d: star pixel (%d,%d) not light", n, x, y)
		}
		if _, _, _, a := img.At(0, 0).RGBA(); a != 0 {
			t.Errorf("size %d: corner not transparent", n)
		}
	}
	if len(PNG()) == 0 {
		t.Fatal("PNG empty")
	}
}
