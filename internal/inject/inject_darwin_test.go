package inject

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oneo-me/nsgo-remote/internal/macos"
	"github.com/oneo-me/nsgo-remote/internal/rfb"
	"github.com/oneo-me/nsgo-remote/server"
)

// TestMacKeys checks that a Mac takes every key of a full PC or Mac
// keyboard, all but Power and F21 to F24, which it has no codes for.
func TestMacKeys(t *testing.T) {
	missing := map[Usage]bool{KeyPower: true, KeyF21: true, KeyF22: true, KeyF23: true, KeyF24: true}
	for u := KeyA; u <= KeyF24; u++ {
		if _, ok := macKeys[u]; !ok && !missing[u] {
			t.Errorf("usage %#x has no Mac key", u)
		}
	}
	for u := KeyLeftCtrl; u <= KeyRightGUI; u++ {
		if _, ok := macKeys[u]; !ok {
			t.Errorf("modifier %#x has no Mac key", u)
		}
	}
	seen := map[uint16]Usage{}
	shared := map[Usage]bool{KeyNonUSHash: true, KeyPrintScreen: true, KeyScrollLock: true, KeyPause: true, KeyLang1: true}
	for u, code := range macKeys {
		if other, ok := seen[code]; ok && !shared[u] && !shared[other] {
			t.Errorf("usages %#x and %#x are both Mac key %#x", u, other, code)
		}
		seen[code] = u
	}
}

func TestClicks(t *testing.T) {
	c := clicks{interval: 500 * time.Millisecond}
	at, now := macos.Point{X: 100, Y: 100}, time.Now()
	press := func(button int, at macos.Point, after time.Duration) int {
		now = now.Add(after)
		n := c.count(button, true, at, now)
		if up := c.count(button, false, at, now); up != n {
			t.Errorf("the release counts %d, its press %d", up, n)
		}
		return n
	}
	for i, step := range []struct {
		button int
		at     macos.Point
		after  time.Duration
		want   int
	}{
		{0, at, 0, 1},
		{0, at, 200 * time.Millisecond, 2},
		{0, macos.Point{X: 102, Y: 101}, 200 * time.Millisecond, 3},
		{0, at, 600 * time.Millisecond, 1},
		{1, at, 100 * time.Millisecond, 1},
		{0, at, 100 * time.Millisecond, 1},
		{0, macos.Point{X: 120, Y: 100}, 100 * time.Millisecond, 1},
	} {
		if n := press(step.button, step.at, step.after); n != step.want {
			t.Errorf("press %d counts %d, want %d", i, n, step.want)
		}
	}
}

func TestMacLoad(t *testing.T) {
	if err := load(); err != nil {
		t.Fatalf("load() failed: %v", err)
	}
}

func TestPointerDelta(t *testing.T) {
	for _, tc := range []struct {
		name    string
		prev    macos.Point
		next    macos.Point
		hasPrev bool
		wantDX  int64
		wantDY  int64
	}{
		{"first", macos.Point{}, macos.Point{X: 100, Y: 200}, false, 0, 0},
		{"move", macos.Point{X: 100, Y: 200}, macos.Point{X: 112, Y: 195}, true, 12, -5},
		{"retina_half_pt", macos.Point{X: 100, Y: 100}, macos.Point{X: 100.5, Y: 99.5}, true, 1, -1},
		{"stationary", macos.Point{X: 50, Y: 60}, macos.Point{X: 50, Y: 60}, true, 0, 0},
	} {
		dx, dy := pointerDelta(tc.prev, tc.next, tc.hasPrev)
		if dx != tc.wantDX || dy != tc.wantDY {
			t.Errorf("%s: pointerDelta = (%d,%d), want (%d,%d)", tc.name, dx, dy, tc.wantDX, tc.wantDY)
		}
	}
}

func TestMacInjectorRoutesToRFBWhileLocked(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	gotKey := make(chan uint32, 4)
	gotPtr := make(chan [3]uint16, 4)
	go func() {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = conn.Write([]byte("RFB 003.889\n"))
		_, _ = io.CopyN(io.Discard, conn, 12)
		_, _ = conn.Write([]byte{1, rfb.SecNone})
		_, _ = io.CopyN(io.Discard, conn, 1)
		_ = binary.Write(conn, binary.BigEndian, uint32(0))
		_, _ = io.CopyN(io.Discard, conn, 1)
		var init bytes.Buffer
		_ = binary.Write(&init, binary.BigEndian, uint16(800))
		_ = binary.Write(&init, binary.BigEndian, uint16(600))
		init.Write(make([]byte, 20))
		_, _ = conn.Write(init.Bytes())
		for {
			var b [1]byte
			if _, err := io.ReadFull(conn, b[:]); err != nil {
				return
			}
			switch b[0] {
			case 0:
				_, _ = io.CopyN(io.Discard, conn, 19)
			case 2:
				var h [3]byte
				_, _ = io.ReadFull(conn, h[:])
				_, _ = io.CopyN(io.Discard, conn, int64(binary.BigEndian.Uint16(h[1:3]))*4)
			case 3:
				_, _ = io.CopyN(io.Discard, conn, 9)
			case 4:
				var k [7]byte
				_, _ = io.ReadFull(conn, k[:])
				if k[0] != 0 {
					gotKey <- binary.BigEndian.Uint32(k[3:7])
				}
			case 5:
				var p [5]byte
				_, _ = io.ReadFull(conn, p[:])
				gotPtr <- [3]uint16{uint16(p[0]), binary.BigEndian.Uint16(p[1:3]), binary.BigEndian.Uint16(p[3:5])}
			}
		}
	}()

	var locked atomic.Bool
	locked.Store(true)
	bridge := rfb.NewBridge(rfb.BridgeConfig{Address: l.Addr().String(), IsLocked: locked.Load})
	defer bridge.Deactivate()
	if _, err := bridge.EnsureConnected(context.Background()); err != nil {
		t.Fatalf("EnsureConnected: %v", err)
	}

	in := &macInjector{bridge: bridge}
	in.Key(KeyA, true)
	in.Pointer(120, 240, server.ButtonLeft)
	in.PointerDelta(5, -10, server.ButtonLeft|server.ButtonRight)

	select {
	case sym := <-gotKey:
		if sym != 'a' {
			t.Errorf("RFB key sym = %#x, want 'a'", sym)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for RFB KeyEvent")
	}
	select {
	case p := <-gotPtr:
		if p != [3]uint16{1, 120, 240} {
			t.Errorf("RFB pointer = %v, want [1 120 240]", p)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for RFB PointerEvent")
	}
	select {
	case p := <-gotPtr:
		if p != [3]uint16{5, 125, 230} {
			t.Errorf("RFB pointer after a delta = %v, want [5 125 230]", p)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for the delta's RFB PointerEvent")
	}
}

func TestMacInjectorDeferredTCCPreflightWhenLocked(t *testing.T) {
	// 1. Unlocked at init: preflight runs eagerly and fails with ErrPermission if denied.
	var eagerChecks atomic.Int32
	unlockedBridge := rfb.NewBridge(rfb.BridgeConfig{IsLocked: func() bool { return false }})
	if _, err := newInjectorWithBridge(unlockedBridge, func() bool {
		eagerChecks.Add(1)
		return false
	}, func() {}); !errors.Is(err, ErrPermission) {
		t.Fatalf("unlocked newInjectorWithBridge err = %v, want ErrPermission", err)
	}
	if eagerChecks.Load() != 1 {
		t.Fatalf("eagerChecks = %d, want 1", eagerChecks.Load())
	}

	// 2. Locked at init: preflight & native source init are deferred.
	var locked atomic.Bool
	locked.Store(true)
	var allowPerm atomic.Bool
	var checks, inits atomic.Int32
	bridge := rfb.NewBridge(rfb.BridgeConfig{IsLocked: locked.Load})

	in, err := newInjectorWithBridge(bridge, func() bool {
		checks.Add(1)
		return allowPerm.Load()
	}, func() {
		inits.Add(1)
	})
	if err != nil {
		t.Fatalf("locked newInjectorWithBridge failed: %v", err)
	}
	if checks.Load() != 0 || inits.Load() != 0 {
		t.Fatalf("expected deferred TCC while locked, got checks=%d inits=%d", checks.Load(), inits.Load())
	}

	// Input while locked (before RFB connects) does not trigger native TCC.
	in.Key(KeyA, true)
	in.Text("hi")
	in.Pointer(10, 20, server.ButtonLeft)
	in.Wheel(0, 120)
	if checks.Load() != 0 || inits.Load() != 0 {
		t.Fatalf("locked input triggered native TCC: checks=%d inits=%d", checks.Load(), inits.Load())
	}

	// 3. Unlock with permission denied -> checks TCC, skips native init.
	locked.Store(false)
	in.Key(KeyA, true)
	if checks.Load() != 1 || inits.Load() != 0 || in.nativeReady {
		t.Fatalf("denied unlock state: checks=%d inits=%d ready=%v", checks.Load(), inits.Load(), in.nativeReady)
	}

	// 4. Grant permission -> lazily initializes native state once.
	allowPerm.Store(true)
	if !in.ensureNative() || !in.ensureNative() {
		t.Fatal("ensureNative failed after granting permission")
	}
	if checks.Load() != 2 || inits.Load() != 1 || !in.nativeReady {
		t.Fatalf("granted unlock state: checks=%d inits=%d ready=%v", checks.Load(), inits.Load(), in.nativeReady)
	}
}
