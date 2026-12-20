package capture

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-media/codec"
)

func TestFrameRefCount(t *testing.T) {
	var releases atomic.Int32
	f := NewFrame(codec.Frame{Width: 16, Height: 16}, time.Now(), func() {
		releases.Add(1)
	})
	f.Retain()
	f.Retain()

	f.Done()
	if got := releases.Load(); got != 0 {
		t.Fatalf("released after 1st Done with 3 refs: %d", got)
	}
	f.Done()
	if got := releases.Load(); got != 0 {
		t.Fatalf("released after 2nd Done with 3 refs: %d", got)
	}
	f.Done()
	if got := releases.Load(); got != 1 {
		t.Fatalf("releases after 3rd Done = %d, want 1", got)
	}
	// Extra Done and Retain after release are no-ops.
	f.Retain()
	f.Done()
	if got := releases.Load(); got != 1 {
		t.Fatalf("releases after extra Retain/Done = %d, want 1", got)
	}
}
