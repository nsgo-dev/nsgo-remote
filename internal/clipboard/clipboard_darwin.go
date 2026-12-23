//go:build darwin && !ios

package clipboard

import (
	"net/url"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego/objc"

	"github.com/nsgo-dev/nsgo-remote/internal/macos"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// nsBitmapImageFileTypePNG is NSBitmapImageFileTypePNG.
const nsBitmapImageFileTypePNG = 4

var (
	loadOnce sync.Once
	loadErr  error
	sel      = objc.RegisterName
)

func load() error {
	loadOnce.Do(func() {
		if loadErr = macos.Load(); loadErr != nil {
			return
		}
		_, loadErr = macos.Open("AppKit")
	})
	return loadErr
}

// pasteboard is macOS's general pasteboard.
type pasteboard struct {
	locked func() bool
}

// New returns the signed-in user's general pasteboard, unreachable while
// the screen is locked or at the login window.
func New() (server.Clipboard, error) {
	if err := load(); err != nil {
		return nil, err
	}
	return &pasteboard{locked: macos.ScreenLocked}, nil
}

func general() objc.ID {
	return objc.ID(objc.GetClass("NSPasteboard")).Send(sel("generalPasteboard"))
}

// pool runs fn in an autorelease pool, as AppKit's objects need off the
// main thread.
func pool(fn func()) {
	p := objc.ID(objc.GetClass("NSAutoreleasePool")).Send(sel("alloc")).Send(sel("init"))
	defer p.Send(sel("drain"))
	fn()
}

// nsString returns an autoreleased NSString of s.
func nsString(s string) objc.ID {
	cf := macos.CFString(s)
	if cf == 0 {
		return 0
	}
	return objc.ID(cf).Send(sel("autorelease"))
}

func goString(s objc.ID) string { return macos.GoString(uintptr(s)) }

func goBytes(data objc.ID) []byte {
	if data == 0 {
		return nil
	}
	n := objc.Send[int](data, sel("length"))
	p := objc.Send[unsafe.Pointer](data, sel("bytes"))
	if n == 0 || p == nil {
		return nil
	}
	return append([]byte(nil), unsafe.Slice((*byte)(p), n)...)
}

func (p *pasteboard) ChangeCount() (int64, bool) {
	if p.locked() {
		return 0, false
	}
	var n int
	pool(func() { n = objc.Send[int](general(), sel("changeCount")) })
	return int64(n), true
}

func (p *pasteboard) Read() (server.ClipboardContent, error) {
	if p.locked() {
		return server.ClipboardContent{}, server.ErrClipboardUnavailable
	}
	var c server.ClipboardContent
	pool(func() {
		pb := general()
		items := pb.Send(sel("pasteboardItems"))
		n := objc.Send[int](items, sel("count"))
		for i := range n {
			item := objc.Send[objc.ID](items, sel("objectAtIndex:"), i)
			raw := goString(item.Send(sel("stringForType:"), nsString("public.file-url")))
			if u, err := url.Parse(raw); err == nil && u.Scheme == "file" && u.Path != "" {
				c.Files = append(c.Files, trimSlash(u.Path))
			}
		}
		c.Text = goString(pb.Send(sel("stringForType:"), nsString("public.utf8-plain-text")))
		if len(c.Files) > 0 {
			return
		}
		if png := goBytes(pb.Send(sel("dataForType:"), nsString("public.png"))); png != nil {
			c.PNG = png
			return
		}
		if tiff := pb.Send(sel("dataForType:"), nsString("public.tiff")); tiff != 0 {
			rep := objc.ID(objc.GetClass("NSBitmapImageRep")).Send(sel("imageRepWithData:"), tiff)
			if rep != 0 {
				props := objc.ID(objc.GetClass("NSDictionary")).Send(sel("dictionary"))
				c.PNG = goBytes(rep.Send(sel("representationUsingType:properties:"), nsBitmapImageFileTypePNG, props))
			}
		}
	})
	return c, nil
}

func (p *pasteboard) Write(c server.ClipboardContent) error {
	if p.locked() {
		return server.ErrClipboardUnavailable
	}
	pool(func() {
		pb := general()
		pb.Send(sel("clearContents"))
		if len(c.Files) > 0 {
			array := objc.ID(objc.GetClass("NSMutableArray")).Send(sel("array"))
			for _, f := range c.Files {
				u := objc.ID(objc.GetClass("NSURL")).Send(sel("fileURLWithPath:"), nsString(f))
				array.Send(sel("addObject:"), u)
			}
			pb.Send(sel("writeObjects:"), array)
			return
		}
		if c.Text != "" {
			pb.Send(sel("setString:forType:"), nsString(c.Text), nsString("public.utf8-plain-text"))
		}
		if len(c.PNG) > 0 {
			data := objc.ID(objc.GetClass("NSData")).Send(sel("dataWithBytes:length:"), unsafe.Pointer(&c.PNG[0]), len(c.PNG))
			pb.Send(sel("setData:forType:"), data, nsString("public.png"))
		}
	})
	return nil
}
