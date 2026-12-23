package transfer

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/wire"
)

// dropOf returns the folder e puts dropped files in.
func dropOf(t *testing.T, e *end) string {
	return filepath.Join(filepath.Dir(e.m.opts.TempDirMust(t)), "drop")
}

// last returns e's last progress of transfer id, and whether it ended.
func (e *end) last(id uint32) (Progress, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for i := len(e.progress) - 1; i >= 0; i-- {
		if p := e.progress[i]; p.ID == id {
			return p, p.Done
		}
	}
	return Progress{}, false
}

func TestBothWaysAtOnce(t *testing.T) {
	a, b := pair(t, true, true)
	src := t.TempDir()
	fromA := bytes.Repeat([]byte("a"), 3*wire.MaxFileData+5)
	fromB := bytes.Repeat([]byte("b"), 2*wire.MaxFileData+1)
	write(t, filepath.Join(src, "a", "same.bin"), fromA)
	write(t, filepath.Join(src, "b", "same.bin"), fromB)
	write(t, filepath.Join(dropOf(t, a), "same.bin"), []byte("kept"))

	errs := make(chan error, 2)
	idA := a.m.Send(context.Background(), wire.FileDrop, []string{filepath.Join(src, "a", "same.bin")}, func(err error) { errs <- err })
	idB := b.m.Send(context.Background(), wire.FileDrop, []string{filepath.Join(src, "b", "same.bin")}, func(err error) { errs <- err })
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if idA%2 != 1 || idB%2 != 0 {
		t.Errorf("IDs %d and %d share a parity", idA, idB)
	}
	if got := tree(t, dropOf(t, b)); got["same.bin"] != string(fromA) || len(got) != 1 {
		t.Errorf("b received %v", keys(got))
	}
	got := tree(t, dropOf(t, a))
	if got["same.bin"] != "kept" || got["same (2).bin"] != string(fromB) || len(got) != 2 {
		t.Errorf("a received %v", keys(got))
	}
	waitFor(t, "both ends to report", func() bool {
		_, sent := a.last(idA)
		_, got := a.last(idB)
		return sent && got
	})
	if p, _ := a.last(idB); !p.Incoming || p.Err != nil || p.Bytes != int64(len(fromB)) {
		t.Errorf("a's incoming progress %+v", p)
	}
	if p, _ := a.last(idA); p.Incoming || p.Err != nil || p.Bytes != int64(len(fromA)) {
		t.Errorf("a's outgoing progress %+v", p)
	}
}

func TestReceiverRefusesClimbingPaths(t *testing.T) {
	for _, path := range []string{"../evil.txt", "/evil.txt", "ok/../../evil.txt", "a//evil.txt", "."} {
		t.Run(path, func(t *testing.T) {
			a, b := pair(t, false, true)
			drop := dropOf(t, b)
			ctx := context.Background()
			const id = 101
			for _, m := range []wire.Message{
				&wire.FileStart{ID: id, Kind: wire.FileDrop, Total: 4, Count: 1},
				&wire.FileEntry{ID: id, Path: path, Size: 4},
				&wire.FileData{ID: id, Data: []byte("evil")},
				&wire.FileEnd{ID: id},
			} {
				if err := a.conn.SendBulk(ctx, m); err != nil {
					t.Fatal(err)
				}
			}
			waitFor(t, "the refusal", func() bool { _, done := b.last(id); return done })
			if p, _ := b.last(id); p.Err == nil || !errors.Is(p.Err, errBadPath) {
				t.Errorf("ended as %+v", p)
			}
			parent := filepath.Dir(drop)
			filepath.WalkDir(parent, func(p string, d os.DirEntry, err error) error {
				if err == nil && strings.Contains(d.Name(), "evil") {
					t.Errorf("wrote %s", p)
				}
				return nil
			})
		})
	}
}

// sinkConn takes a transfer's messages without sending them, and answers
// its end as a receiver keeping every file would.
type sinkConn struct {
	m     *Manager
	data  atomic.Int64
	done  chan struct{}
	ended sync.Once
}

func (c *sinkConn) Send(wire.Message) error { return nil }
func (c *sinkConn) Done() <-chan struct{}   { return c.done }

func (c *sinkConn) SendBulk(ctx context.Context, m wire.Message) error {
	switch m := m.(type) {
	case *wire.FileData:
		c.data.Add(int64(len(m.Data)))
	case *wire.FileEnd:
		go c.m.Handle(&wire.FileResult{ID: m.ID})
	}
	return ctx.Err()
}

// peakHeap samples the heap in use until stop is closed and returns the
// most it saw.
func peakHeap(stop <-chan struct{}) <-chan uint64 {
	out := make(chan uint64, 1)
	go func() {
		var peak uint64
		var ms runtime.MemStats
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		for {
			runtime.ReadMemStats(&ms)
			peak = max(peak, ms.HeapInuse)
			select {
			case <-stop:
				out <- peak
				return
			case <-tick.C:
			}
		}
	}()
	return out
}

func heapInuse() uint64 {
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return ms.HeapInuse
}

func TestSendOver4GBInBoundedMemory(t *testing.T) {
	if testing.Short() {
		t.Skip("reads 5 GB")
	}
	const size = 5<<30 + 123
	src := filepath.Join(t.TempDir(), "huge.bin")
	sparse(t, src, size)
	conn := &sinkConn{done: make(chan struct{})}
	var mu sync.Mutex
	var progress []Progress
	conn.m = New(conn, Options{OnProgress: func(p Progress) {
		mu.Lock()
		progress = append(progress, p)
		mu.Unlock()
	}}, 1)
	defer conn.m.Close()
	base := heapInuse()
	stop := make(chan struct{})
	peak := peakHeap(stop)
	err := conn.m.SendNow(context.Background(), wire.FileDrop, []string{src})
	close(stop)
	if err != nil {
		t.Fatal(err)
	}
	if conn.data.Load() != size {
		t.Errorf("sent %d bytes, want %d", conn.data.Load(), size)
	}
	mu.Lock()
	defer mu.Unlock()
	last := progress[len(progress)-1]
	if !last.Done || last.Bytes != size || last.Total != size {
		t.Errorf("last progress %+v", last)
	}
	if len(progress) < 3 {
		t.Errorf("only %d progress reports", len(progress))
	}
	grew := int64(<-peak) - int64(base)
	t.Logf("the heap grew by %d KB", grew>>10)
	if grew > 32<<20 {
		t.Errorf("the heap grew by %d MB sending 5 GB", grew>>20)
	}
}

func TestLargeTransferInBoundedMemory(t *testing.T) {
	size := int64(256 << 20)
	if testing.Short() {
		size = 32 << 20
	}
	a, b := pair(t, false, true)
	src := filepath.Join(t.TempDir(), "large.bin")
	sparse(t, src, size)
	base := heapInuse()
	stop := make(chan struct{})
	peak := peakHeap(stop)
	err := a.m.SendNow(context.Background(), wire.FileDrop, []string{src})
	close(stop)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dropOf(t, b), "large.bin"))
	if err != nil || info.Size() != size {
		t.Fatalf("received %v, %v", info, err)
	}
	grew := int64(<-peak) - int64(base)
	t.Logf("the heap grew by %d KB", grew>>10)
	if grew > 32<<20 {
		t.Errorf("the heap grew by %d MB moving %d MB", grew>>20, size>>20)
	}
}
