package client

import (
	"context"
	"errors"
	"image"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/server"
)

// transfers records a session end's transfer progress.
type transfers[T any] struct {
	mu   sync.Mutex
	list []T
}

func (r *transfers[T]) add(t T) {
	r.mu.Lock()
	r.list = append(r.list, t)
	r.mu.Unlock()
}

// find returns the last progress that ok accepts.
func (r *transfers[T]) find(ok func(T) bool) (T, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := len(r.list) - 1; i >= 0; i-- {
		if ok(r.list[i]) {
			return r.list[i], true
		}
	}
	var zero T
	return zero, false
}

// filesPair is a server and a client session with transfers between them.
type filesPair struct {
	srv      *server.Server
	s        *Session
	drop     string // the server's drop folder
	received string // the client's folder of received files
	keys     chan time.Time
	pictures atomic.Int64
	srvT     transfers[server.Transfer]
	cliT     transfers[Transfer]
}

// tickCapturer captures a frame every 4 ms.
type tickCapturer struct{}

type tickFrame struct{ at time.Time }

func (tickFrame) Size() (int, int)  { return 64, 64 }
func (f tickFrame) Time() time.Time { return f.at }

func (tickCapturer) Next(ctx context.Context) (server.Frame, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(4 * time.Millisecond):
		return tickFrame{time.Now()}, nil
	}
}

// unitEncoders turn each frame into a 4 KB keyframe.
type unitEncoders struct{}

func (unitEncoders) Codecs() []string                             { return []string{"h264"} }
func (unitEncoders) New(string, int, int) (server.Encoder, error) { return unitEncoder{}, nil }

type unitEncoder struct{}

func (unitEncoder) Encode(server.Frame, bool) ([]byte, bool, error) {
	return make([]byte, 4<<10), true, nil
}
func (unitEncoder) Close() error { return nil }

// pictureDecoders decode each unit to a picture.
type pictureDecoders struct{}

func (pictureDecoders) Codecs() []string                      { return []string{"h264"} }
func (pictureDecoders) New(string, int, int) (Decoder, error) { return pictureDecoder{}, nil }

type pictureDecoder struct{}

var onePixel = image.NewRGBA(image.Rect(0, 0, 1, 1))

func (pictureDecoder) Decode([]byte) (image.Image, error) { return onePixel, nil }
func (pictureDecoder) Close() error                       { return nil }

// countingPresenter counts the pictures it shows.
type countingPresenter struct{ n *atomic.Int64 }

func (p countingPresenter) Picture(image.Image)         { p.n.Add(1) }
func (countingPresenter) CursorShape(CursorShape)       {}
func (countingPresenter) CursorPosition(int, int, bool) {}

// keyInjector hears when each key arrives.
type keyInjector struct {
	nopInjector
	keys chan time.Time
}

func (k keyInjector) Key(uint16, bool) {
	select {
	case k.keys <- time.Now():
	default:
	}
}

// newFilesPair connects a server streaming pictures to a client that
// receives files, unless noReceive.
func newFilesPair(t *testing.T, noReceive bool) *filesPair {
	t.Helper()
	p := &filesPair{drop: t.TempDir(), received: t.TempDir(), keys: make(chan time.Time, 64)}
	p.srv = server.New(server.Config{
		Capturer: tickCapturer{}, Encoders: unitEncoders{}, Injector: keyInjector{keys: p.keys}, Display: nopDisplay{},
		Files: &server.Files{
			DropDir: func() (string, error) { return p.drop, nil },
			TempDir: func() (string, error) { return t.TempDir(), nil },
		},
		OnTransfer: p.srvT.add,
	})
	a, b := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- p.srv.Serve(ctx, b) }()
	s, err := Connect(a, Config{
		Decoders: pictureDecoders{}, Presenter: countingPresenter{&p.pictures}, Width: 64, Height: 64, Scale: 1,
		NoClipboard: true, NoReceiveFiles: noReceive,
		ReceiveDir: func() (string, error) { return p.received, nil },
		OnTransfer: p.cliT.add,
	})
	if err != nil {
		t.Fatal(err)
	}
	p.s = s
	t.Cleanup(func() {
		s.Close()
		cancel()
		<-served
	})
	eventually(t, "the session to start", func() bool { return p.srv.CanSendFiles() || noReceive })
	return p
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

// srvEnded returns how the server saw transfer id end.
func (p *filesPair) srvEnded(t *testing.T, id uint32) server.Transfer {
	t.Helper()
	var tr server.Transfer
	eventually(t, "the server's transfer to end", func() bool {
		var ok bool
		tr, ok = p.srvT.find(func(tr server.Transfer) bool { return tr.ID == id && tr.Done })
		return ok
	})
	return tr
}

// cliEnded returns how the client saw transfer id end.
func (p *filesPair) cliEnded(t *testing.T, id uint32) Transfer {
	t.Helper()
	var tr Transfer
	eventually(t, "the client's transfer to end", func() bool {
		var ok bool
		tr, ok = p.cliT.find(func(tr Transfer) bool { return tr.ID == id && tr.Done })
		return ok
	})
	return tr
}

// arriving waits until the client writes data of transfer id.
func (p *filesPair) arriving(t *testing.T, id uint32, incoming bool) {
	t.Helper()
	eventually(t, "data to arrive", func() bool {
		if incoming {
			_, ok := p.cliT.find(func(tr Transfer) bool { return tr.ID == id && tr.Incoming && tr.Bytes > 0 })
			return ok
		}
		_, ok := p.srvT.find(func(tr server.Transfer) bool { return tr.ID == id && tr.Incoming && tr.Bytes > 0 })
		return ok
	})
}

func TestServerSendsFiles(t *testing.T) {
	p := newFilesPair(t, false)
	src := t.TempDir()
	os.WriteFile(filepath.Join(src, "report.txt"), []byte("new"), 0o644)
	os.MkdirAll(filepath.Join(src, "photos", "2026"), 0o755)
	os.WriteFile(filepath.Join(src, "photos", "2026", "a.jpg"), []byte("jpg"), 0o644)
	os.WriteFile(filepath.Join(p.received, "report.txt"), []byte("old"), 0o644)
	os.MkdirAll(filepath.Join(p.received, "photos"), 0o755)

	id, err := p.srv.SendFiles([]string{filepath.Join(src, "report.txt"), filepath.Join(src, "photos")})
	if err != nil {
		t.Fatal(err)
	}
	if id%2 != 0 {
		t.Errorf("the server numbered its transfer %d, as the client numbers", id)
	}
	if tr := p.srvEnded(t, id); tr.Err != nil || tr.Incoming || tr.Bytes != 6 {
		t.Errorf("the server's transfer ended as %+v", tr)
	}
	if tr := p.cliEnded(t, id); tr.Err != nil || !tr.Incoming || tr.Clipboard || tr.Bytes != 6 || tr.Total != 6 {
		t.Errorf("the client's transfer ended as %+v", tr)
	}
	for path, want := range map[string]string{
		"report.txt":            "old",
		"report (2).txt":        "new",
		"photos (2)/2026/a.jpg": "jpg",
	} {
		if b, err := os.ReadFile(filepath.Join(p.received, path)); string(b) != want {
			t.Errorf("%s holds %q, %v", path, b, err)
		}
	}
	if entries, _ := os.ReadDir(filepath.Join(p.received, "photos")); len(entries) != 0 {
		t.Errorf("the folder already there took %d entries", len(entries))
	}
	if !p.s.ReceivesFiles() {
		t.Error("the session says it takes no files")
	}
}

func TestServerSendsToNoReceiver(t *testing.T) {
	p := newFilesPair(t, true)
	eventually(t, "the session to run", func() bool { return p.pictures.Load() > 0 })
	if p.srv.CanSendFiles() || p.s.ReceivesFiles() {
		t.Error("a client refusing files takes them")
	}
	if _, err := p.srv.SendFiles([]string{p.drop}); !errors.Is(err, server.ErrNoFileReceive) {
		t.Errorf("SendFiles: %v", err)
	}
	if !p.s.CanSendFiles() {
		t.Error("the client can no longer send files")
	}
	idle := server.New(server.Config{Capturer: idleCapturer{}, Encoders: h264Encoders{}, Injector: nopInjector{}, Display: nopDisplay{}})
	if _, err := idle.SendFiles([]string{p.drop}); !errors.Is(err, server.ErrNoSession) {
		t.Errorf("SendFiles without a session: %v", err)
	}
}

func TestCancelServerFiles(t *testing.T) {
	for _, how := range []string{"client", "server", "disconnect"} {
		t.Run(how, func(t *testing.T) {
			p := newFilesPair(t, false)
			src := filepath.Join(t.TempDir(), "huge.bin")
			sparse(t, src, 4<<30)
			id, err := p.srv.SendFiles([]string{src})
			if err != nil {
				t.Fatal(err)
			}
			p.arriving(t, id, true)
			switch how {
			case "client":
				p.s.CancelTransfer(id)
			case "server":
				p.srv.CancelTransfer(id)
			case "disconnect":
				p.s.Close()
			}
			if tr := p.srvEnded(t, id); tr.Err == nil {
				t.Errorf("the server's canceled transfer ended as %+v", tr)
			}
			if tr := p.cliEnded(t, id); tr.Err == nil {
				t.Errorf("the client's canceled transfer ended as %+v", tr)
			}
			eventually(t, "the partial file to go", func() bool {
				entries, _ := os.ReadDir(p.received)
				return len(entries) == 0
			})
		})
	}
}

func TestCancelClientFiles(t *testing.T) {
	for _, how := range []string{"client", "server"} {
		t.Run(how, func(t *testing.T) {
			p := newFilesPair(t, false)
			src := filepath.Join(t.TempDir(), "huge.bin")
			sparse(t, src, 4<<30)
			id, err := p.s.SendFiles([]string{src})
			if err != nil {
				t.Fatal(err)
			}
			p.arriving(t, id, false)
			if how == "client" {
				p.s.CancelTransfer(id)
			} else {
				p.srv.CancelTransfer(id)
			}
			if tr := p.cliEnded(t, id); tr.Err == nil {
				t.Errorf("the client's canceled transfer ended as %+v", tr)
			}
			eventually(t, "the partial file to go", func() bool {
				entries, _ := os.ReadDir(p.drop)
				return len(entries) == 0
			})
		})
	}
}

// TestTransfersStarveNothing streams a large file each way while the
// server sends pictures and the client types, and checks that both keep
// coming promptly.
func TestTransfersStarveNothing(t *testing.T) {
	for _, dir := range []string{"to client", "to server"} {
		t.Run(dir, func(t *testing.T) {
			p := newFilesPair(t, false)
			src := filepath.Join(t.TempDir(), "huge.bin")
			sparse(t, src, 4<<30)
			var id uint32
			var err error
			if dir == "to client" {
				id, err = p.srv.SendFiles([]string{src})
			} else {
				id, err = p.s.SendFiles([]string{src})
			}
			if err != nil {
				t.Fatal(err)
			}
			p.arriving(t, id, dir == "to client")
			start := p.pictures.Load()
			var worst time.Duration
			for range 20 {
				sent := time.Now()
				p.s.Key(4, true)
				select {
				case at := <-p.keys:
					worst = max(worst, at.Sub(sent))
				case <-time.After(5 * time.Second):
					t.Fatal("a key never arrived")
				}
				time.Sleep(10 * time.Millisecond)
			}
			pictures := p.pictures.Load() - start
			if tr, ok := p.cliT.find(func(tr Transfer) bool { return tr.ID == id && tr.Done }); ok {
				t.Fatalf("the transfer ended before the test did: %+v", tr)
			}
			// 20 rounds take over 200 ms, which brings 50 frames.
			if pictures < 10 {
				t.Errorf("only %d pictures arrived during the transfer", pictures)
			}
			if worst > 100*time.Millisecond {
				t.Errorf("a key took %v during the transfer", worst)
			}
			t.Logf("%d pictures, keys within %v", pictures, worst)
			p.s.CancelTransfer(id)
		})
	}
}
