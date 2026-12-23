package transfer

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/wire"
)

// end is one end of a session that only transfers.
type end struct {
	conn *wire.Conn
	m    *Manager
	clip *ClipboardSync
	done chan struct{}

	mu       sync.Mutex
	applied  []Content
	skips    []string
	progress []Progress
	adjusted []string
}

func (e *end) applies() []Content {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.applied)
}

// pair connects two ends, a with transfer IDs from 1 and b from 2. Each
// receives files under its own folder of t.TempDir.
func pair(t *testing.T, dropA, dropB bool) (a, b *end) {
	t.Helper()
	return pairWays(t, dropA, dropB, ClipboardOptions{})
}

// pairWays is pair with b keeping its clipboard the ways ways' NoSend and
// NoReceive say.
func pairWays(t *testing.T, dropA, dropB bool, ways ClipboardOptions) (a, b *end) {
	t.Helper()
	ca, cb := net.Pipe()
	opened := make(chan *wire.Conn, 1)
	go func() {
		c, _, err := wire.Open(cb, wire.Hello{}, wire.DefaultHeartbeats)
		if err != nil {
			t.Error(err)
		}
		opened <- c
	}()
	connA, _, err := wire.Open(ca, wire.Hello{}, wire.DefaultHeartbeats)
	if err != nil {
		t.Fatal(err)
	}
	connB := <-opened
	mk := func(conn *wire.Conn, first uint32, drop bool, ways ClipboardOptions) *end {
		e := &end{conn: conn, done: make(chan struct{})}
		root := t.TempDir()
		opts := Options{
			TempDir: func() (string, error) { return filepath.Join(root, "temp"), nil },
			Adjust: func(path string, dir bool) error {
				e.mu.Lock()
				e.adjusted = append(e.adjusted, path)
				e.mu.Unlock()
				return nil
			},
			OnProgress: func(p Progress) {
				e.mu.Lock()
				e.progress = append(e.progress, p)
				e.mu.Unlock()
			},
		}
		if drop {
			opts.DropDir = func() (string, error) { return filepath.Join(root, "drop"), nil }
		}
		e.m = New(conn, opts, first)
		e.clip = NewClipboardSync(e.m, ClipboardOptions{
			NoSend: ways.NoSend, NoReceive: ways.NoReceive,
			Apply: func(c Content) {
				e.mu.Lock()
				e.applied = append(e.applied, c)
				e.mu.Unlock()
			},
			OnSkip: func(size int64, remote bool) {
				e.mu.Lock()
				e.skips = append(e.skips, map[bool]string{true: "remote", false: "local"}[remote])
				e.mu.Unlock()
			},
		})
		go func() {
			defer close(e.done)
			for {
				msg, err := conn.Receive()
				if err != nil {
					return
				}
				if !e.m.Handle(msg) && !e.clip.Handle(msg) {
					t.Errorf("unhandled %T", msg)
				}
			}
		}()
		return e
	}
	a, b = mk(connA, 1, dropA, ClipboardOptions{}), mk(connB, 2, dropB, ways)
	t.Cleanup(func() {
		for _, e := range []*end{a, b} {
			e.conn.Close("test")
			<-e.done
			e.clip.Close()
			e.m.Close()
		}
	})
	return a, b
}

func write(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// tree lists the files below root by slash path with their contents.
func tree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || path == root {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		if d.IsDir() {
			out[filepath.ToSlash(rel)+"/"] = ""
			return nil
		}
		b, _ := os.ReadFile(path)
		out[filepath.ToSlash(rel)] = string(b)
		return nil
	})
	return out
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestDropKeepsExistingFiles(t *testing.T) {
	a, b := pair(t, false, true)
	src := t.TempDir()
	big := bytes.Repeat([]byte("0123456789"), 10000) // several chunks
	write(t, filepath.Join(src, "a.txt"), []byte("new a"))
	write(t, filepath.Join(src, "folder", "big.bin"), big)
	write(t, filepath.Join(src, "folder", "sub", "c.txt"), []byte("c"))
	os.MkdirAll(filepath.Join(src, "folder", "empty"), 0o755)
	drop := filepath.Join(filepath.Dir(b.m.opts.TempDirMust(t)), "drop")
	write(t, filepath.Join(drop, "a.txt"), []byte("old a"))
	os.MkdirAll(filepath.Join(drop, "folder"), 0o755)

	err := a.m.SendNow(context.Background(), wire.FileDrop, []string{filepath.Join(src, "a.txt"), filepath.Join(src, "folder")})
	if err != nil {
		t.Fatal(err)
	}
	got := tree(t, drop)
	want := map[string]string{
		"a.txt":                "old a",
		"a (2).txt":            "new a",
		"folder/":              "",
		"folder (2)/":          "",
		"folder (2)/big.bin":   string(big),
		"folder (2)/sub/":      "",
		"folder (2)/sub/c.txt": "c",
		"folder (2)/empty/":    "",
	}
	if len(got) != len(want) {
		t.Errorf("drop folder holds %d entries, want %d: %v", len(got), len(want), keys(got))
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: %d bytes, want %d", k, len(got[k]), len(v))
		}
	}
	b.mu.Lock()
	adjusted := len(b.adjusted)
	b.mu.Unlock()
	if adjusted != 6 {
		t.Errorf("adjusted %d entries, want 6", adjusted)
	}
	waitFor(t, "progress", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		n := len(a.progress)
		return n > 0 && a.progress[n-1].Done
	})
	a.mu.Lock()
	last := a.progress[len(a.progress)-1]
	a.mu.Unlock()
	if last.Err != nil || last.Bytes != int64(len(big)+6) || last.Total != last.Bytes || last.Incoming {
		t.Errorf("last progress %+v", last)
	}
}

func keys(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// TempDirMust returns the folder the options keep clipboard files under.
func (o Options) TempDirMust(t *testing.T) string {
	d, err := o.TempDir()
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestDropRefused(t *testing.T) {
	a, _ := pair(t, false, false)
	src := t.TempDir()
	write(t, filepath.Join(src, "a.txt"), []byte("a"))
	err := a.m.SendNow(context.Background(), wire.FileDrop, []string{filepath.Join(src, "a.txt")})
	if err == nil || !strings.Contains(err.Error(), "no dropped files") {
		t.Errorf("a drop on an end without a drop folder: %v", err)
	}
}

func sparse(t *testing.T, path string, size int64) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
}

func TestCancelRemovesPartialFiles(t *testing.T) {
	for _, how := range []string{"sender", "receiver", "disconnect"} {
		t.Run(how, func(t *testing.T) {
			a, b := pair(t, false, true)
			src := t.TempDir()
			sparse(t, filepath.Join(src, "huge.bin"), 1<<30)
			drop := filepath.Join(filepath.Dir(b.m.opts.TempDirMust(t)), "drop")
			done := make(chan error, 1)
			id := a.m.Send(context.Background(), wire.FileDrop, []string{filepath.Join(src, "huge.bin")}, func(err error) { done <- err })
			waitFor(t, "data to arrive", func() bool {
				b.mu.Lock()
				defer b.mu.Unlock()
				return len(b.progress) > 0 && b.progress[len(b.progress)-1].Bytes > 0
			})
			switch how {
			case "sender":
				a.m.Cancel(id)
			case "receiver":
				b.m.Cancel(id)
			case "disconnect":
				b.conn.Close("gone")
				<-b.done
				b.m.Close()
			}
			select {
			case err := <-done:
				if err == nil {
					t.Error("a canceled transfer succeeded")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the sender never stopped")
			}
			waitFor(t, "the partial file to go", func() bool { return len(tree(t, drop)) == 0 })
		})
	}
}

func TestClipboardTextAndEcho(t *testing.T) {
	a, b := pair(t, false, false)
	a.clip.Changed(Content{Text: "hello", PNG: []byte{1, 2}}, false)
	waitFor(t, "b to apply", func() bool { return len(b.applies()) == 1 })
	if got := b.applies()[0]; got.Text != "hello" || !bytes.Equal(got.PNG, []byte{1, 2}) {
		t.Errorf("b applied %+v", got)
	}
	// b's clipboard now changes to what it applied: nothing goes back.
	b.clip.Changed(Content{Text: "hello", PNG: []byte{1, 2}}, false)
	// The same copy again on a sends nothing either.
	a.clip.Changed(Content{Text: "hello", PNG: []byte{1, 2}}, false)
	b.clip.Changed(Content{Text: "world"}, false)
	waitFor(t, "a to apply", func() bool { return len(a.applies()) == 1 })
	time.Sleep(50 * time.Millisecond)
	if n := len(b.applies()); n != 1 {
		t.Errorf("b applied %d times", n)
	}
	if got := a.applies(); len(got) != 1 || got[0].Text != "world" {
		t.Errorf("a applied %+v", got)
	}
	// Copying hello again on a after b's world sends it again.
	a.clip.Changed(Content{Text: "hello", PNG: []byte{1, 2}}, false)
	waitFor(t, "b to apply again", func() bool { return len(b.applies()) == 2 })
}

func TestClipboardFiles(t *testing.T) {
	a, b := pair(t, false, false)
	src := t.TempDir()
	write(t, filepath.Join(src, "dir", "x.txt"), []byte("x"))
	write(t, filepath.Join(src, "y.txt"), []byte("y"))
	a.clip.Changed(Content{Text: "dir\ny.txt", Files: []string{filepath.Join(src, "dir"), filepath.Join(src, "y.txt")}}, false)
	waitFor(t, "b to apply", func() bool { return len(b.applies()) == 1 })
	files := b.applies()[0].Files
	if len(files) != 2 || filepath.Base(files[0]) != "dir" || filepath.Base(files[1]) != "y.txt" {
		t.Fatalf("b applied files %v", files)
	}
	if x, _ := os.ReadFile(filepath.Join(files[0], "x.txt")); string(x) != "x" {
		t.Errorf("x.txt holds %q", x)
	}
	// The files b put on its clipboard do not come back.
	b.clip.Changed(Content{Files: files}, false)
	// A newer copy replaces the old files.
	write(t, filepath.Join(src, "z.txt"), []byte("z"))
	a.clip.Changed(Content{Files: []string{filepath.Join(src, "z.txt")}}, false)
	waitFor(t, "b to apply again", func() bool { return len(b.applies()) == 2 })
	if _, err := os.Stat(files[1]); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the replaced clipboard files stayed: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	if n := len(a.applies()); n != 0 {
		t.Errorf("a applied %d times", n)
	}
	// Initial content goes without its files.
	a.clip.Changed(Content{Files: []string{filepath.Join(src, "y.txt")}}, true)
	time.Sleep(50 * time.Millisecond)
	if n := len(b.applies()); n != 2 {
		t.Errorf("initial files went: b applied %d times", n)
	}
}

func TestClipboardCap(t *testing.T) {
	a, b := pair(t, false, false)
	src := t.TempDir()
	sparse(t, filepath.Join(src, "huge.bin"), MaxClipboard+1)
	a.clip.Changed(Content{Text: "huge.bin", Files: []string{filepath.Join(src, "huge.bin")}}, false)
	waitFor(t, "b to apply", func() bool { return len(b.applies()) == 1 })
	if got := b.applies()[0]; got.Text != "huge.bin" || len(got.Files) != 0 {
		t.Errorf("b applied %+v", got)
	}
	a.mu.Lock()
	b.mu.Lock()
	askips, bskips := a.skips, b.skips
	b.mu.Unlock()
	a.mu.Unlock()
	if !slices.Equal(askips, []string{"local"}) || !slices.Equal(bskips, []string{"remote"}) {
		t.Errorf("skips: a %v, b %v", askips, bskips)
	}
	// A receiver refuses a clipboard transfer announced over the cap.
	if err := a.m.SendNow(context.Background(), wire.FileClipboard, []string{filepath.Join(src, "huge.bin")}); !errors.Is(err, ErrTooLarge) {
		t.Errorf("an oversized clipboard transfer: %v", err)
	}
}

// TestClipboardOneWay keeps b's clipboard to itself or the other's from it,
// even when a, as a peer that predates one-way clipboards, sends anyway.
func TestClipboardOneWay(t *testing.T) {
	src := t.TempDir()
	write(t, filepath.Join(src, "f.txt"), []byte("f"))

	a, b := pairWays(t, false, false, ClipboardOptions{NoReceive: true})
	a.clip.Changed(Content{Text: "text", PNG: []byte{1}}, false)
	a.clip.Changed(Content{Files: []string{filepath.Join(src, "f.txt")}}, false)
	waitFor(t, "the files to be refused", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		for _, p := range a.progress {
			if p.Done && p.Kind == wire.FileClipboard {
				return p.Err != nil
			}
		}
		return false
	})
	b.clip.Changed(Content{Text: "from b", PNG: []byte{2}}, false)
	waitFor(t, "a to apply", func() bool { return len(a.applies()) == 1 })
	if n := len(b.applies()); n != 0 {
		t.Errorf("b took the other's clipboard %d times", n)
	}
	if got := a.applies()[0]; got.Text != "from b" || !bytes.Equal(got.PNG, []byte{2}) {
		t.Errorf("a applied %+v", got)
	}

	a, b = pairWays(t, false, false, ClipboardOptions{NoSend: true})
	b.clip.Changed(Content{Text: "kept", PNG: []byte{3}}, false)
	a.clip.Changed(Content{Text: "sent", PNG: []byte{4}}, false)
	waitFor(t, "b to apply", func() bool { return len(b.applies()) == 1 })
	time.Sleep(50 * time.Millisecond)
	if n := len(a.applies()); n != 0 {
		t.Errorf("b sent its clipboard %d times", n)
	}
}
