//go:build linux

package x11test

import (
	"github.com/nsgo-dev/nsgo-remote/internal/x11"
)

func (c *client) randr(minor byte, b []byte) {
	s := c.s
	switch minor {
	case 0:
		c.reply(0, x11.Body(uint32(1), uint32(5)))
	case 4:
		c.randrMask = uint16(u16(b, 4))
	case 7: // SetScreenSize
		w, h := u16(b, 4), u16(b, 6)
		for _, o := range s.Outputs {
			if mw, mh := s.crtcSize(o); mw > 0 && (o.X+mw > w || o.Y+mh > h) {
				c.fail(8, randrMajor, minor, 0)
				return
			}
		}
		s.Width, s.Height = w, h
		s.screenChanged()
	case 8, 25: // GetScreenResources, GetScreenResourcesCurrent
		var crtcs, outputs []uint32
		var modes, names []byte
		for _, o := range s.Outputs {
			crtcs = append(crtcs, o.Crtc)
			outputs = append(outputs, o.ID)
		}
		for _, m := range s.Modes {
			modes = append(modes, x11.Body(m.ID, uint16(m.Width), uint16(m.Height), uint32(m.Clock),
				uint16(0), uint16(0), uint16(m.HTotal), uint16(0), uint16(0), uint16(0), uint16(m.VTotal),
				uint16(0), uint32(0))...)
		}
		c.reply(0, x11.Body(s.time, s.configTime, uint16(len(crtcs)), uint16(len(outputs)), uint16(len(s.Modes)),
			uint16(len(names)), uint32(0), uint32(0), crtcs, outputs, modes))
	case 9: // GetOutputInfo
		for _, o := range s.Outputs {
			if o.ID == u32(b, 0) {
				c.reply(0, x11.Body(s.time, o.Crtc, uint32(600), uint32(340), uint8(0), uint8(0),
					uint16(1), uint16(len(o.Modes)), uint16(1), uint16(0), uint16(len(o.Name)),
					[]uint32{o.Crtc}, o.Modes, o.Name))
				return
			}
		}
		c.fail(2, randrMajor, minor, u32(b, 0))
	case 20: // GetCrtcInfo
		o := s.output(u32(b, 0))
		if o == nil {
			c.fail(2, randrMajor, minor, u32(b, 0))
			return
		}
		w, h := s.crtcSize(o)
		var outputs []uint32
		if o.Mode != 0 {
			outputs = []uint32{o.ID}
		}
		c.reply(0, x11.Body(s.time, int16(o.X), int16(o.Y), uint16(w), uint16(h), o.Mode, uint16(1), uint16(1),
			uint16(len(outputs)), uint16(1), outputs, []uint32{o.ID}))
	case 21: // SetCrtcConfig
		o := s.output(u32(b, 0))
		if o == nil {
			c.fail(2, randrMajor, minor, u32(b, 0))
			return
		}
		if u32(b, 8) != s.configTime {
			c.reply(1, x11.Body(s.time))
			return
		}
		x, y, mode := i16(b, 12), i16(b, 14), u32(b, 16)
		if mode != 0 {
			m, ok := s.mode(mode)
			if !ok {
				c.fail(2, randrMajor, minor, mode)
				return
			}
			if x+m.Width > s.Width || y+m.Height > s.Height {
				c.fail(8, randrMajor, minor, 0)
				return
			}
		}
		o.X, o.Y, o.Mode = x, y, mode
		s.time += 10
		w, h := s.crtcSize(o)
		for _, cl := range s.clients {
			if cl.randrMask&2 != 0 {
				cl.event(RandREvent+1, 0, x11.Body(s.time, uint32(Root), o.Crtc, mode, uint16(1), uint16(0),
					int16(x), int16(y), uint16(w), uint16(h)))
			}
		}
		c.reply(0, x11.Body(s.time))
	case 31: // GetOutputPrimary
		c.reply(0, x11.Body(s.Primary))
	default:
		c.fail(1, randrMajor, minor, 0)
	}
}

// screenChanged tells the clients watching that the screen's size changed.
func (s *Server) screenChanged() {
	for _, cl := range s.clients {
		if w, ok := s.windows[Root]; ok && w.masks[cl]&x11.StructureNotifyMask != 0 {
			cl.event(x11.ConfigureNotify, 0, x11.Body(uint32(Root), uint32(Root), uint32(0),
				int16(0), int16(0), uint16(s.Width), uint16(s.Height), uint16(0), uint8(0)))
		}
		if cl.randrMask&1 != 0 {
			cl.event(RandREvent, 1, x11.Body(s.time, s.configTime, uint32(Root), uint32(Root), uint16(0), uint16(0),
				uint16(s.Width), uint16(s.Height), uint16(508), uint16(286)))
		}
	}
}

// Resize changes the screen's size, as another client could, telling the
// clients watching.
func (s *Server) Resize(width, height int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Width, s.Height = width, height
	s.screenChanged()
}
