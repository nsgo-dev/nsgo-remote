package capture

import (
	"context"
	"os"
	"slices"
	"sync"
	"time"
	"unsafe"

	"github.com/nsgo-dev/nsgo-remote/internal/macos"
)

// CoverTitle and CoverLevel are the title and the window level of a cover's
// windows. A process may serve each session on its own, so captures leave out
// every such window of any process, not only those of Exclude.
const (
	CoverTitle = "NSGo Remote privacy screen"
	// CoverLevel is NSScreenSaverWindowLevel, above the menu bar and the Dock
	// and below the lock screen.
	CoverLevel = 1000
)

const (
	// othersEvery is how often a running capture looks for the covers of other
	// processes, and othersWait how long it may take to leave them out.
	othersEvery = 500 * time.Millisecond
	othersWait  = 5 * time.Second
)

// window is one on the screen, as the window server lists it.
type window struct {
	id    uint32
	pid   int
	level int
	title string
}

// otherCovers returns the covers among windows that are not of process pid,
// in order of their ids.
func otherCovers(windows []window, pid int) []uint32 {
	var ids []uint32
	for _, w := range windows {
		if w.pid != pid && w.level == CoverLevel && w.title == CoverTitle {
			ids = append(ids, w.id)
		}
	}
	slices.Sort(ids)
	return ids
}

// listWindows returns the windows on screen at CoverLevel. Their titles are
// empty without the permission to capture the screen.
func listWindows() []window {
	const onScreenOnly = 1 // kCGWindowListOptionOnScreenOnly
	list := cgWindowListCopyWindowInfo(onScreenOnly, 0)
	if list == 0 {
		return nil
	}
	defer macos.CFRelease(list)
	var out []window
	for i := range macos.CFArrayGetCount(list) {
		info := macos.CFArrayGetValueAtIndex(list, i)
		if level := dictInt(info, "kCGWindowLayer"); level == CoverLevel {
			out = append(out, window{
				id: uint32(dictInt(info, "kCGWindowNumber")), pid: dictInt(info, "kCGWindowOwnerPID"),
				level: level, title: macos.GoString(dictValue(info, "kCGWindowName")),
			})
		}
	}
	return out
}

func dictValue(dict uintptr, key string) uintptr {
	k := macos.CFString(key)
	defer macos.CFRelease(k)
	return macos.CFDictionaryGetValue(dict, k)
}

func dictInt(dict uintptr, key string) int {
	var n int64
	if v := dictValue(dict, key); v != 0 {
		macos.CFNumberGetValue(v, 4, unsafe.Pointer(&n)) // kCFNumberSInt64Type
	}
	return int(n)
}

// leaveOutOthers has every capture leave out the covers that other processes
// show now. Where that fails, the next look tries again: until then captures
// show the cover instead of what is beneath it.
func leaveOutOthers(ctx context.Context) {
	now := otherCovers(listWindows(), os.Getpid())
	excluded.mu.Lock()
	defer excluded.mu.Unlock()
	if slices.Equal(now, excluded.others) {
		return
	}
	added := slices.DeleteFunc(slices.Clone(now), func(id uint32) bool { return slices.Contains(excluded.others, id) })
	excluded.others = now
	if refilterLocked(ctx, added) != nil {
		excluded.others = nil
	}
}

var following struct {
	mu sync.Mutex
	on bool
}

// followOthers keeps an eye on the covers of other processes while any capture
// of this one runs.
func followOthers() {
	following.mu.Lock()
	defer following.mu.Unlock()
	if following.on {
		return
	}
	following.on = true
	go func() {
		t := time.NewTicker(othersEvery)
		defer t.Stop()
		for range t.C {
			following.mu.Lock()
			delegatesMu.RLock()
			following.on = len(delegates) > 0
			delegatesMu.RUnlock()
			on := following.on
			following.mu.Unlock()
			if !on {
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), othersWait)
			leaveOutOthers(ctx)
			cancel()
		}
	}()
}
