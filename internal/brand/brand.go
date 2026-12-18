// Package brand draws the asterism icon in code (no asset file).
package brand

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math"
)

// ss is the supersampling factor per axis (ss*ss samples per pixel).
const ss = 4

type star struct{ x, y, r float64 }

// The mark, in a 24x24 box: four stars joined by three lines.
var (
	stars = []star{{5, 7, 2}, {17, 4.5, 2.4}, {19, 17, 2}, {9, 18.5, 1.6}}
	links = [][2]int{{0, 1}, {1, 2}, {0, 3}}
)

// PNG returns the 64x64 icon.
func PNG() []byte { return PNGSize(64) }

// PNGSize returns the icon as an n x n PNG: a petrol-blue rounded square with the
// constellation (light stars, translucent lines). Small sizes get slightly
// bigger stars and thicker lines so the mark stays legible at 16-32 px.
func PNGSize(n int) []byte {
	if n < 1 {
		n = 1
	}
	img := image.NewNRGBA(image.Rect(0, 0, n, n))
	N := float64(n)
	k := N / 24 * 1.05 // glyph scale; the glyph is centred on (12.2, 11.05)
	boost, lw := 1.0, 1.2*k
	if n <= 32 {
		boost = 1.35
		lw = math.Max(lw, 1.3)
	}
	px := func(v, c float64) float64 { return N/2 + (v-c)*k }
	var sx, sy, sr [4]float64
	for i, s := range stars {
		sx[i], sy[i], sr[i] = px(s.x, 12.2), px(s.y, 11.05), s.r*k*boost
	}
	rad := N * 0.22
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			var r, g, b, a float64 // premultiplied accumulators
			for j := 0; j < ss; j++ {
				for i := 0; i < ss; i++ {
					fx := float64(x) + (float64(i)+0.5)/ss
					fy := float64(y) + (float64(j)+0.5)/ss
					if !inRound(fx, fy, N, rad) {
						continue
					}
					t := (fx + fy) / (2 * N)
					cr, cg, cb := 11-t*5, 92-t*30, 107-t*34 // 0x0b5c6b -> 0x063e49
					if onStar(fx, fy, sx[:], sy[:], sr[:]) {
						cr, cg, cb = 250, 252, 255
					} else if onLink(fx, fy, sx[:], sy[:], lw/2) {
						cr, cg, cb = cr*0.4+250*0.6, cg*0.4+252*0.6, cb*0.4+255*0.6
					}
					r, g, b, a = r+cr, g+cg, b+cb, a+1
				}
			}
			if a > 0 {
				img.SetNRGBA(x, y, color.NRGBA{uint8(r/a + 0.5), uint8(g/a + 0.5), uint8(b/a + 0.5), uint8(255*a/(ss*ss) + 0.5)})
			}
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		panic(err) // encoding to memory cannot fail
	}
	return buf.Bytes()
}

// inRound reports whether (x, y) lies in the n x n square with corner radius r.
func inRound(x, y, n, r float64) bool {
	dx := math.Max(math.Max(r-x, x-(n-r)), 0)
	dy := math.Max(math.Max(r-y, y-(n-r)), 0)
	return dx*dx+dy*dy <= r*r
}

func onStar(x, y float64, sx, sy, sr []float64) bool {
	for i := range sx {
		if math.Hypot(x-sx[i], y-sy[i]) <= sr[i] {
			return true
		}
	}
	return false
}

func onLink(x, y float64, sx, sy []float64, half float64) bool {
	for _, l := range links {
		ax, ay, bx, by := sx[l[0]], sy[l[0]], sx[l[1]], sy[l[1]]
		vx, vy := bx-ax, by-ay
		t := math.Max(0, math.Min(1, ((x-ax)*vx+(y-ay)*vy)/(vx*vx+vy*vy)))
		if math.Hypot(x-(ax+t*vx), y-(ay+t*vy)) <= half {
			return true
		}
	}
	return false
}
