package lossless

import (
	"image"
	"math"

	"github.com/VaalaCat/go-desktop/frame"
)

// entropyLog is tiny and immutable. The sample is capped at 256 pixels.
var entropyLog = func() (table [257]float64) {
	for i := 1; i < len(table); i++ {
		table[i] = float64(i) * math.Log2(float64(i))
	}
	return
}()

// spatialClearlyBetter uses a bounded sample of both reversible RGB
// predictors, then estimates each of the three ANS symbol-plane entropies.
// Only a substantial spatial advantage avoids the redundant temporal trial;
// ambiguous samples preserve the normal exact candidate competition. This
// changes encoder choice, not the mathematical losslessness of either mode.
func spatialClearlyBetter(previous, current frame.PixelReader, r image.Rectangle) bool {
	if previous == nil || current == nil || previous.Bounds() != current.Bounds() || r.Dx() < 32 || r.Dy() < 32 || int64(r.Dx())*int64(r.Dy()) < 32*1024 {
		return false
	}
	var spatial, temporal [3][256]uint16
	count := 0
	for iy := 0; iy < 16; iy++ {
		y := r.Min.Y + 1 + (r.Dy()-2)*iy/15
		for ix := 0; ix < 16; ix++ {
			x := r.Min.X + 1 + (r.Dx()-2)*ix/15
			a, b := current.Row(y, x-1, 2), previous.Row(y, x-1, 2)
			u, v := current.Row(y-1, x-1, 2), previous.Row(y-1, x-1, 2)
			if len(a) != 8 || len(b) != 8 || len(u) != 8 || len(v) != 8 {
				return false
			}
			var s, t [3]byte
			for c := 0; c < 3; c++ {
				s[c] = a[4+c] - ClampPredictor(a[c], u[4+c], u[c])
				t[c] = (a[4+c] - b[4+c]) - (a[c] - b[c]) - (u[4+c] - v[4+c]) + (u[c] - v[c])
			}
			spatial[0][s[1]]++
			spatial[1][s[2]-s[1]]++
			spatial[2][s[0]-residualAverage(s[2], s[1])]++
			temporal[0][t[1]]++
			temporal[1][t[2]-t[1]]++
			temporal[2][t[0]-residualAverage(t[2], t[1])]++
			count++
		}
	}
	var saved float64
	for plane := 0; plane < 3; plane++ {
		for i := 0; i < 256; i++ {
			saved += entropyLog[spatial[plane][i]] - entropyLog[temporal[plane][i]]
		}
	}
	// Estimated savings >0.45 bits/pixel: strong enough to avoid a whole
	// extra codec pass, not merely a tie from a tiny sample.
	return count > 0 && saved > float64(count)*0.45
}
