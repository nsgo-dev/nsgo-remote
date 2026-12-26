package client

import (
	"context"
	"image"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/server"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
)

// hostClipboard is a server's clipboard in memory.
type hostClipboard struct {
	mu     sync.Mutex
	count  int64
	c      server.ClipboardContent
	writes []server.ClipboardContent
	reads  int
}

func (h *hostClipboard) ChangeCount() (int64, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.count, true
}

func (h *hostClipboard) Read() (server.ClipboardContent, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.reads++
	return h.c, nil
}

func (h *hostClipboard) Write(c server.ClipboardContent) error {
	h.set(c)
	h.mu.Lock()
	h.writes = append(h.writes, c)
	h.mu.Unlock()
	return nil
}

func (h *hostClipboard) set(c server.ClipboardContent) {
	h.mu.Lock()
	h.c = c
	h.count++
	h.mu.Unlock()
}

func (h *hostClipboard) written() []server.ClipboardContent {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.writes)
}

type idleCapturer struct{}

func (idleCapturer) Next(ctx context.Context) (server.Frame, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

type h264Encoders struct{}

func (h264Encoders) Codecs() []string { return []string{"h264"} }
func (h264Encoders) New(string, int, int) (server.Encoder, error) {
	panic("no frames are captured")
}

type nopInjector struct{}

func (nopInjector) Key(uint16, bool)                 {}
func (nopInjector) Text(string)                      {}
func (nopInjector) Pointer(int, int, server.Buttons) {}
func (nopInjector) Wheel(int, int)                   {}

type nopDisplay struct{}

func (nopDisplay) Follow(int, int, float64) error { return nil }
func (nopDisplay) Restore() error                 { return nil }

type h264Decoders struct{}

func (h264Decoders) Codecs() []string                      { return []string{"h264"} }
func (h264Decoders) New(string, int, int) (Decoder, error) { return nopDecoder{}, nil }

type nopDecoder struct{}

func (nopDecoder) Decode([]byte) (image.Image, error) { return nil, nil }
func (nopDecoder) Close() error                       { return nil }

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestClipboardAndDropWithServer(t *testing.T) {
	clip := &hostClipboard{}
	clip.set(server.ClipboardContent{Text: "from host"})
	drop := t.TempDir()
	var mu sync.Mutex
	var adjusted []string
	var transfers []Transfer
	srv := server.New(server.Config{
		Capturer: idleCapturer{}, Encoders: h264Encoders{}, Injector: nopInjector{}, Display: nopDisplay{},
		Clipboard: clip,
		Files: &server.Files{
			DropDir: func() (string, error) { return drop, nil },
			TempDir: func() (string, error) { return t.TempDir(), nil },
			Adjust: func(path string, dir bool) error {
				mu.Lock()
				adjusted = append(adjusted, filepath.Base(path))
				mu.Unlock()
				return nil
			},
		},
	})
	a, b := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ctx, b) }()
	s, err := Connect(a, Config{
		Decoders: h264Decoders{}, Width: 100, Height: 100, Scale: 1,
		OnTransfer: func(tr Transfer) {
			mu.Lock()
			transfers = append(transfers, tr)
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if !s.CanSendFiles() || !s.SyncsClipboard() {
		t.Fatal("the session took neither files nor the clipboard")
	}

	// The host's clipboard as the session starts comes over.
	var got clipboardContent
	eventually(t, "the host's clipboard", func() bool {
		c, ok := s.inbox.take()
		got = c
		return ok
	})
	if got.Text != "from host" {
		t.Errorf("client got %+v", got)
	}

	// What the client copies goes to the host and does not come back.
	s.clipboardChanged(clipboardContent{Text: "from client"}, false)
	eventually(t, "the host to write", func() bool { return len(clip.written()) == 1 })
	time.Sleep(600 * time.Millisecond) // past the host's polls
	if c, ok := s.inbox.take(); ok {
		t.Errorf("the host echoed %+v", c)
	}

	// Files copied on the host arrive in the client's folder.
	src := t.TempDir()
	os.WriteFile(filepath.Join(src, "copied.txt"), []byte("copied"), 0o644)
	clip.set(server.ClipboardContent{Files: []string{filepath.Join(src, "copied.txt")}})
	eventually(t, "the host's files", func() bool {
		c, ok := s.inbox.take()
		got = c
		return ok
	})
	if len(got.Files) != 1 {
		t.Fatalf("client got %+v", got)
	}
	if b, _ := os.ReadFile(got.Files[0]); string(b) != "copied" {
		t.Errorf("the copied file holds %q", b)
	}

	// Dropped files go to the drop folder.
	os.WriteFile(filepath.Join(src, "dropped.txt"), []byte("dropped"), 0o644)
	id, err := s.SendFiles([]string{filepath.Join(src, "dropped.txt")})
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the drop to end", func() bool {
		mu.Lock()
		defer mu.Unlock()
		for _, tr := range transfers {
			if tr.ID == id && tr.Done {
				return true
			}
		}
		return false
	})
	if b, _ := os.ReadFile(filepath.Join(drop, "dropped.txt")); string(b) != "dropped" {
		t.Errorf("the dropped file holds %q", b)
	}
	mu.Lock()
	if !slices.Contains(adjusted, "dropped.txt") {
		t.Errorf("adjusted %v", adjusted)
	}
	for _, tr := range transfers {
		if tr.ID == id && tr.Done && (tr.Err != nil || tr.Clipboard || tr.Incoming) {
			t.Errorf("the drop ended as %+v", tr)
		}
	}
	mu.Unlock()

	// The session's clipboard files go with it.
	s.Close()
	if _, err := os.Stat(got.Files[0]); !os.IsNotExist(err) {
		t.Errorf("the client's clipboard files outlived the session: %v", err)
	}
}

func TestOldServerTakesNoFiles(t *testing.T) {
	srv := server.New(server.Config{Capturer: idleCapturer{}, Encoders: h264Encoders{}, Injector: nopInjector{}, Display: nopDisplay{}})
	a, b := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.Serve(ctx, b)
	s, err := Connect(a, Config{Decoders: h264Decoders{}, Width: 100, Height: 100, Scale: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if s.CanSendFiles() || s.SyncsClipboard() {
		t.Error("a server without a clipboard or drop folder took them")
	}
	if _, err := s.SendFiles([]string{"/x"}); err != ErrNoFileDrop {
		t.Errorf("SendFiles: %v", err)
	}
	if fileDrop(s) != nil {
		t.Error("the view takes drops for a server that takes none")
	}
}

func TestFileURLPath(t *testing.T) {
	raw, want := "file:///Users/me/My%20Folder/", "/Users/me/My Folder"
	if runtime.GOOS == "windows" {
		raw, want = "file:///C:/Users/me/My%20Folder/", `C:\Users\me\My Folder`
	}
	p, err := fileURLPath(raw)
	if err != nil || p != want {
		t.Errorf("fileURLPath = %q, %v", p, err)
	}
	if _, err := fileURLPath("https://example.com/a"); err == nil {
		t.Error("an https URL passed")
	}
}

// TestClipboardModes copies text and an image on each end in every mode,
// and checks each reaches the other only the way the mode lets it.
func TestClipboardModes(t *testing.T) {
	for _, c := range []struct {
		name         string
		cfg          Config
		toServer     bool
		toClient     bool
		syncs, sends bool
	}{
		{"Both", Config{}, true, true, true, true},
		{"Off", Config{Clipboard: ClipboardOff}, false, false, false, false},
		{"NoClipboard", Config{NoClipboard: true, Clipboard: ClipboardClientToServer}, false, false, false, false},
		{"ClientToServer", Config{Clipboard: ClipboardClientToServer}, true, false, true, true},
		{"ServerToClient", Config{Clipboard: ClipboardServerToClient}, false, true, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			clip := &hostClipboard{}
			clip.set(server.ClipboardContent{Text: "from host"})
			srv := server.New(server.Config{
				Capturer: idleCapturer{}, Encoders: h264Encoders{}, Injector: nopInjector{}, Display: nopDisplay{},
				Clipboard: clip,
			})
			a, b := net.Pipe()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			go srv.Serve(ctx, b)
			cfg := c.cfg
			cfg.Decoders, cfg.Width, cfg.Height, cfg.Scale = h264Decoders{}, 100, 100, 1
			s, err := Connect(a, cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if s.SyncsClipboard() != c.syncs || s.SendsClipboard() != c.sends {
				t.Fatalf("syncs %v and sends %v, want %v and %v", s.SyncsClipboard(), s.SendsClipboard(), c.syncs, c.sends)
			}

			// The text the host starts with, then an image copied there.
			var got []clipboardContent
			take := func() bool {
				if c, ok := s.inbox.take(); ok {
					got = append(got, c)
				}
				return len(got) > 0 && len(got[len(got)-1].PNG) > 0
			}
			if c.toClient {
				eventually(t, "the host's text", func() bool { take(); return len(got) > 0 })
			}
			hostImage := server.ClipboardContent{Text: "host image", PNG: []byte{1, 2, 3}}
			clip.set(hostImage)
			if c.toClient {
				eventually(t, "the host's image", take)
				if got[0].Text != "from host" || got[len(got)-1].Text != "host image" || !slices.Equal(got[len(got)-1].PNG, hostImage.PNG) {
					t.Errorf("client got %+v", got)
				}
			} else {
				time.Sleep(700 * time.Millisecond) // past the host's polls
			}
			// Then an image copied on the client.
			s.clipboardChanged(clipboardContent{Text: "client image", PNG: []byte{4, 5}}, false)
			if c.toServer {
				eventually(t, "the client's image", func() bool { return len(clip.written()) > 0 })
				if w := clip.written(); w[0].Text != "client image" || !slices.Equal(w[0].PNG, []byte{4, 5}) {
					t.Errorf("host got %+v", w)
				}
			}
			time.Sleep(700 * time.Millisecond) // past the host's polls
			take()
			if !c.toClient && len(got) > 0 {
				t.Errorf("client got %+v against the mode", got)
			}
			if !c.toServer && len(clip.written()) > 0 {
				t.Errorf("host got %+v against the mode", clip.written())
			}
			// A client taking nothing keeps the server from reading.
			clip.mu.Lock()
			defer clip.mu.Unlock()
			if !c.toClient && clip.reads > 0 {
				t.Errorf("the server read its clipboard %d times", clip.reads)
			}
		})
	}
}

// TestClipboardByHand connects an app that keeps the clipboards apart: it
// hears what is copied at the server, without files, a view leaves its own
// clipboard alone, and only SendClipboard sends anything.
func TestClipboardByHand(t *testing.T) {
	clip := &hostClipboard{}
	srv := server.New(server.Config{
		Capturer: idleCapturer{}, Encoders: h264Encoders{}, Injector: nopInjector{}, Display: nopDisplay{}, Clipboard: clip,
		Files: &server.Files{
			DropDir: func() (string, error) { return t.TempDir(), nil },
			TempDir: func() (string, error) { return t.TempDir(), nil },
		},
	})
	a, b := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.Serve(ctx, b)
	heard := make(chan ClipboardContent, 8)
	s, err := Connect(a, Config{
		Decoders: h264Decoders{}, Width: 100, Height: 100, Scale: 1,
		OnClipboard: func(c ClipboardContent) { heard <- c },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var scope *core.Scope
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		scope = cx
		return View{Session: s, Style: core.Style{Width: core.Pt(100), Height: core.Pt(100)}}
	}, nsgotest.Size(100, 100), nsgotest.Environment(core.Environment{OS: core.OSMacOS, Idiom: core.IdiomDesktop}))
	app.Post(func() { scope.SetClipboard("kept here") })

	file := filepath.Join(t.TempDir(), "copied.txt")
	if err := os.WriteFile(file, []byte("copied"), 0o644); err != nil {
		t.Fatal(err)
	}
	clip.set(server.ClipboardContent{Files: []string{file}})
	time.Sleep(700 * time.Millisecond) // past the host's polls
	clip.set(server.ClipboardContent{Text: "from host", PNG: []byte{1}})
	select {
	case c := <-heard:
		if c.Text != "from host" || !slices.Equal(c.PNG, []byte{1}) {
			t.Fatalf("the app heard %+v", c)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the app never heard what was copied")
	}
	for range 80 {
		app.Advance(16 * time.Millisecond)
	}
	var here string
	app.Post(func() { scope.ReadClipboard(func(text string) { here = text }) })
	app.WaitUntil(2*time.Second, func() bool { return here != "" })
	if here != "kept here" {
		t.Errorf("the view put %q on this end's clipboard", here)
	}
	if w := clip.written(); len(w) > 0 {
		t.Fatalf("the host got %+v before anyone sent it", w)
	}
	if err := s.SendClipboard(ClipboardContent{Text: "by hand"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the host to write", func() bool { w := clip.written(); return len(w) == 1 && w[0].Text == "by hand" })
}
