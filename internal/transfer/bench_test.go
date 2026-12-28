package transfer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nsgo-dev/nsgo-remote/internal/wire"
)

func TestContentFingerprintParity(t *testing.T) {
	cases := []Content{
		{Text: "hello"},
		{Text: strings.Repeat("a long clipboard payload line 1234567890\n", 120), PNG: []byte{1, 2, 3, 4}},
		{Files: []string{"/tmp/a.txt", "/tmp/dir/b.bin"}},
	}
	for i, c := range cases {
		h := sha256.New()
		if len(c.Files) > 0 {
			h.Write([]byte{'F'})
			for _, f := range c.Files {
				h.Write([]byte(f))
				h.Write([]byte{0})
			}
		} else {
			h.Write([]byte{'T'})
			h.Write([]byte(c.Text))
			h.Write([]byte{0, 'P'})
			h.Write(c.PNG)
		}
		var want fingerprint
		h.Sum(want[:0])
		if got := c.fingerprint(); got != want {
			t.Fatalf("case %d: got %x want %x", i, got, want)
		}
	}
}

func BenchmarkContentFingerprint_Text64KB(b *testing.B) {
	c := Content{Text: strings.Repeat("remote clipboard text payload line\n", 1900)}
	b.SetBytes(int64(len(c.Text)))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		fp := c.fingerprint()
		if fp[0] == 0 && fp[1] == 0 && fp[2] == 0 && fp[3] == 0 {
			b.Fatal("zero fp")
		}
	}
}

func BenchmarkTransfer_File1MB(b *testing.B) {
	dir := b.TempDir()
	srcPath := filepath.Join(dir, "payload.bin")
	payload := bytes.Repeat([]byte{0x12, 0x34, 0x56, 0x78}, 256<<10) // 1 MiB
	if err := os.WriteFile(srcPath, payload, 0o600); err != nil {
		b.Fatal(err)
	}
	dropDir := filepath.Join(dir, "drop")

	ca, cb := net.Pipe()
	opened := make(chan *wire.Conn, 1)
	go func() {
		c, _, err := wire.Open(cb, wire.Hello{}, wire.DefaultHeartbeats)
		if err != nil {
			panic(err)
		}
		opened <- c
	}()
	connA, _, err := wire.Open(ca, wire.Hello{}, wire.DefaultHeartbeats)
	if err != nil {
		b.Fatal(err)
	}
	connB := <-opened

	mA := New(connA, Options{}, 1)
	mB := New(connB, Options{DropDir: func() (string, error) { return dropDir, nil }}, 2)
	doneA := make(chan struct{})
	doneB := make(chan struct{})
	go func() {
		defer close(doneA)
		for {
			msg, err := connA.Receive()
			if err != nil {
				return
			}
			mA.Handle(msg)
		}
	}()
	go func() {
		defer close(doneB)
		for {
			msg, err := connB.Receive()
			if err != nil {
				return
			}
			mB.Handle(msg)
		}
	}()
	b.Cleanup(func() {
		connA.Close("bench")
		connB.Close("bench")
		<-doneA
		<-doneB
		mA.Close()
		mB.Close()
	})

	ctx := context.Background()
	b.SetBytes(int64(len(payload)))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if err := mA.SendNow(ctx, wire.FileDrop, []string{srcPath}); err != nil {
			b.Fatal(err)
		}
		b.StopTimer()
		_ = os.RemoveAll(dropDir)
		b.StartTimer()
	}
}
