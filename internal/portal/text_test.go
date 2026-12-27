//go:build unix

package portal

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/ibus"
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
