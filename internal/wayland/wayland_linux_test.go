package wayland

import (
	"bytes"
	"encoding/binary"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"
)

// pair returns a connection and the compositor's end of it.
func pair(t *testing.T) (*Conn, *net.UnixConn) {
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
	return newConn(client), server
}

func message(id uint32, opcode uint16, args ...uint32) []byte {
	b := binary.NativeEndian.AppendUint32(nil, id)
	b = binary.NativeEndian.AppendUint32(b, uint32(8+4*len(args))<<16|uint32(opcode))
	for _, a := range args {
		b = binary.NativeEndian.AppendUint32(b, a)
	}
	return b
}

func TestRequest(t *testing.T) {
	c, server := pair(t)
	f, err := os.CreateTemp(t.TempDir(), "fd")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := c.Request(7, 3, uint32(1), int32(-2), Fixed(1.5), "ab", []byte{9}, FD(f.Fd())); err != nil {
		t.Fatal(err)
	}
	buf, oob := make([]byte, 64), make([]byte, 64)
	n, oobn, _, _, err := server.ReadMsgUnix(buf, oob)
	if err != nil {
		t.Fatal(err)
	}
	want := message(7, 3, 1, uint32(0xFFFFFFFE), 384, 3)
	want = append(want, 'a', 'b', 0, 0)
	want = binary.NativeEndian.AppendUint32(want, 1)
	want = append(want, 9, 0, 0, 0)
	binary.NativeEndian.PutUint32(want[4:], uint32(len(want))<<16|3)
	if !bytes.Equal(buf[:n], want) {
		t.Errorf("sent % x, want % x", buf[:n], want)
	}
	msgs, _ := syscall.ParseSocketControlMessage(oob[:oobn])
	if len(msgs) != 1 {
		t.Fatalf("sent %d control messages, want the fd's", len(msgs))
	}
	if fds, err := syscall.ParseUnixRights(&msgs[0]); err != nil || len(fds) != 1 {
		t.Errorf("sent fds %v, %v, want one", fds, err)
	} else {
		syscall.Close(fds[0])
	}
}

func TestDispatch(t *testing.T) {
	c, server := pair(t)
	var got []string
	id := c.NewObject(func(e *Event) {
		switch e.Opcode {
		case 0:
			got = append(got, e.String())
		case 1:
			fd := e.FD()
			data, err := ReadShared(fd, uint32(e.Uint()))
			if err != nil {
				t.Error(err)
			}
			got = append(got, string(data))
		}
	})
	str := message(id, 0, 6)
	str = append(str, "hello\x00\x00\x00"...)
	binary.NativeEndian.PutUint32(str[4:], uint32(len(str))<<16)
	f, err := SharedFile([]byte("keymap"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, _, err := server.WriteMsgUnix(append(str, message(id, 1, 6)...), syscall.UnixRights(int(f.Fd())), nil); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := c.Dispatch(); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Join(got, ",") != "hello,keymap" {
		t.Errorf("dispatched %q", got)
	}

	failure := append(message(display, 0, id, 3, 4), "bad\x00"...)
	binary.NativeEndian.PutUint32(failure[4:], uint32(len(failure))<<16)
	server.Write(failure)
	if err := c.Dispatch(); err == nil || !strings.Contains(err.Error(), "error 3: bad") {
		t.Errorf("a protocol error dispatched as %v", err)
	}
	if err := c.Request(id, 0); err == nil {
		t.Error("a request after a protocol error succeeded")
	}
}

func TestPrimary(t *testing.T) {
	for _, c := range []struct {
		outputs []Output
		want    int
	}{
		{nil, -1},
		{[]Output{{"DP-1", 1920, 0}, {"HDMI-A-1", 0, 0}}, 1},
		{[]Output{{"DP-2", 0, 1080}, {"DP-1", 0, 0}}, 1},
		{[]Output{{"DP-2", 0, 0}, {"DP-1", 0, 0}}, 1},
		{[]Output{{"DP-1", 100, 0}, {"DP-2", 0, 50}}, 0},
	} {
		if got := Primary(c.outputs); got != c.want {
			t.Errorf("Primary(%v) = %d, want %d", c.outputs, got, c.want)
		}
	}
}
