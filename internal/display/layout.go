package display

import (
	"cmp"
	"errors"
	"fmt"
	"image"
	"math"
	"slices"
	"sync"
	"time"
)

// AllDisplays shows every display at once, laid out as the system arranges
// them.
const AllDisplays = "*"

// Info is one of the system's displays.
type Info struct {
	// ID names the display across processes, as the journal does.
	ID, Name string
	Primary  bool
	// Bounds is where the display lies in the system's global coordinates:
	// physical pixels on Windows, points on macOS and logical pixels on
	// wlroots.
	Bounds Rect
	// Width × Height is its mode in physical pixels.
	Width, Height int
	Scale         float64
	// Device is the system's own name for it where that is not ID: its GDI
	// device on Windows, which DXGI's outputs name.
	Device string
}

// Rect is a rectangle in a system's global coordinates.
type Rect struct{ X, Y, W, H float64 }

func (r Rect) contains(x, y float64) bool {
	return x >= r.X && x < r.X+r.W && y >= r.Y && y < r.Y+r.H
}

// distance is how far x, y lies outside r, zero inside.
func (r Rect) distance(x, y float64) float64 {
	dx := max(r.X-x, 0, x-(r.X+r.W))
	dy := max(r.Y-y, 0, y-(r.Y+r.H))
	return math.Hypot(dx, dy)
}

// Placed is a shown display and its place in the picture.
type Placed struct {
	Info
	Place image.Rectangle
}

// Target is what a session shows, a picture of Width × Height pixels: one
// display at its own pixels, or every display at its place in a picture of
// them all, side by side as the system arranges them.
type Target struct {
	All           bool
	Shown         []Placed
	Width, Height int
}

// Limits of the picture of all displays, which hardware H.264 encoders
// take: past them, the displays are scaled down to fit.
const (
	maxSide = 4096
	maxArea = 4096 * 2304
)

// NewTarget returns the target showing display id of list: the primary
// display for "", or all of them for AllDisplays.
func NewTarget(list []Info, id string) (Target, error) {
	if len(list) == 0 {
		return Target{}, errors.New("display: the system lists no display")
	}
	if id == AllDisplays {
		return allTarget(list), nil
	}
	i := Find(list, id)
	if i < 0 {
		return Target{}, fmt.Errorf("display: no display %s", id)
	}
	d := list[i]
	return Target{
		Shown:  []Placed{{Info: d, Place: image.Rect(0, 0, d.Width, d.Height)}},
		Width:  d.Width,
		Height: d.Height,
	}, nil
}

// Find returns the index of display id in list, the primary one for "", or
// -1.
func Find(list []Info, id string) int {
	if id == "" {
		if i := slices.IndexFunc(list, func(d Info) bool { return d.Primary }); i >= 0 {
			return i
		}
		if len(list) > 0 {
			return 0
		}
	}
	return slices.IndexFunc(list, func(d Info) bool { return d.ID == id })
}

// allTarget places every display at its bounds, scaled by the most pixels
// any display has to a unit of the system's coordinates, so none loses
// detail unless the picture would grow past what encoders take. Places
// start and end on even pixels, as NV12's halved chroma needs.
func allTarget(list []Info) Target {
	minX, minY := math.Inf(1), math.Inf(1)
	maxX, maxY := math.Inf(-1), math.Inf(-1)
	scale := 0.0
	for _, d := range list {
		b := d.Bounds
		minX, minY = min(minX, b.X), min(minY, b.Y)
		maxX, maxY = max(maxX, b.X+b.W), max(maxY, b.Y+b.H)
		if b.W > 0 {
			scale = max(scale, float64(d.Width)/b.W)
		}
	}
	if scale <= 0 {
		scale = 1
	}
	w, h := (maxX-minX)*scale, (maxY-minY)*scale
	if w > 0 && h > 0 {
		scale *= min(1, maxSide/w, maxSide/h, math.Sqrt(maxArea/(w*h)))
	}
	even := func(v float64) int { return int(math.Round(v/2)) * 2 }
	t := Target{All: true, Width: even((maxX - minX) * scale), Height: even((maxY - minY) * scale)}
	for _, d := range list {
		b := d.Bounds
		place := image.Rect(even((b.X-minX)*scale), even((b.Y-minY)*scale),
			even((b.X+b.W-minX)*scale), even((b.Y+b.H-minY)*scale))
		t.Shown = append(t.Shown, Placed{Info: d, Place: place})
	}
	return t
}

// Locate returns the shown display a picture's pixel lies on, the nearest
// one for a pixel between them, and the pixel's place on it in the
// display's own physical pixels, within its mode.
func (t Target) Locate(x, y float64) (i int, dx, dy float64) {
	i = t.nearest(func(p Placed) (bool, float64) {
		r := p.Place
		in := x >= float64(r.Min.X) && x < float64(r.Max.X) && y >= float64(r.Min.Y) && y < float64(r.Max.Y)
		return in, Rect{float64(r.Min.X), float64(r.Min.Y), float64(r.Dx()), float64(r.Dy())}.distance(x, y)
	})
	if i < 0 {
		return -1, 0, 0
	}
	p := t.Shown[i]
	dx = clamp((x-float64(p.Place.Min.X))*float64(p.Width)/float64(max(p.Place.Dx(), 1)), float64(p.Width))
	dy = clamp((y-float64(p.Place.Min.Y))*float64(p.Height)/float64(max(p.Place.Dy(), 1)), float64(p.Height))
	return i, dx, dy
}

// ToGlobal returns the global coordinates of a picture's pixel, on the
// display Locate finds.
func (t Target) ToGlobal(x, y float64) (gx, gy float64) {
	i, dx, dy := t.Locate(x, y)
	if i < 0 {
		return 0, 0
	}
	d := t.Shown[i]
	b := d.Bounds
	gx = b.X + dx*b.W/float64(max(d.Width, 1))
	gy = b.Y + dy*b.H/float64(max(d.Height, 1))
	// Short of the far edges, which are the next display's.
	return max(b.X, min(gx, b.X+b.W-1e-3)), max(b.Y, min(gy, b.Y+b.H-1e-3))
}

// FromGlobal returns the picture's pixel at global coordinates gx, gy, and
// whether a shown display holds them; one outside lands on the edge of the
// nearest.
func (t Target) FromGlobal(gx, gy float64) (x, y int, inside bool) {
	i := t.nearest(func(p Placed) (bool, float64) {
		return p.Bounds.contains(gx, gy), p.Bounds.distance(gx, gy)
	})
	if i < 0 {
		return 0, 0, false
	}
	p := t.Shown[i]
	b := p.Bounds
	inside = b.contains(gx, gy)
	fx := clamp((gx-b.X)/max(b.W, 1e-9), 1) * float64(p.Place.Dx())
	fy := clamp((gy-b.Y)/max(b.H, 1e-9), 1) * float64(p.Place.Dy())
	x = min(p.Place.Min.X+int(math.Round(fx)), p.Place.Max.X-1)
	y = min(p.Place.Min.Y+int(math.Round(fy)), p.Place.Max.Y-1)
	return max(x, p.Place.Min.X), max(y, p.Place.Min.Y), inside
}

// Display returns the shown display holding global coordinates gx, gy, or
// the nearest.
func (t Target) Display(gx, gy float64) (Info, bool) {
	i := t.nearest(func(p Placed) (bool, float64) {
		return p.Bounds.contains(gx, gy), p.Bounds.distance(gx, gy)
	})
	if i < 0 {
		return Info{}, false
	}
	return t.Shown[i].Info, true
}

// Clamp returns gx, gy moved onto the nearest shown display.
func (t Target) Clamp(gx, gy float64) (float64, float64) {
	d, ok := t.Display(gx, gy)
	if !ok {
		return gx, gy
	}
	b := d.Bounds
	return max(b.X, min(gx, b.X+b.W-1e-3)), max(b.Y, min(gy, b.Y+b.H-1e-3))
}

// nearest returns the first shown display test says holds a point, else
// the one it puts nearest.
func (t Target) nearest(test func(Placed) (bool, float64)) int {
	best, bestDist := -1, math.Inf(1)
	for i, p := range t.Shown {
		in, dist := test(p)
		if in {
			return i
		}
		if dist < bestDist {
			best, bestDist = i, dist
		}
	}
	return best
}

func clamp(v, limit float64) float64 { return max(0, min(v, limit)) }

// Same reports whether t and u show the same displays at the same places.
func (t Target) Same(u Target) bool {
	return t.All == u.All && t.Width == u.Width && t.Height == u.Height && slices.Equal(t.Shown, u.Shown)
}

// refreshEvery bounds how long a Selector's target may lag the system's
// displays.
const refreshEvery = 150 * time.Millisecond

// Selector holds which display the backends of a server show, and their
// target as the system's displays change. It is safe for concurrent use.
type Selector struct {
	list func() ([]Info, error)

	mu      sync.Mutex
	id      string
	changed chan struct{}
	target  Target
	err     error
	at      time.Time
	// stand is the virtual display standing in for a display, if any.
	stand standIn
	// seen are the displays the system listed, by ID, for the name of one
	// that a virtual display hides, as a mirror set does on macOS.
	seen map[string]Info
}

// standIn is a virtual display, vid, standing in for display id, which was
// the primary one as it began to.
type standIn struct {
	id, vid string
	primary bool
}

// NewSelector returns a selector showing the primary display of those list
// returns.
func NewSelector(list func() ([]Info, error)) *Selector {
	return &Selector{list: list, changed: make(chan struct{})}
}

// List returns the system's displays as sessions show them: a virtual
// display standing in for another goes by that one's ID and name, at its
// own place and mode, and the display it stands in for is not listed.
func (s *Selector) List() ([]Info, error) {
	list, err := s.list()
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.see(list)
	return standInList(list, s.stand, s.seen[s.stand.id]), nil
}

// see notes the displays of list. The caller holds mu.
func (s *Selector) see(list []Info) {
	if s.seen == nil {
		s.seen = map[string]Info{}
	}
	for _, d := range list {
		if d.ID != s.stand.vid {
			s.seen[d.ID] = d
		}
	}
}

// standInList returns list with stand's virtual display in the place of
// the display it stands in for, which was last listed as was.
func standInList(list []Info, stand standIn, was Info) []Info {
	v := Find(list, stand.vid)
	if stand.vid == "" || v < 0 {
		return list
	}
	if p := Find(list, stand.id); p >= 0 {
		was = list[p]
	}
	out := make([]Info, 0, len(list))
	for i, d := range list {
		switch {
		case i == v:
			d.ID, d.Name, d.Device = stand.id, cmp.Or(was.Name, d.Name), was.Device
			d.Primary = d.Primary || was.Primary
			out = append(out, d)
		case d.ID != stand.id:
			if d.Primary && list[v].Primary {
				d.Primary = false
			}
			out = append(out, d)
		}
	}
	// The primary one first, as the system lists them.
	slices.SortStableFunc(out, func(a, b Info) int { return boolCmp(b.Primary, a.Primary) })
	return out
}

func boolCmp(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}

// StandIn has virtual display vid stand in for display id: capture, the
// cursor and input show it wherever they would show id, as the primary one
// too if id was. A vid of "" ends that.
func (s *Selector) StandIn(id, vid string) {
	primary := false
	if list, err := s.list(); err == nil {
		if i := Find(list, ""); i >= 0 {
			primary = list[i].ID == id || list[i].ID == vid
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if vid == "" {
		if s.stand.id != id {
			return
		}
		s.stand = standIn{}
	} else {
		s.stand = standIn{id: id, vid: vid, primary: primary}
	}
	s.at = time.Time{}
	close(s.changed)
	s.changed = make(chan struct{})
}

// shown returns the display the backends show for the one shown. The
// caller holds mu.
func (s *Selector) shown() string {
	if st := s.stand; st.vid != "" && (s.id == st.id || s.id == "" && st.primary) {
		return st.vid
	}
	return s.id
}

// Show shows display id, the primary one for "", or every display with
// AllDisplays. It fails for a display the system does not list.
func (s *Selector) Show(id string) error {
	if id != AllDisplays && id != "" {
		list, err := s.List()
		if err != nil {
			return err
		}
		if Find(list, id) < 0 {
			return fmt.Errorf("display: no display %s", id)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if id == s.id {
		return nil
	}
	s.id = id
	s.at = time.Time{}
	close(s.changed)
	s.changed = make(chan struct{})
	return nil
}

// Shown returns the display the backends show, as Show took it unless a
// virtual display stands in for it, and a channel closed once that changes.
func (s *Selector) Shown() (id string, changed <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.shown(), s.changed
}

// Target returns what the shown display's backends show now, listing the
// displays again once the last list is older than refreshEvery. A display
// that went away shows the primary one.
func (s *Selector) Target() (Target, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.at.IsZero() && time.Since(s.at) < refreshEvery {
		return s.target, s.err
	}
	s.at = time.Now()
	list, err := s.list()
	if err == nil {
		s.see(list)
		id := s.shown()
		if id != AllDisplays && Find(list, id) < 0 {
			id = ""
		}
		s.target, err = NewTarget(list, id)
	}
	s.err = err
	return s.target, err
}
