//go:build unix

package portal

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/capture"
	"github.com/nsgo-dev/nsgo-remote/internal/ibus"
	"github.com/nsgo-dev/nsgo-remote/internal/pipewire"
)

// fakeTypist commits what it is given, once marked, unless it has err.
type fakeTypist struct {
	eis     *fakeEIS
	prefers bool
	err     error
}

func (f *fakeTypist) Type(text string, mark func()) (string, error) {
	if f.err != nil {
		return text, f.err
	}
	mark()
	f.eis.add("commit " + text)
	return "", nil
}
func (f *fakeTypist) Prefers() bool { return f.prefers }
func (f *fakeTypist) Release()      { f.eis.add("release") }

func TestText(t *testing.T) {
	defer func(v time.Duration) { keyGap = v }(keyGap)
	keyGap = 30 * time.Millisecond
	sym := func(syms ...int32) (s []string) {
		for _, k := range syms {
			s = append(s, "sym "+itoa(int(k))+",true", "sym "+itoa(int(k))+",false")
		}
		return s
	}
	commit := func(s string) []string { return []string{"key 240,true", "key 240,false", "commit " + s} }
	for _, c := range []struct {
		name    string
		typist  fakeTypist
		text    string
		want    []string
		missing string
	}{
		{"keys", fakeTypist{}, "ab\n\tc\b\x01", sym('a', 'b', 0xff0d, 0xff09, 'c', 0xff08), ""},
		{"beyond the layout", fakeTypist{}, "a你好b", commit("a你好b"), ""},
		{"lines", fakeTypist{}, "你\r\nok\n好", slices.Concat(commit("你"), sym(0xff0d, 0xff0d, 'o', 'k', 0xff0d), commit("好")), ""},
		{"input method", fakeTypist{prefers: true}, "ab", commit("ab"), ""},
		// Without IBus the characters without a key are gone, nothing else is
		// typed in their place, and no Return runs what is left.
		{"no field", fakeTypist{err: ibus.ErrNoField}, "x\na你\n好b😀", sym('x', 0xff0d, 'a', 'b'), "left out 4 characters"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := newFakePortal(t)
			p.mappingID = "mon-1"
			d := p.desktop(filepath.Join(t.TempDir(), "token"))
			eis := &fakeEIS{}
			c.typist.eis = eis
			d.typist = &c.typist
			d.canEIS = func() bool { return true }
			d.openEIS = func(_ context.Context, fd int, _ string) (eisInput, error) {
				os.NewFile(uintptr(fd), "eis").Close()
				return eis, nil
			}
			if err := d.Text("before a session"); err != nil || len(eis.calls) != 0 {
				t.Errorf("without a session: %v, %v", err, eis.calls)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if _, err := d.acquire(ctx); err != nil {
				t.Fatal(err)
			}
			err := d.Text(c.text)
			if !slices.Equal(eis.calls, c.want) {
				t.Errorf("typed\n got %v\nwant %v", eis.calls, c.want)
			}
			switch {
			case c.missing == "" && err != nil:
				t.Errorf("returned %v", err)
			case c.missing != "" && (!errors.Is(err, c.typist.err) || !strings.Contains(err.Error(), c.missing) || strings.ContainsAny(err.Error(), "你好😀")):
				t.Errorf("returned %v", err)
			}
		})
	}
}

func TestTextWaitsForKeys(t *testing.T) {
	defer func(v time.Duration) { keyGap = v }(keyGap)
	keyGap = 30 * time.Millisecond
	p := newFakePortal(t)
	d := p.desktop(filepath.Join(t.TempDir(), "token"))
	eis := &fakeEIS{}
	d.typist = &fakeTypist{eis: eis}
	d.canEIS = func() bool { return true }
	d.openEIS = func(_ context.Context, fd int, _ string) (eisInput, error) {
		os.NewFile(uintptr(fd), "eis").Close()
		return eis, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := d.acquire(ctx); err != nil {
		t.Fatal(err)
	}
	// Text waits behind a key, and behind a text.
	d.KeyboardKeycode(28, true)
	for _, what := range []string{"key", "text"} {
		last := time.Now()
		d.Text("你")
		if took := time.Since(last); took < keyGap-5*time.Millisecond {
			t.Errorf("text went %v after a %s", took, what)
		}
	}
	// A key takes the engine away first, as it is for the user's.
	if want := []string{"release", "key 28,true"}; !slices.Equal(eis.calls[:2], want) {
		t.Errorf("a key went as %v", eis.calls[:2])
	}
}

// A user who shares the screen alone lets no input in: whoever watches hears
// it, no input device is asked for, and typing leaves their input method alone.
func TestViewOnly(t *testing.T) {
	p := newFakePortal(t)
	d := p.desktop(filepath.Join(t.TempDir(), "token"))
	eis := &fakeEIS{}
	d.typist = &fakeTypist{eis: eis, prefers: true}
	d.canEIS = func() bool { return true }
	d.openEIS = func(_ context.Context, fd int, _ string) (eisInput, error) {
		os.NewFile(uintptr(fd), "eis").Close()
		return eis, nil
	}
	heard := make(chan bool, 4)
	d.WatchInput(func(allowed bool) { heard <- allowed })
	for _, devices := range []uint32{0, devicesKeyboard | devicesPointer} {
		p.mu.Lock()
		p.devices = &devices
		p.mu.Unlock()
		ctx, cancel := context.WithCancel(context.Background())
		if _, err := d.acquire(ctx); err != nil {
			t.Fatal(err)
		}
		// A display must not change its mode before the stream runs.
		if len(heard) > 0 {
			t.Error("told whether input is let in before a picture came")
		}
		(<-p.opened).h.Frame(pipewire.Format{Format: pipewire.FormatBGRx, Width: 4, Height: 2}, make([]byte, 4*2*4), 16)
		f, err := (&capturer{d: d}).Next(ctx)
		if err != nil {
			t.Fatal(err)
		}
		f.(*capture.Frame).Done()
		if got, want := <-heard, devices != 0; got != want {
			t.Errorf("sharing devices %d, input allowed = %v", devices, got)
		}
		if n := len(p.called("ConnectToEIS")); (n > 0) != (devices != 0) {
			t.Errorf("sharing devices %d connected to EIS %d times", devices, n)
		}
		if err := d.Text("你"); err != nil || (len(eis.calls) > 0) != (devices != 0) {
			t.Errorf("sharing devices %d, a text went as %v, %v", devices, eis.calls, err)
		}
		cancel()
		if err := (&capturer{d: d}).Settle(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

// slowTypist takes a while to type and to give the input method back, and
// notes what it last did.
type slowTypist struct {
	began chan struct{}
	hold  chan struct{}
	last  atomic.Value
}

func (s *slowTypist) Type(text string, mark func()) (string, error) {
	s.began <- struct{}{}
	time.Sleep(20 * time.Millisecond)
	s.last.Store("typed")
	return "", nil
}
func (s *slowTypist) Prefers() bool { return true }
func (s *slowTypist) Release() {
	<-s.hold
	time.Sleep(20 * time.Millisecond)
	s.last.Store("released")
}

// Settling waits until a session that ended as it typed has given the user's
// input method back for good, but no longer than it is told to.
func TestSettle(t *testing.T) {
	p := newFakePortal(t)
	d := p.desktop(filepath.Join(t.TempDir(), "token"))
	typist := &slowTypist{began: make(chan struct{}, 8), hold: make(chan struct{})}
	d.typist = typist
	c := &capturer{d: d}
	if err := c.Settle(t.Context()); err != nil {
		t.Fatalf("without a session: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	if _, err := d.acquire(ctx); err != nil {
		t.Fatal(err)
	}
	typed := make(chan struct{})
	go func() { d.Text("a\nb\nc\nd"); close(typed) }()
	<-typist.began
	cancel()
	short, stop := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer stop()
	if err := c.Settle(short); err == nil {
		t.Error("settled while the desktop hangs")
	}
	close(typist.hold)
	if err := c.Settle(t.Context()); err != nil {
		t.Fatal(err)
	}
	<-typed
	if got := typist.last.Load(); got != "released" {
		t.Errorf("the typist last %v, want it to have released", got)
	}
}
