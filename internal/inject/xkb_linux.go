package inject

import (
	"errors"
	"fmt"
	"sync"

	"github.com/ebitengine/purego"
)

// libxkbcommon's functions, which keep a keyboard's modifiers and locks as
// its keymap's actions change them. A virtual keyboard's client sends its
// modifiers itself, so the injector keeps them as a compositor keeps a real
// keyboard's.
var (
	xkbContextNew         func(flags int32) uintptr
	xkbKeymapNewFromStr   func(ctx uintptr, s string, format, flags int32) uintptr
	xkbStateNew           func(keymap uintptr) uintptr
	xkbStateUpdateKey     func(state uintptr, key uint32, direction int32) int32
	xkbStateSerializeMods func(state uintptr, components int32) uint32
	xkbStateSerializeLay  func(state uintptr, components int32) uint32

	xkbOnce sync.Once
	xkbErr  error
)

const (
	xkbKeymapFormatText  = 1
	xkbKeyUp, xkbKeyDown = 0, 1
	xkbModsDepressed     = 1 << 0
	xkbModsLatched       = 1 << 1
	xkbModsLocked        = 1 << 2
	xkbLayoutEffective   = 1 << 7
)

func loadXKB() error {
	xkbOnce.Do(func() {
		lib, err := purego.Dlopen("libxkbcommon.so.0", purego.RTLD_NOW|purego.RTLD_GLOBAL)
		if err != nil {
			xkbErr = fmt.Errorf("inject: loading libxkbcommon: %w", err)
			return
		}
		for name, fn := range map[string]any{
			"xkb_context_new":            &xkbContextNew,
			"xkb_keymap_new_from_string": &xkbKeymapNewFromStr,
			"xkb_state_new":              &xkbStateNew,
			"xkb_state_update_key":       &xkbStateUpdateKey,
			"xkb_state_serialize_mods":   &xkbStateSerializeMods,
			"xkb_state_serialize_layout": &xkbStateSerializeLay,
		} {
			sym, err := purego.Dlsym(lib, name)
			if err != nil {
				xkbErr = fmt.Errorf("inject: libxkbcommon lacks %s: %w", name, err)
				return
			}
			purego.RegisterFunc(fn, sym)
		}
	})
	return xkbErr
}

// xkbState is a keyboard's state on a keymap. The injector keeps one for
// its life, so neither is freed.
type xkbState struct{ state uintptr }

func newXKBState(keymap []byte) (*xkbState, error) {
	if err := loadXKB(); err != nil {
		return nil, err
	}
	ctx := xkbContextNew(0)
	if ctx == 0 {
		return nil, errors.New("inject: xkb_context_new failed")
	}
	km := xkbKeymapNewFromStr(ctx, string(keymap), xkbKeymapFormatText, 0)
	if km == 0 {
		return nil, errors.New("inject: libxkbcommon cannot compile the seat's keymap")
	}
	return &xkbState{state: xkbStateNew(km)}, nil
}

// key records evdev key code pressed or released, and reports whether the
// modifiers, locks or layout changed.
func (s *xkbState) key(code uint32, down bool) bool {
	dir := int32(xkbKeyUp)
	if down {
		dir = xkbKeyDown
	}
	return xkbStateUpdateKey(s.state, code+8, dir) != 0
}

// mods returns the state as zwp_virtual_keyboard_v1.modifiers takes it.
func (s *xkbState) mods() (depressed, latched, locked, group uint32) {
	return xkbStateSerializeMods(s.state, xkbModsDepressed),
		xkbStateSerializeMods(s.state, xkbModsLatched),
		xkbStateSerializeMods(s.state, xkbModsLocked),
		xkbStateSerializeLay(s.state, xkbLayoutEffective)
}
