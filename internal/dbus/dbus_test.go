//go:build unix

package dbus_test

import (
	"context"
	"errors"
	"os"
	"reflect"
	"syscall"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-remote/internal/dbus"
	"github.com/nsgo-dev/nsgo-remote/internal/dbus/dbustest"
)

func TestMessageRoundTrip(t *testing.T) {
	body := []any{
		byte(7), true, int16(-3), uint16(9), int32(-70000), uint32(70000), int64(-1 << 40), uint64(1 << 50), 1.5,
		"text", dbus.ObjectPath("/a/b"), dbus.Signature("a{sv}"),
		[]any{int32(1), int32(2)},
		map[string]any{"k": dbus.MakeVariant(uint32(4)), "s": dbus.MakeVariant("v")},
		[]any{int32(5), []any{[]any{"x", map[string]any{}}}},
		[]byte("bytes"),
		dbus.MakeVariant([]string{"a", "b"}),
		[]any{},
	}
	m := &dbus.Message{
		Type: dbus.TypeMethodCall, Serial: 3, Path: "/p", Interface: "i.f", Member: "M", Destination: "d.e",
		Signature: "ybnqiuxtdsogaia{sv}(ia(sa{sv}))ayvai", Body: body,
	}
	data, fds, err := m.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if len(fds) != 0 {
		t.Fatalf("fds %v", fds)
	}
	if size, err := dbus.MessageSize(data); err != nil || size != len(data) {
		t.Fatalf("MessageSize = %d, %v; want %d", size, err, len(data))
	}
	got, _, err := dbus.DecodeMessage(data, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []any{
		byte(7), true, int16(-3), uint16(9), int32(-70000), uint32(70000), int64(-1 << 40), uint64(1 << 50), 1.5,
		"text", dbus.ObjectPath("/a/b"), dbus.Signature("a{sv}"),
		[]any{int32(1), int32(2)},
		map[string]any{"k": dbus.Variant{Sig: "u", Value: uint32(4)}, "s": dbus.Variant{Sig: "s", Value: "v"}},
		[]any{int32(5), []any{[]any{"x", map[string]any{}}}},
		[]byte("bytes"),
		dbus.Variant{Sig: "as", Value: []any{"a", "b"}},
		[]any{},
	}
	if !reflect.DeepEqual(got.Body, want) {
		t.Errorf("body\n got %#v\nwant %#v", got.Body, want)
	}
	if got.Path != m.Path || got.Interface != m.Interface || got.Member != m.Member || got.Destination != m.Destination || got.Serial != 3 {
		t.Errorf("header %+v", got)
	}
}

func TestDecodeRejectsTruncated(t *testing.T) {
	m := &dbus.Message{Type: dbus.TypeSignal, Path: "/p", Interface: "i.f", Member: "S", Signature: "as", Body: []any{[]string{"a", "bc"}}}
	data, _, err := m.Encode()
	if err != nil {
		t.Fatal(err)
	}
	for n := 16; n < len(data); n++ {
		if _, _, err := dbus.DecodeMessage(data[:n], nil); err == nil {
			t.Fatalf("decoding %d of %d bytes succeeded", n, len(data))
		}
	}
}

func TestCallSignalsAndDescriptors(t *testing.T) {
	bus, c := dbustest.New(t)
	if c.Unique() != dbustest.Unique {
		t.Errorf("unique name %q", c.Unique())
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	wfd := w.Fd()
	bus.Handle("org.example.Test", "Echo", func(m *dbus.Message) (string, []any, error) {
		fd, err := syscall.Dup(int(wfd))
		return "sh", []any{m.Body[0], dbus.UnixFD(fd)}, err
	})
	bus.Handle("org.example.Test", "Fail", func(m *dbus.Message) (string, []any, error) {
		return "", nil, &dbus.Error{Name: "org.example.Error.Nope", Message: "no"}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	sigs, stop, err := c.Subscribe(ctx, dbus.Match{Path: "/obj", Interface: "org.example.Test", Member: "Changed"})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()

	reply, err := c.Call(ctx, "org.example", "/obj", "org.example.Test", "Echo", "s", "hello")
	if err != nil {
		t.Fatal(err)
	}
	if reply.Body[0] != "hello" {
		t.Errorf("echo %v", reply.Body)
	}
	fd, ok := reply.Body[1].(dbus.UnixFD)
	if !ok {
		t.Fatalf("no descriptor in %v", reply.Body)
	}
	f := os.NewFile(uintptr(fd), "passed")
	f.Write([]byte("x"))
	f.Close()
	w.Close()
	buf := make([]byte, 1)
	if n, _ := r.Read(buf); n != 1 || buf[0] != 'x' {
		t.Errorf("the passed descriptor wrote %q", buf[:n])
	}

	_, err = c.Call(ctx, "org.example", "/obj", "org.example.Test", "Fail", "")
	var de *dbus.Error
	if !errors.As(err, &de) || de.Name != "org.example.Error.Nope" || de.Message != "no" {
		t.Errorf("Fail returned %v", err)
	}

	bus.Emit("/other", "org.example.Test", "Changed", "u", uint32(1))
	bus.Emit("/obj", "org.example.Test", "Changed", "u", uint32(2))
	select {
	case s := <-sigs:
		if s.Body[0] != uint32(2) {
			t.Errorf("signal %v", s.Body)
		}
	case <-ctx.Done():
		t.Fatal("no signal")
	}

	if err := c.Notify("org.example", "/obj", "org.example.Test", "Echo", "s", "quiet"); err != nil {
		t.Fatal(err)
	}
	// A call after the notification sees it arrive first.
	c.Call(ctx, "org.example", "/obj", "org.example.Test", "Fail", "")
	calls := bus.Calls("org.example.Test", "Echo")
	if len(calls) != 2 || calls[1].Body[0] != "quiet" || calls[1].Flags&dbus.FlagNoReplyExpected == 0 {
		t.Errorf("calls %v", calls)
	}

	c.Close()
	if _, ok := <-sigs; ok {
		t.Error("the subscription outlived the connection")
	}
	if _, err := c.Call(ctx, "org.example", "/obj", "org.example.Test", "Echo", "s", "late"); err == nil {
		t.Error("a call on a closed connection succeeded")
	}
}

func TestServeAndEmit(t *testing.T) {
	bus, c := dbustest.New(t)
	var de *dbus.Error
	if _, err := bus.Call("/obj", "org.example.Test", "Add", ""); !errors.As(err, &de) || de.Name != "org.freedesktop.DBus.Error.UnknownMethod" {
		t.Errorf("a call nothing serves returned %v", err)
	}
	c.Serve(func(m *dbus.Message) (string, []any, error) {
		switch m.Member {
		case "Add":
			c.Emit(m.Path, m.Interface, "Added", "u", m.Body[0])
			return "u", []any{m.Body[0].(uint32) + 1}, nil
		case "Fail":
			return "", nil, &dbus.Error{Name: "org.example.Error.Nope", Message: "no"}
		}
		return "", nil, errors.New("what")
	})
	for i := range uint32(3) {
		m, err := bus.Call("/obj", "org.example.Test", "Add", "u", i)
		if err != nil || len(m.Body) != 1 || m.Body[0] != i+1 {
			t.Fatalf("Add(%d) returned %v, %v", i, m, err)
		}
		// The signal came before the reply.
		if s := bus.Signals("org.example.Test", "Added"); len(s) != int(i)+1 || s[i].Path != "/obj" || s[i].Body[0] != i {
			t.Fatalf("signals %v", s)
		}
	}
	if _, err := bus.Call("/obj", "org.example.Test", "Fail", ""); !errors.As(err, &de) || de.Name != "org.example.Error.Nope" || de.Message != "no" {
		t.Errorf("Fail returned %v", err)
	}
	if _, err := bus.Call("/obj", "org.example.Test", "Other", ""); !errors.As(err, &de) || de.Name != "org.freedesktop.DBus.Error.Failed" || de.Message != "what" {
		t.Errorf("Other returned %v", err)
	}
	c.Close()
	<-bus.Done()
	if _, err := bus.Call("/obj", "org.example.Test", "Add", "u", uint32(1)); err == nil {
		t.Error("a client that left answered")
	}
}

func TestSessionBusAddress(t *testing.T) {
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "")
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/7")
	if a := dbus.SessionBusAddress(); a != "unix:path=/run/user/7/bus" {
		t.Errorf("address %q", a)
	}
	if _, err := dbus.Dial("tcp:host=localhost,port=1;unix:path=/nonexistent/bus"); err == nil {
		t.Error("dialing nothing succeeded")
	}
}
