package display

import "math"

// scaleWeight weighs a scale's distance from the client's against the
// size's: a wrong scale costs about as much as a size 8% off in both
// directions, so the same pixels at the client's scale win, but a scale
// never buys a much worse size.
const scaleWeight = 0.25

// Closest returns the index in modes of the mode closest to a view of
// width × height physical pixels at scale, or -1 without modes. It weighs
// how far each side is off, and the aspect ratio's distance twice over,
// since a view fits a picture of another shape only with bars; then the
// scale, when scale is above zero. Of modes
// as close, it keeps current, then takes the highest refresh rate, so a
// view that already fits changes nothing.
func Closest(modes []Mode, current Mode, width, height int, scale float64) int {
	if width <= 0 || height <= 0 {
		return -1
	}
	best, bestCost := -1, math.Inf(1)
	for i, m := range modes {
		if m.Width <= 0 || m.Height <= 0 {
			continue
		}
		c := cost(m, width, height, scale)
		switch {
		case best < 0 || c < bestCost-1e-9:
		case c > bestCost+1e-9, modes[best] == current:
			continue
		case m != current && m.Refresh <= modes[best].Refresh:
			continue
		}
		best, bestCost = i, c
	}
	return best
}

func cost(m Mode, width, height int, scale float64) float64 {
	dw := math.Log(float64(m.Width) / float64(width))
	dh := math.Log(float64(m.Height) / float64(height))
	c := math.Abs(dw) + math.Abs(dh) + 2*math.Abs(dw-dh)
	if scale > 0 {
		c += scaleWeight * math.Abs(math.Log(orOne(m.Scale)/scale))
	}
	return c
}

func orOne(scale float64) float64 {
	if scale <= 0 {
		return 1
	}
	return scale
}

// Fits reports whether the mode Closest picks has exactly width × height
// pixels, so the view shows it without bars.
func Fits(modes []Mode, current Mode, width, height int, scale float64) bool {
	i := Closest(modes, current, width, height, scale)
	return i >= 0 && modes[i].Width == width && modes[i].Height == height
}

// WholeScale returns the scale nearest scale, of those wl_fixed holds, that
// divides width × height into whole logical pixels, or 1.
func WholeScale(width, height int, scale float64) float64 {
	if scale <= 1 {
		return 1
	}
	target := int(math.Round(scale * 256))
	for d := 0; d <= target-256; d++ {
		for _, n := range []int{target - d, target + d} {
			if s := float64(n) / 256; n >= 256 && whole(width, s) && whole(height, s) {
				return s
			}
		}
	}
	return 1
}

func whole(pixels int, scale float64) bool {
	v := float64(pixels) / scale
	return math.Abs(v-math.Round(v)) < 1e-3
}
