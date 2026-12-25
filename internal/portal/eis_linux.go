//go:build linux && !android

package portal

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
)

// libei.so.1 event types and capability bitmasks (stable libei 1.x ABI).
const (
	eiEventConnect       = 1
	eiEventDisconnect    = 2
	eiEventSeatAdded     = 3
	eiEventSeatRemoved   = 4
	eiEventDeviceAdded   = 5
	eiEventDeviceRemoved = 6
	eiEventDevicePaused  = 7
	eiEventDeviceResumed = 8

	eiCapPointer         = 1 << 0
	eiCapPointerAbsolute = 1 << 1
	eiCapKeyboard        = 1 << 2
	eiCapButton          = 1 << 4
	eiCapScroll          = 1 << 5

	evdevKeyLeftCtrl  = 29
	evdevKeyLeftShift = 42
	evdevKeyEnter     = 28
	evdevKeyU         = 22
)

var (
	eiLoadOnce sync.Once
	eiLoadErr  error

	eiNewSender        func(uintptr) uintptr
	eiUnref            func(uintptr) uintptr
	eiConfigureName    func(uintptr, string)
	eiSetupBackendFD   func(uintptr, int32) int32
	eiGetFD            func(uintptr) int32
	eiDispatch         func(uintptr)
	eiGetEvent         func(uintptr) uintptr
	eiEventUnref       func(uintptr) uintptr
	eiEventGetType     func(uintptr) int32
	eiEventGetSeat     func(uintptr) uintptr
	eiEventGetDevice   func(uintptr) uintptr
	eiSeatHasCap       func(uintptr, int32) bool
	eiSeatBindCap      func(uintptr, int32, uintptr)
	eiDeviceRef        func(uintptr) uintptr
	eiDeviceUnref      func(uintptr) uintptr
	eiDeviceHasCap     func(uintptr, int32) bool
	eiDeviceGetRegion  func(uintptr, uintptr) uintptr
	eiDeviceGetKeymap  func(uintptr) uintptr
	eiKeymapGetFD      func(uintptr) int32
	eiKeymapGetSize    func(uintptr) uint32
	eiRegionGetX       func(uintptr) uint32
	eiRegionGetY       func(uintptr) uint32
	eiRegionGetW       func(uintptr) uint32
	eiRegionGetH       func(uintptr) uint32
	eiRegionGetScale   func(uintptr) float64
	eiRegionGetMapID   func(uintptr) *byte
	eiDeviceStartEmul  func(uintptr, uint32)
	eiDeviceStopEmul   func(uintptr)
	eiDevicePtrMotion  func(uintptr, float64, float64)
	eiDevicePtrAbs     func(uintptr, float64, float64)
	eiDeviceButton     func(uintptr, uint32, bool)
	eiDeviceScrollDisc func(uintptr, int32, int32)
	eiDeviceKey        func(uintptr, uint32, bool)
	eiDeviceFrame      func(uintptr, uint64)
	eiNow              func(uintptr) uint64

	xkbLoadOnce   sync.Once
	xkbLoadErr    error
	xkbCtxNew     func(int32) uintptr
	xkbCtxUnref   func(uintptr)
	xkbMapFromStr func(uintptr, string, int32, int32) uintptr
	xkbMapUnref   func(uintptr)
	xkbMapMinKC   func(uintptr) uint32
	xkbMapMaxKC   func(uintptr) uint32
	xkbMapNumLvls func(uintptr, uint32, uint32) uint32
	xkbMapKeySyms func(uintptr, uint32, uint32, uint32, **uint32) int32
)

func loadEI() error {
	eiLoadOnce.Do(func() {
		lib, err := purego.Dlopen("libei.so.1", purego.RTLD_NOW)
		if err != nil {
			eiLoadErr = err
			return
		}
		for name, fn := range map[string]any{
			"ei_new_sender":                     &eiNewSender,
			"ei_unref":                          &eiUnref,
			"ei_configure_name":                 &eiConfigureName,
			"ei_setup_backend_fd":               &eiSetupBackendFD,
			"ei_get_fd":                         &eiGetFD,
			"ei_dispatch":                       &eiDispatch,
			"ei_get_event":                      &eiGetEvent,
			"ei_event_unref":                    &eiEventUnref,
			"ei_event_get_type":                 &eiEventGetType,
			"ei_event_get_seat":                 &eiEventGetSeat,
			"ei_event_get_device":               &eiEventGetDevice,
			"ei_seat_has_capability":            &eiSeatHasCap,
			"ei_seat_bind_capabilities":         &eiSeatBindCap,
			"ei_device_ref":                     &eiDeviceRef,
			"ei_device_unref":                   &eiDeviceUnref,
			"ei_device_has_capability":          &eiDeviceHasCap,
			"ei_device_get_region":              &eiDeviceGetRegion,
			"ei_device_keyboard_get_keymap":     &eiDeviceGetKeymap,
			"ei_keymap_get_fd":                  &eiKeymapGetFD,
			"ei_keymap_get_size":                &eiKeymapGetSize,
			"ei_region_get_x":                   &eiRegionGetX,
			"ei_region_get_y":                   &eiRegionGetY,
			"ei_region_get_width":               &eiRegionGetW,
			"ei_region_get_height":              &eiRegionGetH,
			"ei_region_get_physical_scale":      &eiRegionGetScale,
			"ei_region_get_mapping_id":          &eiRegionGetMapID,
			"ei_device_start_emulating":         &eiDeviceStartEmul,
			"ei_device_stop_emulating":          &eiDeviceStopEmul,
			"ei_device_pointer_motion":          &eiDevicePtrMotion,
			"ei_device_pointer_motion_absolute": &eiDevicePtrAbs,
			"ei_device_button_button":           &eiDeviceButton,
			"ei_device_scroll_discrete":         &eiDeviceScrollDisc,
			"ei_device_keyboard_key":            &eiDeviceKey,
			"ei_device_frame":                   &eiDeviceFrame,
			"ei_now":                            &eiNow,
		} {
			sym, err := purego.Dlsym(lib, name)
			if err != nil {
				eiLoadErr = fmt.Errorf("portal: libei lacks %s: %w", name, err)
				return
			}
			purego.RegisterFunc(fn, sym)
		}
	})
	return eiLoadErr
}

func loadXKB() error {
	xkbLoadOnce.Do(func() {
		lib, err := purego.Dlopen("libxkbcommon.so.0", purego.RTLD_NOW)
		if err != nil {
			xkbLoadErr = err
			return
		}
		for name, fn := range map[string]any{
			"xkb_context_new":                  &xkbCtxNew,
			"xkb_context_unref":                &xkbCtxUnref,
			"xkb_keymap_new_from_string":       &xkbMapFromStr,
			"xkb_keymap_unref":                 &xkbMapUnref,
			"xkb_keymap_min_keycode":           &xkbMapMinKC,
			"xkb_keymap_max_keycode":           &xkbMapMaxKC,
			"xkb_keymap_num_levels_for_key":    &xkbMapNumLvls,
			"xkb_keymap_key_get_syms_by_level": &xkbMapKeySyms,
		} {
			sym, err := purego.Dlsym(lib, name)
			if err != nil {
				xkbLoadErr = err
				return
			}
			purego.RegisterFunc(fn, sym)
		}
	})
	return xkbLoadErr
}

func eisAvailable() bool { return loadEI() == nil }

type eisRegion struct {
	x, y, w, h uint32
	scale      float64
	mappingID  string
}

type eisDevice struct {
	ptr     uintptr
	caps    uint32
	regions []eisRegion
	resumed bool
}

type eisKeyCombo struct {
	code  uint32
	shift bool
}

// eisClient injects input directly over an EIS socket returned by
// org.freedesktop.portal.RemoteDesktop.ConnectToEIS.
type eisClient struct {
	mappingID string

	mu           sync.Mutex
	ctx          uintptr
	closed       bool
	seq          uint32
	devices      map[uintptr]*eisDevice
	absDev       *eisDevice
	relDev       *eisDevice
	kbdDev       *eisDevice
	lastPtrDev   *eisDevice
	symMap       map[uint32]eisKeyCombo
	activeSyms   map[int32]eisKeyCombo
	ready        chan struct{}
	readyOnce    sync.Once
	disconnected bool

	epFD  int
	wakeR int
	wakeW int
	done  chan struct{}
}

// openEIS connects over fd and waits for the input devices, giving up once
// ctx is done.
func openEIS(ctx context.Context, fd int, mappingID string) (eisInput, error) {
	if err := loadEI(); err != nil {
		syscall.Close(fd)
		return nil, err
	}
	ei := eiNewSender(0)
	if ei == 0 {
		syscall.Close(fd)
		return nil, errors.New("portal: ei_new_sender failed")
	}
	eiConfigureName(ei, "nsgo-remote")
	if rc := eiSetupBackendFD(ei, int32(fd)); rc != 0 {
		if eiGetFD(ei) != int32(fd) {
			syscall.Close(fd)
		}
		eiUnref(ei)
		return nil, fmt.Errorf("portal: ei_setup_backend_fd failed: %d", rc)
	}
	epFD, err := syscall.EpollCreate1(syscall.EPOLL_CLOEXEC)
	if err != nil {
		eiUnref(ei)
		return nil, err
	}
	var pipeFDs [2]int
	if err := syscall.Pipe2(pipeFDs[:], syscall.O_CLOEXEC|syscall.O_NONBLOCK); err != nil {
		syscall.Close(epFD)
		eiUnref(ei)
		return nil, err
	}
	eiFD := int(eiGetFD(ei))
	for _, f := range []int{eiFD, pipeFDs[0]} {
		ev := syscall.EpollEvent{Events: syscall.EPOLLIN, Fd: int32(f)}
		if err := syscall.EpollCtl(epFD, syscall.EPOLL_CTL_ADD, f, &ev); err != nil {
			syscall.Close(pipeFDs[0])
			syscall.Close(pipeFDs[1])
			syscall.Close(epFD)
			eiUnref(ei)
			return nil, err
		}
	}
	c := &eisClient{
		mappingID:  mappingID,
		ctx:        ei,
		seq:        1,
		devices:    map[uintptr]*eisDevice{},
		symMap:     defaultKeysymMap(),
		activeSyms: map[int32]eisKeyCombo{},
		ready:      make(chan struct{}),
		epFD:       epFD,
		wakeR:      pipeFDs[0],
		wakeW:      pipeFDs[1],
		done:       make(chan struct{}),
	}
	c.mu.Lock()
	eiDispatch(c.ctx)
	c.drainEventsLocked()
	c.mu.Unlock()
	go c.loop(eiFD)

	// Wait briefly for the compositor to announce and resume initial devices.
	select {
	case <-c.ready:
	case <-time.After(1500 * time.Millisecond):
	case <-ctx.Done():
		c.Close()
		return nil, ctx.Err()
	}
	return c, nil
}

func (c *eisClient) loop(eiFD int) {
	defer close(c.done)
	var events [4]syscall.EpollEvent
	for {
		n, err := syscall.EpollWait(c.epFD, events[:], -1)
		if err != nil {
			if errors.Is(err, syscall.EINTR) {
				continue
			}
			return
		}
		wake := false
		readable := false
		for i := range n {
			if int(events[i].Fd) == c.wakeR {
				wake = true
			}
			if int(events[i].Fd) == eiFD {
				readable = true
			}
		}
		if wake {
			return
		}
		if readable {
			c.mu.Lock()
			if !c.closed {
				eiDispatch(c.ctx)
				c.drainEventsLocked()
			}
			disc := c.disconnected
			c.mu.Unlock()
			if disc {
				return
			}
		}
	}
}

func (c *eisClient) drainEventsLocked() {
	for {
		ev := eiGetEvent(c.ctx)
		if ev == 0 {
			return
		}
		switch eiEventGetType(ev) {
		case eiEventDisconnect:
			c.disconnected = true
			c.readyOnce.Do(func() { close(c.ready) })
		case eiEventSeatAdded:
			seat := eiEventGetSeat(ev)
			for _, capBit := range []int32{eiCapPointer, eiCapPointerAbsolute, eiCapKeyboard, eiCapButton, eiCapScroll} {
				if eiSeatHasCap(seat, capBit) {
					eiSeatBindCap(seat, capBit, 0)
				}
			}
		case eiEventDeviceAdded:
			dev := eiEventGetDevice(ev)
			eiDeviceRef(dev)
			var caps uint32
			for _, capBit := range []int32{eiCapPointer, eiCapPointerAbsolute, eiCapKeyboard, eiCapButton, eiCapScroll} {
				if eiDeviceHasCap(dev, capBit) {
					caps |= uint32(capBit)
				}
			}
			var regions []eisRegion
			for idx := uintptr(0); ; idx++ {
				reg := eiDeviceGetRegion(dev, idx)
				if reg == 0 {
					break
				}
				regions = append(regions, eisRegion{
					x:         eiRegionGetX(reg),
					y:         eiRegionGetY(reg),
					w:         eiRegionGetW(reg),
					h:         eiRegionGetH(reg),
					scale:     eiRegionGetScale(reg),
					mappingID: cString(eiRegionGetMapID(reg)),
				})
			}
			d := &eisDevice{ptr: dev, caps: caps, regions: regions}
			c.devices[dev] = d
			if caps&eiCapKeyboard != 0 {
				if km := eiDeviceGetKeymap(dev); km != 0 {
					if m := parseEIXKBKeymap(int(eiKeymapGetFD(km)), int(eiKeymapGetSize(km))); len(m) > 0 {
						c.symMap = m
					}
				}
			}
		case eiEventDeviceResumed:
			dev := eiEventGetDevice(ev)
			if d := c.devices[dev]; d != nil {
				if !d.resumed {
					d.resumed = true
					eiDeviceStartEmul(dev, c.seq)
					c.seq++
				}
				c.pickDevicesLocked()
				if (c.absDev != nil || c.relDev != nil) && c.kbdDev != nil {
					c.readyOnce.Do(func() { close(c.ready) })
				}
			}
		case eiEventDevicePaused:
			dev := eiEventGetDevice(ev)
			if d := c.devices[dev]; d != nil && d.resumed {
				d.resumed = false
				eiDeviceStopEmul(dev)
				c.pickDevicesLocked()
			}
		case eiEventDeviceRemoved:
			dev := eiEventGetDevice(ev)
			if d := c.devices[dev]; d != nil {
				delete(c.devices, dev)
				if c.lastPtrDev == d {
					c.lastPtrDev = nil
				}
				c.pickDevicesLocked()
				eiDeviceUnref(dev)
			}
		}
		eiEventUnref(ev)
	}
}

func (c *eisClient) pickDevicesLocked() {
	c.absDev, c.relDev, c.kbdDev = nil, nil, nil
	for _, d := range c.devices {
		if !d.resumed {
			continue
		}
		if d.caps&eiCapPointerAbsolute != 0 && c.absDev == nil {
			c.absDev = d
		}
		if d.caps&eiCapPointer != 0 && c.relDev == nil {
			c.relDev = d
		}
		if d.caps&eiCapKeyboard != 0 && c.kbdDev == nil {
			c.kbdDev = d
		}
	}
	if c.lastPtrDev == nil || !c.lastPtrDev.resumed {
		if c.absDev != nil {
			c.lastPtrDev = c.absDev
		} else {
			c.lastPtrDev = c.relDev
		}
	}
}

func (c *eisClient) regionLocked(d *eisDevice) (eisRegion, bool) {
	if len(d.regions) == 0 {
		return eisRegion{}, false
	}
	if c.mappingID != "" {
		for _, r := range d.regions {
			if r.mappingID == c.mappingID {
				return r, true
			}
		}
	}
	return d.regions[0], true
}

func (c *eisClient) PointerMotionAbsolute(x, y float64, frameW, frameH int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.absDev == nil {
		return
	}
	ex, ey := x, y
	if r, ok := c.regionLocked(c.absDev); ok {
		switch {
		case r.w > 0 && r.h > 0 && frameW > 0 && frameH > 0:
			ex = float64(r.x) + x*float64(r.w)/float64(frameW)
			ey = float64(r.y) + y*float64(r.h)/float64(frameH)
		case r.scale > 0:
			ex = float64(r.x) + x/r.scale
			ey = float64(r.y) + y/r.scale
		}
		if r.w > 0 {
			ex = min(max(ex, float64(r.x)), float64(r.x+r.w))
		}
		if r.h > 0 {
			ey = min(max(ey, float64(r.y)), float64(r.y+r.h))
		}
	}
	c.lastPtrDev = c.absDev
	eiDevicePtrAbs(c.absDev.ptr, ex, ey)
	eiDeviceFrame(c.absDev.ptr, eiNow(c.ctx))
}

func (c *eisClient) PointerMotion(dx, dy float64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.relDev == nil {
		return
	}
	c.lastPtrDev = c.relDev
	eiDevicePtrMotion(c.relDev.ptr, dx, dy)
	eiDeviceFrame(c.relDev.ptr, eiNow(c.ctx))
}

func (c *eisClient) ptrDeviceLocked(capBit uint32) *eisDevice {
	if c.lastPtrDev != nil && c.lastPtrDev.resumed && c.lastPtrDev.caps&capBit != 0 {
		return c.lastPtrDev
	}
	if c.absDev != nil && c.absDev.caps&capBit != 0 {
		return c.absDev
	}
	if c.relDev != nil && c.relDev.caps&capBit != 0 {
		return c.relDev
	}
	for _, d := range c.devices {
		if d.resumed && d.caps&capBit != 0 {
			return d
		}
	}
	return nil
}

func (c *eisClient) PointerButton(button int32, pressed bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	dev := c.ptrDeviceLocked(eiCapButton)
	if dev == nil {
		return
	}
	eiDeviceButton(dev.ptr, uint32(button), pressed)
	eiDeviceFrame(dev.ptr, eiNow(c.ctx))
}

func (c *eisClient) PointerAxisDiscrete(axis uint32, steps int32) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	dev := c.ptrDeviceLocked(eiCapScroll)
	if dev == nil {
		return
	}
	var dx, dy int32
	if axis == 0 {
		dy = steps * 120
	} else {
		dx = steps * 120
	}
	eiDeviceScrollDisc(dev.ptr, dx, dy)
	eiDeviceFrame(dev.ptr, eiNow(c.ctx))
}

func (c *eisClient) KeyboardKeycode(code int32, pressed bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.kbdDev == nil {
		return
	}
	eiDeviceKey(c.kbdDev.ptr, uint32(code), pressed)
	eiDeviceFrame(c.kbdDev.ptr, eiNow(c.ctx))
}

func (c *eisClient) KeyboardKeysym(sym int32, pressed bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.kbdDev == nil {
		return
	}
	sendKey := func(code uint32, down bool) {
		eiDeviceKey(c.kbdDev.ptr, code, down)
		eiDeviceFrame(c.kbdDev.ptr, eiNow(c.ctx))
	}
	if !pressed {
		if combo, ok := c.activeSyms[sym]; ok {
			delete(c.activeSyms, sym)
			sendKey(combo.code, false)
			if combo.shift {
				sendKey(evdevKeyLeftShift, false)
			}
		}
		return
	}
	if combo, ok := c.symMap[uint32(sym)]; ok {
		c.activeSyms[sym] = combo
		if combo.shift {
			sendKey(evdevKeyLeftShift, true)
		}
		sendKey(combo.code, true)
		return
	}
	// Fallback for Unicode characters outside the active keymap: GTK/Wayland
	// Ctrl+Shift+U <hex> Enter.
	var r rune
	switch {
	case sym&0x01000000 != 0:
		r = rune(sym & 0x00ffffff)
	case sym >= 0x20 && sym < 0x100:
		r = rune(sym)
	default:
		return
	}
	sendKey(evdevKeyLeftCtrl, true)
	sendKey(evdevKeyLeftShift, true)
	sendKey(evdevKeyU, true)
	sendKey(evdevKeyU, false)
	sendKey(evdevKeyLeftShift, false)
	sendKey(evdevKeyLeftCtrl, false)
	for _, ch := range fmt.Sprintf("%x", r) {
		if combo, ok := c.symMap[uint32(ch)]; ok {
			sendKey(combo.code, true)
			sendKey(combo.code, false)
		}
	}
	sendKey(evdevKeyEnter, true)
	sendKey(evdevKeyEnter, false)
}

func (c *eisClient) Close() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	c.mu.Unlock()

	_, _ = syscall.Write(c.wakeW, []byte{1})
	<-c.done

	c.mu.Lock()
	for dev, d := range c.devices {
		if d.resumed {
			eiDeviceStopEmul(dev)
		}
		eiDeviceUnref(dev)
		delete(c.devices, dev)
	}
	if c.ctx != 0 {
		eiUnref(c.ctx)
		c.ctx = 0
	}
	c.mu.Unlock()

	syscall.Close(c.epFD)
	syscall.Close(c.wakeR)
	syscall.Close(c.wakeW)
}

func cString(p *byte) string {
	if p == nil {
		return ""
	}
	var n int
	for *(*byte)(unsafe.Add(unsafe.Pointer(p), n)) != 0 {
		n++
	}
	return string(unsafe.Slice(p, n))
}

func parseEIXKBKeymap(fd, size int) map[uint32]eisKeyCombo {
	if fd < 0 || size <= 0 || size > 4<<20 || loadXKB() != nil {
		return nil
	}
	buf := make([]byte, size)
	n, err := syscall.Pread(fd, buf, 0)
	if err != nil || n <= 0 {
		return nil
	}
	buf = buf[:n]
	if i := len(buf) - 1; i >= 0 && buf[i] == 0 {
		buf = buf[:i]
	}
	ctx := xkbCtxNew(0)
	if ctx == 0 {
		return nil
	}
	defer xkbCtxUnref(ctx)
	km := xkbMapFromStr(ctx, string(buf), 1, 0)
	if km == 0 {
		return nil
	}
	defer xkbMapUnref(km)

	out := map[uint32]eisKeyCombo{}
	minKC, maxKC := xkbMapMinKC(km), xkbMapMaxKC(km)
	// Pass 0 (unshifted) before pass 1 (Shift) so unshifted keys win.
	for _, level := range []uint32{0, 1} {
		for kc := minKC; kc <= maxKC; kc++ {
			if kc < 8 {
				continue
			}
			if xkbMapNumLvls(km, kc, 0) <= level {
				continue
			}
			var syms *uint32
			nsyms := xkbMapKeySyms(km, kc, 0, level, &syms)
			if nsyms != 1 || syms == nil {
				continue
			}
			sym := *syms
			if sym == 0 {
				continue
			}
			if _, exists := out[sym]; !exists {
				out[sym] = eisKeyCombo{code: kc - 8, shift: level == 1}
			}
		}
	}
	return out
}

// defaultKeysymMap maps common US-layout ASCII and control keysyms to evdev
// keycodes as a fallback when no XKB keymap is available.
func defaultKeysymMap() map[uint32]eisKeyCombo {
	m := map[uint32]eisKeyCombo{
		0xff0d: {code: 28}, // Return
		0xff09: {code: 15}, // Tab
		0xff08: {code: 14}, // BackSpace
		' ':    {code: 57},
	}
	type pair struct {
		code   uint32
		lo, hi rune
	}
	for _, p := range []pair{
		{2, '1', '!'}, {3, '2', '@'}, {4, '3', '#'}, {5, '4', '$'}, {6, '5', '%'},
		{7, '6', '^'}, {8, '7', '&'}, {9, '8', '*'}, {10, '9', '('}, {11, '0', ')'},
		{12, '-', '_'}, {13, '=', '+'}, {16, 'q', 'Q'}, {17, 'w', 'W'}, {18, 'e', 'E'},
		{19, 'r', 'R'}, {20, 't', 'T'}, {21, 'y', 'Y'}, {22, 'u', 'U'}, {23, 'i', 'I'},
		{24, 'o', 'O'}, {25, 'p', 'P'}, {26, '[', '{'}, {27, ']', '}'}, {30, 'a', 'A'},
		{31, 's', 'S'}, {32, 'd', 'D'}, {33, 'f', 'F'}, {34, 'g', 'G'}, {35, 'h', 'H'},
		{36, 'j', 'J'}, {37, 'k', 'K'}, {38, 'l', 'L'}, {39, ';', ':'}, {40, '\'', '"'},
		{41, '`', '~'}, {43, '\\', '|'}, {44, 'z', 'Z'}, {45, 'x', 'X'}, {46, 'c', 'C'},
		{47, 'v', 'V'}, {48, 'b', 'B'}, {49, 'n', 'N'}, {50, 'm', 'M'}, {51, ',', '<'},
		{52, '.', '>'}, {53, '/', '?'},
	} {
		m[uint32(p.lo)] = eisKeyCombo{code: p.code}
		m[uint32(p.hi)] = eisKeyCombo{code: p.code, shift: true}
	}
	return m
}
