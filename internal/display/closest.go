package display

import (
	"math"
	"slices"
)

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
	return closest(modes, current, width, height, func(m Mode) float64 { return cost(m, width, height, scale) })
}

// ClosestLogical is Closest for systems that may set a mode at a scale other
// than the client's: it compares each mode with the pixels the view has at
// that mode's scale, so the desktop keeps the view's logical size where no
// mode has its pixels, and the client's scale wins only among sizes about as
// close. Without a scale of the client's, it is Closest.
func ClosestLogical(modes []Mode, current Mode, width, height int, scale float64) int {
	return closest(modes, current, width, height, func(m Mode) float64 {
		w, h := scaledTarget(width, height, scale, orOne(m.Scale))
		return cost(m, w, h, scale)
	})
}

// ClosestAt is ClosestLogical for a display whose own scale stays whatever
// its mode, so scales play no part beyond the view's size.
func ClosestAt(modes []Mode, current Mode, width, height int, clientScale, displayScale float64) int {
	width, height = scaledTarget(width, height, clientScale, displayScale)
	return Closest(modes, current, width, height, 0)
}

// scaledTarget converts a view's physical pixels at clientScale to those of
// the same logical size at displayScale.
func scaledTarget(width, height int, clientScale, displayScale float64) (int, int) {
	if width <= 0 || height <= 0 || clientScale <= 0 || displayScale <= 0 {
		return width, height
	}
	targetW := max(1, int(math.Round(float64(width)*displayScale/clientScale)))
	targetH := max(1, int(math.Round(float64(height)*displayScale/clientScale)))
	return targetW, targetH
}

// followScales returns the scales to try each mode at for a view at scale on
// a display at current: the view's, for sharpness, the display's own, and 1,
// without which a display that went to the view's scale would lose the modes
// that only fit at 1. A view at 1 has no pixels for a finer desktop.
func followScales(current, scale float64) []float64 {
	switch {
	case scale <= 0:
		return []float64{current}
	case scale <= 1:
		return []float64{1, scale}
	}
	return []float64{current, scale, 1}
}

func closest(modes []Mode, current Mode, width, height int, cost func(Mode) float64) int {
	if width <= 0 || height <= 0 {
		return -1
	}
	best, bestCost := -1, math.Inf(1)
	for i, m := range modes {
		if m.Width <= 0 || m.Height <= 0 {
			continue
		}
		c := cost(m)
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

// sameSize reports whether modes hold no two sizes or scales, so that no view
// changes a display that has only them.
func sameSize(modes []Mode) bool {
	return !slices.ContainsFunc(modes, func(m Mode) bool {
		return m.Width != modes[0].Width || m.Height != modes[0].Height || m.Scale != modes[0].Scale
	})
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
