package inject

import (
	"math"

	"github.com/nsgo-dev/nsgo-remote/internal/display"
	"github.com/nsgo-dev/nsgo-remote/internal/windows"
)

// placer maps the picture's pixels onto the desktop for both injectors.
// Without a selector the picture is the primary monitor, which absolute
// input spans by default; with one, the picture shows what it shows, placed
// across the virtual desktop of every monitor, which absolute input spans
// with MOUSEEVENTF_VIRTUALDESK and a HID absolute mouse spans as a tablet
// does.
type placer struct {
	sel *display.Selector

	// Hooks for unit tests; nil uses Windows'.
	virtualScreenFn func() (x, y, w, h int)
}

// place returns where the picture's pixel x, y lies on the area absolute
// input spans, an area w × h whose origin is at ox, oy of the desktop, and
// whether that area is the virtual desktop. primary is the primary
// monitor's size.
func (p placer) place(x, y int, primary func() (int, int)) (px, py, w, h, ox, oy int, virtual bool) {
	if p.sel != nil {
		if t, err := p.sel.Target(); err == nil {
			gx, gy := t.ToGlobal(float64(x), float64(y))
			vx, vy, vw, vh := p.virtualScreen()
			if vw > 0 && vh > 0 {
				return int(math.Floor(gx)) - vx, int(math.Floor(gy)) - vy, vw, vh, vx, vy, true
			}
		}
	}
	w, h = primary()
	return x, y, w, h, 0, 0, false
}

func (p placer) virtualScreen() (x, y, w, h int) {
	if p.virtualScreenFn != nil {
		return p.virtualScreenFn()
	}
	return windows.VirtualScreen()
}
