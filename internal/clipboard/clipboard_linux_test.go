//go:build linux && !android

package clipboard

import (
	"bytes"
	"encoding/binary"
	"net"
	"os"
	"os/exec"
	"slices"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/wayland"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// compositor is a fake compositor offering a seat and ext-data-control,
// whose selection is either a client's source or another app's data.
type compositor struct {
	t  *testing.T
	c  *net.UnixConn
	wm sync.Mutex

	mu        sync.Mutex
	objects   map[uint32]string
	types     map[uint32][]string // each source's types
	device    uint32
	nextOffer uint32
	offers    map[uint32]bool // offers alive
	destroyed map[uint32]bool
	// The selection: a client's source, or else other's data.
	source uint32
	other  map[string][]byte
	// primary is sent as each device's primary selection.
	primary bool
}

func newCompositor(t *testing.T) (*compositor, *net.UnixConn) {
	t.Helper()
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	conn := func(fd int) *net.UnixConn {
		f := os.NewFile(uintptr(fd), "socket")
		defer f.Close()
		c, err := net.FileConn(f)
		if err != nil {
			t.Fatal(err)
		}
		return c.(*net.UnixConn)
	}
	client, server := conn(fds[0]), conn(fds[1])
	t.Cleanup(func() { client.Close(); server.Close() })
	k := &compositor{
		t: t, c: server, objects: map[uint32]string{1: "wl_display"}, types: map[uint32][]string{},
		nextOffer: 0xff000000, offers: map[uint32]bool{}, destroyed: map[uint32]bool{},
	}
	go k.serve()
	return k, client
}

func (k *compositor) send(fd int, id uint32, opcode uint16, args ...any) {
	b := make([]byte, 8)
	for _, a := range args {
		switch a := a.(type) {
		case uint32:
			b = binary.NativeEndian.AppendUint32(b, a)
		case string:
			s := append([]byte(a), 0)
			b = binary.NativeEndian.AppendUint32(b, uint32(len(s)))
			b = append(b, s...)
			for len(b)%4 != 0 {
				b = append(b, 0)
			}
		}
	}
	binary.NativeEndian.PutUint32(b, id)
	binary.NativeEndian.PutUint32(b[4:], uint32(len(b))<<16|uint32(opcode))
	var oob []byte
	if fd >= 0 {
		oob = syscall.UnixRights(fd)
	}
	k.wm.Lock()
	defer k.wm.Unlock()
	k.c.WriteMsgUnix(b, oob, nil)
}

// announce sends device the selection, holding k.mu.
func (k *compositor) announce() {
	if k.device == 0 {
		return
	}
	var types []string
	switch {
	case k.source != 0:
		types = k.types[k.source]
	case k.other != nil:
		for t := range k.other {
			types = append(types, t)
		}
	default:
		k.send(-1, k.device, deviceSelection, uint32(0))
		return
	}
	offer := k.offer(types)
	k.send(-1, k.device, deviceSelection, offer)
	if k.primary {
		k.send(-1, k.device, devicePrimary, k.offer([]string{"text/plain"}))
	}
}

func (k *compositor) offer(types []string) uint32 {
	id := k.nextOffer
	k.nextOffer++
	k.offers[id] = true
	k.objects[id] = "offer"
	k.send(-1, k.device, deviceDataOffer, id)
	for _, t := range types {
		k.send(-1, id, offerOffer, t)
	}
	return id
}

// setOther makes another app's data the selection.
func (k *compositor) setOther(data map[string][]byte) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.source != 0 {
		k.send(-1, k.source, sourceCancelled)
	}
	k.source, k.other = 0, data
	k.announce()
}

func (k *compositor) serve() {
	var in []byte
	var fds []int
	buf, oob := make([]byte, 4096), make([]byte, 256)
	for {
		n, oobn, _, _, err := k.c.ReadMsgUnix(buf, oob)
		if err != nil || n == 0 {
			return
		}
		if msgs, err := syscall.ParseSocketControlMessage(oob[:oobn]); err == nil {
			for _, m := range msgs {
				if f, err := syscall.ParseUnixRights(&m); err == nil {
					fds = append(fds, f...)
				}
			}
		}
		in = append(in, buf[:n]...)
		for len(in) >= 8 {
			size := int(binary.NativeEndian.Uint32(in[4:]) >> 16)
			if len(in) < size {
				break
			}
			id := binary.NativeEndian.Uint32(in)
			opcode := uint16(binary.NativeEndian.Uint32(in[4:]))
			r := &args{b: in[8:size]}
			in = in[size:]
			k.request(id, opcode, r, &fds)
		}
	}
}

type args struct{ b []byte }

func (a *args) uint() uint32 {
	v := binary.NativeEndian.Uint32(a.b)
	a.b = a.b[4:]
	return v
}

func (a *args) string() string {
	n := int(a.uint())
	s := string(a.b[:n-1])
	a.b = a.b[(n+3)&^3:]
	return s
}

func (k *compositor) request(id uint32, opcode uint16, a *args, fds *[]int) {
	k.mu.Lock()
	defer k.mu.Unlock()
	iface := k.objects[id]
	switch {
	case iface == "wl_display" && opcode == 0: // sync
		k.send(-1, a.uint(), 0, uint32(0))
	case iface == "wl_display" && opcode == 1: // get_registry
		reg := a.uint()
		k.objects[reg] = "wl_registry"
		k.send(-1, reg, 0, uint32(1), "wl_seat", uint32(7))
		k.send(-1, reg, 0, uint32(2), "ext_data_control_manager_v1", uint32(1))
	case iface == "wl_registry" && opcode == 0: // bind
		a.uint()
		name := a.string()
		a.uint()
		k.objects[a.uint()] = name
	case iface == "ext_data_control_manager_v1" && opcode == managerCreateDataSource:
		k.objects[a.uint()] = "source"
	case iface == "ext_data_control_manager_v1" && opcode == managerGetDataDevice:
		k.device = a.uint()
		k.objects[k.device] = "device"
		k.announce()
	case iface == "source" && opcode == sourceOffer:
		k.types[id] = append(k.types[id], a.string())
	case iface == "source" && opcode == sourceDestroy:
		delete(k.objects, id)
	case iface == "device" && opcode == deviceSetSelection:
		if k.source != 0 {
			k.send(-1, k.source, sourceCancelled)
		}
		k.source, k.other = a.uint(), nil
		k.announce()
	case iface == "offer" && opcode == offerReceive:
		t := a.string()
		fd := (*fds)[0]
		*fds = (*fds)[1:]
		if k.source != 0 {
			k.send(fd, k.source, sourceSend, t)
			syscall.Close(fd)
			return
		}
		data := k.other[t]
		go func() {
			syscall.Write(fd, data)
			syscall.Close(fd)
		}()
	case iface == "offer" && opcode == offerDestroy:
		delete(k.offers, id)
		delete(k.objects, id)
		k.destroyed[id] = true
	default:
		k.t.Errorf("request %d of object %d (%q)", opcode, id, iface)
	}
}

func openFake(t *testing.T) (*compositor, *dataControl) {
	t.Helper()
	k, c := newCompositor(t)
	conn, err := wayland.Open(c)
	if err != nil {
		t.Fatal(err)
	}
	d, err := open(conn)
	if err != nil {
		t.Fatal(err)
	}
	go d.dispatch()
	return k, d
}

// waitCount waits for d's change count to pass n.
func waitCount(t *testing.T, d *dataControl, n int64) int64 {
	t.Helper()
	for range 200 {
		if m, ok := d.ChangeCount(); ok && m > n {
			return m
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("the change count stayed at %d", n)
	return 0
}

func TestLinuxReadOther(t *testing.T) {
	k, d := openFake(t)
	start, ok := d.ChangeCount()
	if !ok {
		t.Fatal("the clipboard is unavailable")
	}
	if c, err := d.Read(); err != nil || c.Text != "" || c.PNG != nil || c.Files != nil {
		t.Errorf("read an empty selection as %+v, %v", c, err)
	}
	png := []byte("\x89PNG fake")
	k.setOther(map[string][]byte{"UTF8_STRING": []byte("héllo"), "text/plain": []byte("wrong"), "image/png": png, "image/jpeg": []byte("j")})
	n := waitCount(t, d, start)
	c, err := d.Read()
	// UTF8_STRING goes before text/plain, whose charset is unknown.
	if err != nil || c.Text != "héllo" || !bytes.Equal(c.PNG, png) || c.Files != nil {
		t.Errorf("read %+v, %v", c, err)
	}

	k.setOther(map[string][]byte{"text/uri-list": []byte("# comment\r\nfile:///tmp/a%20b\r\nfile:///tmp/dir/\r\nhttps://x/y\r\n"), "text/plain": []byte("/tmp/a b")})
	waitCount(t, d, n)
	if c, err := d.Read(); err != nil || !slices.Equal(c.Files, []string{"/tmp/a b", "/tmp/dir"}) || c.PNG != nil {
		t.Errorf("read files %+v, %v", c, err)
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if len(k.offers) != 1 {
		t.Errorf("%d offers alive after reading, want the selection's", len(k.offers))
	}
}

func TestLinuxWriteReadBack(t *testing.T) {
	k, d := openFake(t)
	k.mu.Lock()
	k.primary = true
	k.mu.Unlock()
	for _, c := range []server.ClipboardContent{
		{Text: "héllo 世界 🎉"},
		{Text: "with image", PNG: []byte("\x89PNG fake")},
		{Files: []string{"/tmp/a file.txt", "/tmp/文件夹"}},
	} {
		before, _ := d.ChangeCount()
		if err := d.Write(c); err != nil {
			t.Fatal(err)
		}
		// Write returns once the change is counted.
		if n, _ := d.ChangeCount(); n == before {
			t.Errorf("writing %+v left the change count", c)
		}
		got, err := d.Read()
		if err != nil {
			t.Fatal(err)
		}
		if got.Text != c.Text || !bytes.Equal(got.PNG, c.PNG) || !slices.Equal(got.Files, c.Files) {
			t.Errorf("wrote %+v, read back %+v", c, got)
		}
	}
	k.mu.Lock()
	types := k.types[k.source]
	k.mu.Unlock()
	if !slices.Contains(types, "text/uri-list") || !slices.Contains(types, "x-special/gnome-copied-files") {
		t.Errorf("files offered as %q", types)
	}
	// Another app copying cancels this end's source, which is destroyed.
	k.setOther(map[string][]byte{"text/plain": []byte("other")})
	time.Sleep(50 * time.Millisecond)
	if c, err := d.Read(); err != nil || c.Text != "other" {
		t.Errorf("read %+v, %v", c, err)
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if len(k.offers) != 1 {
		t.Errorf("%d offers alive, want the selection's", len(k.offers))
	}
	for id, iface := range k.objects {
		if iface == "source" {
			t.Errorf("source %d left alive", id)
		}
	}
}

func TestParseFiles(t *testing.T) {
	got := parseFiles([]byte("copy\nfile:///home/u/a%20b.txt\nfile://localhost/srv/x/\nfile://other/y\nnot a url\n"))
	if want := []string{"/home/u/a b.txt", "/srv/x"}; !slices.Equal(got, want) {
		t.Errorf("parsed %q, want %q", got, want)
	}
}

// TestLinuxClipboard writes and reads the Wayland session's clipboard,
// putting back its text, image or files after. Run it with
// NSGO_REMOTE_LINUX set, in a wlroots session such as Hyprland's.
func TestLinuxClipboard(t *testing.T) {
	if os.Getenv("NSGO_REMOTE_LINUX") == "" {
		t.Skip("set NSGO_REMOTE_LINUX to use this session's clipboard")
	}
	cb, err := New()
	if err != nil {
		t.Fatal(err)
	}
	saved, _ := cb.Read()
	defer func() {
		if saved.Text != "" || saved.PNG != nil || saved.Files != nil {
			cb.Write(saved)
		}
	}()
	start, _ := cb.ChangeCount()
	if err := cb.Write(server.ClipboardContent{Text: "héllo 世界 🎉"}); err != nil {
		t.Fatal(err)
	}
	if n, _ := cb.ChangeCount(); n == start {
		t.Error("writing left the change count")
	}
	if got, err := cb.Read(); err != nil || got.Text != "héllo 世界 🎉" || got.PNG != nil || got.Files != nil {
		t.Errorf("read %+v, %v", got, err)
	}
	png := []byte("\x89PNG\r\n\x1a\nnot really")
	cb.Write(server.ClipboardContent{Text: "with image", PNG: png})
	if got, _ := cb.Read(); got.Text != "with image" || !bytes.Equal(got.PNG, png) {
		t.Errorf("read text %q and %d PNG bytes", got.Text, len(got.PNG))
	}
	file := t.TempDir() + "/a file.txt"
	os.WriteFile(file, []byte("x"), 0o644)
	cb.Write(server.ClipboardContent{Files: []string{file}})
	if got, _ := cb.Read(); !slices.Equal(got.Files, []string{file}) {
		t.Errorf("read files %q", got.Files)
	}

	// Other programs of the session paste and copy through it too.
	if _, err := exec.LookPath("wl-paste"); err != nil {
		t.Log("no wl-clipboard to check with")
		return
	}
	cb.Write(server.ClipboardContent{Text: "from the server"})
	if out, err := exec.Command("wl-paste", "-n").Output(); err != nil || string(out) != "from the server" {
		t.Errorf("wl-paste read %q, %v", out, err)
	}
	before, _ := cb.ChangeCount()
	cp := exec.Command("wl-copy", "from wl-copy")
	if err := cp.Run(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for n, _ := cb.ChangeCount(); n == before && time.Now().Before(deadline); n, _ = cb.ChangeCount() {
		time.Sleep(20 * time.Millisecond)
	}
	if got, err := cb.Read(); err != nil || got.Text != "from wl-copy" {
		t.Errorf("read %+v, %v after wl-copy", got, err)
	}
}
