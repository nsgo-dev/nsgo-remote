//go:build windows

package clipboard

import (
	"encoding/binary"
	"errors"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"github.com/nsgo-dev/nsgo-remote/internal/windows"
	"github.com/nsgo-dev/nsgo-remote/server"
)

var (
	user32   = windows.User32
	kernel32 = windows.Kernel32
	shell32  = syscall.NewLazyDLL("shell32.dll")

	openClipboard              = user32.NewProc("OpenClipboard")
	closeClipboard             = user32.NewProc("CloseClipboard")
	emptyClipboard             = user32.NewProc("EmptyClipboard")
	getClipboardData           = user32.NewProc("GetClipboardData")
	setClipboardData           = user32.NewProc("SetClipboardData")
	isClipboardFormatAvailable = user32.NewProc("IsClipboardFormatAvailable")
	registerClipboardFormat    = user32.NewProc("RegisterClipboardFormatW")
	getClipboardSequenceNumber = user32.NewProc("GetClipboardSequenceNumber")
	registerClass              = user32.NewProc("RegisterClassExW")
	createWindow               = user32.NewProc("CreateWindowExW")
	defWindowProc              = user32.NewProc("DefWindowProcW")
	peekMessage                = user32.NewProc("PeekMessageW")
	dispatchMessage            = user32.NewProc("DispatchMessageW")
	msgWait                    = user32.NewProc("MsgWaitForMultipleObjects")
	postMessage                = user32.NewProc("PostMessageW")
	getModuleHandle            = kernel32.NewProc("GetModuleHandleW")
	globalAlloc                = kernel32.NewProc("GlobalAlloc")
	globalFree                 = kernel32.NewProc("GlobalFree")
	globalLock                 = kernel32.NewProc("GlobalLock")
	globalUnlock               = kernel32.NewProc("GlobalUnlock")
	globalSize                 = kernel32.NewProc("GlobalSize")
	dragQueryFile              = shell32.NewProc("DragQueryFileW")
)

const (
	cfDIB          = 8
	cfUnicodeText  = 13
	cfHDrop        = 15
	cfDIBV5        = 17
	gmemMoveable   = 0x0002
	hwndMessage    = ^uintptr(2) // HWND_MESSAGE, (HWND)-3
	pmRemove       = 0x0001
	qsAllInput     = 0x04ff
	wmNull         = 0
	dropEffectCopy = 1
)

// win32 is the Win32 clipboard, reached from a thread of its own whose
// message-only window owns what it writes.
type win32 struct {
	jobs  chan func()
	hwnd  uintptr
	png   uintptr // the registered PNG format
	drop  uintptr // Preferred DropEffect
	avail func() bool
}

// New returns the clipboard of the desktop's window station, unreachable
// while another desktop than Default, such as the secure desktop, takes
// input.
func New() (server.Clipboard, error) {
	c := &win32{jobs: make(chan func(), 1), avail: onDefaultDesktop}
	c.png = registerFormat("PNG")
	c.drop = registerFormat("Preferred DropEffect")
	ready := make(chan error, 1)
	go c.loop(ready)
	if err := <-ready; err != nil {
		return nil, err
	}
	return c, nil
}

func onDefaultDesktop() bool {
	name, err := windows.InputDesktopName()
	return err == nil && strings.EqualFold(name, "Default")
}

func registerFormat(name string) uintptr {
	p, _ := syscall.UTF16PtrFromString(name)
	id, _, _ := registerClipboardFormat.Call(uintptr(unsafe.Pointer(p)))
	return id
}

type wndClassEx struct {
	size, style                uint32
	wndProc                    uintptr
	clsExtra, wndExtra         int32
	instance, icon, cursor, bg uintptr
	menuName, className        *uint16
	iconSm                     uintptr
}

type msg struct {
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      [2]int32
	private uint32
}

// loop makes the window and runs jobs while pumping its messages, so apps
// that empty the clipboard never wait on it.
func (c *win32) loop(ready chan<- error) {
	runtime.LockOSThread()
	inst, _, _ := getModuleHandle.Call(0)
	name, _ := syscall.UTF16PtrFromString("NSGoRemoteClipboard")
	wc := wndClassEx{wndProc: wndProc, instance: inst, className: name}
	wc.size = uint32(unsafe.Sizeof(wc))
	registerClass.Call(uintptr(unsafe.Pointer(&wc))) // fails harmlessly once registered
	hwnd, _, err := createWindow.Call(0, uintptr(unsafe.Pointer(name)), 0, 0, 0, 0, 0, 0, hwndMessage, 0, inst, 0)
	if hwnd == 0 {
		ready <- err
		return
	}
	c.hwnd = hwnd
	ready <- nil
	var m msg
	for {
		select {
		case job := <-c.jobs:
			job()
		default:
		}
		for {
			if r, _, _ := peekMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0, pmRemove); r == 0 {
				break
			}
			dispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
		}
		msgWait.Call(0, 0, 0, 100, qsAllInput)
	}
}

// do runs fn on the clipboard's thread and waits for it.
func (c *win32) do(fn func()) {
	done := make(chan struct{})
	c.jobs <- func() { fn(); close(done) }
	postMessage.Call(c.hwnd, wmNull, 0, 0)
	<-done
}

// open opens the clipboard for the window, waiting a moment for another
// app holding it.
func (c *win32) open() error {
	var err error
	for range 20 {
		var r uintptr
		if r, _, err = openClipboard.Call(c.hwnd); r != 0 {
			return nil
		}
		time.Sleep(10 * time.Millisecond)
	}
	return err
}

func (c *win32) ChangeCount() (int64, bool) {
	if !c.avail() || pasting.Load() {
		return 0, false
	}
	n, _, _ := getClipboardSequenceNumber.Call()
	return int64(uint32(n)), true
}

// global copies the bytes of a clipboard handle.
func global(h uintptr) []byte {
	if h == 0 {
		return nil
	}
	p, _, _ := globalLock.Call(h)
	if p == 0 {
		return nil
	}
	defer globalUnlock.Call(h)
	n, _, _ := globalSize.Call(h)
	return append([]byte(nil), unsafe.Slice(*(**byte)(unsafe.Pointer(&p)), n)...)
}

func available(format uintptr) bool {
	r, _, _ := isClipboardFormatAvailable.Call(format)
	return r != 0
}

func (c *win32) Read() (server.ClipboardContent, error) {
	if !c.avail() {
		return server.ClipboardContent{}, server.ErrClipboardUnavailable
	}
	var content server.ClipboardContent
	var err error
	c.do(func() {
		if err = c.open(); err != nil {
			return
		}
		defer closeClipboard.Call()
		if available(cfHDrop) {
			h, _, _ := getClipboardData.Call(cfHDrop)
			n, _, _ := dragQueryFile.Call(h, 0xffffffff, 0, 0)
			for i := range n {
				size, _, _ := dragQueryFile.Call(h, i, 0, 0)
				buf := make([]uint16, size+1)
				dragQueryFile.Call(h, i, uintptr(unsafe.Pointer(&buf[0])), size+1)
				content.Files = append(content.Files, syscall.UTF16ToString(buf))
			}
		}
		if available(cfUnicodeText) {
			h, _, _ := getClipboardData.Call(cfUnicodeText)
			content.Text = utf16String(global(h))
		}
		if len(content.Files) > 0 {
			return
		}
		switch {
		case c.png != 0 && available(c.png):
			h, _, _ := getClipboardData.Call(c.png)
			content.PNG = global(h)
		case available(cfDIBV5):
			h, _, _ := getClipboardData.Call(cfDIBV5)
			content.PNG, _ = dibToPNG(global(h))
		case available(cfDIB):
			h, _, _ := getClipboardData.Call(cfDIB)
			content.PNG, _ = dibToPNG(global(h))
		}
	})
	return content, err
}

func utf16String(b []byte) string {
	units := make([]uint16, len(b)/2)
	for i := range units {
		units[i] = binary.LittleEndian.Uint16(b[i*2:])
		if units[i] == 0 {
			units = units[:i]
			break
		}
	}
	return string(utf16.Decode(units))
}

func utf16Bytes(s string) []byte {
	units := utf16.Encode([]rune(s))
	b := make([]byte, 0, (len(units)+1)*2)
	for _, u := range units {
		b = binary.LittleEndian.AppendUint16(b, u)
	}
	return append(b, 0, 0)
}

// set puts data on the open clipboard as format.
func set(format uintptr, data []byte) error {
	h, _, err := globalAlloc.Call(gmemMoveable, uintptr(max(len(data), 1)))
	if h == 0 {
		return err
	}
	p, _, err := globalLock.Call(h)
	if p == 0 {
		globalFree.Call(h)
		return err
	}
	copy(unsafe.Slice(*(**byte)(unsafe.Pointer(&p)), len(data)), data)
	globalUnlock.Call(h)
	if r, _, err := setClipboardData.Call(format, h); r == 0 {
		globalFree.Call(h)
		return err
	}
	return nil
}

// dropFiles is a CF_HDROP of paths: a DROPFILES header, then the paths in
// UTF-16, each ended by a NUL, and one more NUL.
func dropFiles(paths []string) []byte {
	b := make([]byte, 20)
	binary.LittleEndian.PutUint32(b, 20) // pFiles
	binary.LittleEndian.PutUint32(b[16:], 1)
	for _, p := range paths {
		b = append(b, utf16Bytes(p)...)
	}
	return append(b, 0, 0)
}

func (c *win32) Write(content server.ClipboardContent) error {
	if !c.avail() {
		return server.ErrClipboardUnavailable
	}
	if keepForRestore(content) {
		return nil
	}
	return c.write(content, false)
}

// write replaces the clipboard with content, kept out of clipboard history
// and other apps' monitoring when private.
func (c *win32) write(content server.ClipboardContent, private bool) error {
	var err error
	c.do(func() {
		if err = c.open(); err != nil {
			return
		}
		defer closeClipboard.Call()
		if r, _, e := emptyClipboard.Call(); r == 0 {
			err = e
			return
		}
		var errs []error
		if private {
			errs = append(errs, markPrivate())
		}
		if len(content.Files) > 0 {
			errs = append(errs, set(cfHDrop, dropFiles(content.Files)))
			if c.drop != 0 {
				errs = append(errs, set(c.drop, binary.LittleEndian.AppendUint32(nil, dropEffectCopy)))
			}
			err = errors.Join(errs...)
			return
		}
		if content.Text != "" {
			errs = append(errs, set(cfUnicodeText, utf16Bytes(content.Text)))
		}
		if len(content.PNG) > 0 {
			if c.png != 0 {
				errs = append(errs, set(c.png, content.PNG))
			}
			if dib, e := pngToDIB(content.PNG); e == nil {
				errs = append(errs, set(cfDIB, dib))
			}
		}
		err = errors.Join(errs...)
	})
	return err
}
