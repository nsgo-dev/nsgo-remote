package rfb

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"testing"
)

func BenchmarkDecodeZRLE_Raw_640x480(b *testing.B) {
	const w, h = 640, 480
	// Note: 640 is 10*64, 480 is 7*64 + 32; build exact per-tile payloads.
	var raw bytes.Buffer
	for ty := 0; ty < h; ty += 64 {
		th := min(64, h-ty)
		for tx := 0; tx < w; tx += 64 {
			tw := min(64, w-tx)
			raw.WriteByte(0) // Raw
			for i := range tw * th {
				raw.WriteByte(byte(i))
				raw.WriteByte(byte(i >> 2))
				raw.WriteByte(byte(i >> 4))
			}
		}
	}
	var comp bytes.Buffer
	zw := zlib.NewWriter(&comp)
	_, _ = zw.Write(raw.Bytes())
	_ = zw.Close()
	var pkt bytes.Buffer
	_ = binary.Write(&pkt, binary.BigEndian, uint32(comp.Len()))
	pkt.Write(comp.Bytes())
	encoded := pkt.Bytes()

	fb := newFramebuffer(w, h)
	defer fb.close()
	var r bytes.Reader
	b.SetBytes(int64(w * h * 4))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		fb.zrleDec.close()
		r.Reset(encoded)
		if err := fb.decodeZRLE(&r, 0, 0, w, h); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDecodeZRLE_PackedPalette_640x480(b *testing.B) {
	const w, h = 640, 480
	var raw bytes.Buffer
	for ty := 0; ty < h; ty += 64 {
		th := min(64, h-ty)
		for tx := 0; tx < w; tx += 64 {
			tw := min(64, w-tx)
			raw.WriteByte(16) // 16-color packed palette (4 bpp)
			for i := range 16 {
				raw.WriteByte(byte(i * 15))
				raw.WriteByte(byte(255 - i*15))
				raw.WriteByte(byte(i * 7))
			}
			rowBytes := (tw + 1) / 2
			for row := range th {
				for col := range rowBytes {
					raw.WriteByte(byte(((row+col)&0xF)<<4 | ((row + col + 1) & 0xF)))
				}
			}
		}
	}
	var comp bytes.Buffer
	zw := zlib.NewWriter(&comp)
	_, _ = zw.Write(raw.Bytes())
	_ = zw.Close()
	var pkt bytes.Buffer
	_ = binary.Write(&pkt, binary.BigEndian, uint32(comp.Len()))
	pkt.Write(comp.Bytes())
	encoded := pkt.Bytes()

	fb := newFramebuffer(w, h)
	defer fb.close()
	var r bytes.Reader
	b.SetBytes(int64(w * h * 4))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		fb.zrleDec.close()
		r.Reset(encoded)
		if err := fb.decodeZRLE(&r, 0, 0, w, h); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDecodeZRLE_PaletteRLE_640x480(b *testing.B) {
	const w, h = 640, 480
	var raw bytes.Buffer
	for ty := 0; ty < h; ty += 64 {
		th := min(64, h-ty)
		for tx := 0; tx < w; tx += 64 {
			tw := min(64, w-tx)
			raw.WriteByte(128 + 8) // 8-color palette RLE
			for i := range 8 {
				raw.WriteByte(byte(i * 30))
				raw.WriteByte(byte(i * 20))
				raw.WriteByte(byte(i * 10))
			}
			rem := tw * th
			idx := byte(0)
			for rem > 0 {
				run := min(32, rem)
				raw.WriteByte(0x80 | (idx & 7))
				raw.WriteByte(byte(run - 1))
				rem -= run
				idx++
			}
		}
	}
	var comp bytes.Buffer
	zw := zlib.NewWriter(&comp)
	_, _ = zw.Write(raw.Bytes())
	_ = zw.Close()
	var pkt bytes.Buffer
	_ = binary.Write(&pkt, binary.BigEndian, uint32(comp.Len()))
	pkt.Write(comp.Bytes())
	encoded := pkt.Bytes()

	fb := newFramebuffer(w, h)
	defer fb.close()
	var r bytes.Reader
	b.SetBytes(int64(w * h * 4))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		fb.zrleDec.close()
		r.Reset(encoded)
		if err := fb.decodeZRLE(&r, 0, 0, w, h); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDecodeZlib_PersistentStream(b *testing.B) {
	const w, h = 256, 256
	raw := make([]byte, w*h*4)
	for i := range raw {
		raw[i] = byte(i)
	}
	var comp bytes.Buffer
	zw := zlib.NewWriter(&comp)
	// Pre-generate 64 flushed chunks on a single persistent zlib stream.
	chunks := make([][]byte, 64)
	for i := range chunks {
		start := comp.Len()
		_, _ = zw.Write(raw)
		_ = zw.Flush()
		chunk := comp.Bytes()[start:]
		pkt := make([]byte, 4+len(chunk))
		binary.BigEndian.PutUint32(pkt[:4], uint32(len(chunk)))
		copy(pkt[4:], chunk)
		chunks[i] = pkt
	}

	fb := newFramebuffer(w, h)
	defer fb.close()
	var r bytes.Reader
	b.SetBytes(int64(w * h * 4))
	b.ReportAllocs()
	b.ResetTimer()
	idx := 0
	for range b.N {
		if idx == 0 {
			fb.zlibDec.close()
		}
		r.Reset(chunks[idx])
		if err := fb.decodeZlib(&r, 0, 0, w, h); err != nil {
			b.Fatal(err)
		}
		idx = (idx + 1) % len(chunks)
	}
}

func BenchmarkDecodeZRLE_PlainRLE_640x480(b *testing.B) {
	const w, h = 640, 480
	var raw bytes.Buffer
	for ty := 0; ty < h; ty += 64 {
		th := min(64, h-ty)
		for tx := 0; tx < w; tx += 64 {
			tw := min(64, w-tx)
			raw.WriteByte(128) // Plain RLE
			rem := tw * th
			c := byte(0)
			for rem > 0 {
				run := min(24, rem)
				raw.WriteByte(c * 17)
				raw.WriteByte(c * 31)
				raw.WriteByte(c * 47)
				raw.WriteByte(byte(run - 1))
				rem -= run
				c++
			}
		}
	}
	var comp bytes.Buffer
	zw := zlib.NewWriter(&comp)
	_, _ = zw.Write(raw.Bytes())
	_ = zw.Close()
	var pkt bytes.Buffer
	_ = binary.Write(&pkt, binary.BigEndian, uint32(comp.Len()))
	pkt.Write(comp.Bytes())
	encoded := pkt.Bytes()

	fb := newFramebuffer(w, h)
	defer fb.close()
	var r bytes.Reader
	b.SetBytes(int64(w * h * 4))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		fb.zrleDec.close()
		r.Reset(encoded)
		if err := fb.decodeZRLE(&r, 0, 0, w, h); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDecodeZRLE_Solid_640x480(b *testing.B) {
	const w, h = 640, 480
	var raw bytes.Buffer
	for ty := 0; ty < h; ty += 64 {
		for tx := 0; tx < w; tx += 64 {
			raw.WriteByte(1) // Solid
			raw.WriteByte(byte(tx))
			raw.WriteByte(byte(ty))
			raw.WriteByte(0x80)
		}
	}
	var comp bytes.Buffer
	zw := zlib.NewWriter(&comp)
	_, _ = zw.Write(raw.Bytes())
	_ = zw.Close()
	var pkt bytes.Buffer
	_ = binary.Write(&pkt, binary.BigEndian, uint32(comp.Len()))
	pkt.Write(comp.Bytes())
	encoded := pkt.Bytes()

	fb := newFramebuffer(w, h)
	defer fb.close()
	var r bytes.Reader
	b.SetBytes(int64(w * h * 4))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		fb.zrleDec.close()
		r.Reset(encoded)
		if err := fb.decodeZRLE(&r, 0, 0, w, h); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDecodeZRLE_PackedPalette_1bpp_640x480(b *testing.B) {
	const w, h = 640, 480
	var raw bytes.Buffer
	for ty := 0; ty < h; ty += 64 {
		th := min(64, h-ty)
		for tx := 0; tx < w; tx += 64 {
			tw := min(64, w-tx)
			raw.WriteByte(2) // 2-color packed palette (1 bpp)
			raw.Write([]byte{0x10, 0x20, 0x30, 0xF0, 0xE0, 0xD0})
			rowBytes := (tw + 7) / 8
			for row := range th {
				for col := range rowBytes {
					raw.WriteByte(byte(0xAA ^ (row + col)))
				}
			}
		}
	}
	var comp bytes.Buffer
	zw := zlib.NewWriter(&comp)
	_, _ = zw.Write(raw.Bytes())
	_ = zw.Close()
	var pkt bytes.Buffer
	_ = binary.Write(&pkt, binary.BigEndian, uint32(comp.Len()))
	pkt.Write(comp.Bytes())
	encoded := pkt.Bytes()

	fb := newFramebuffer(w, h)
	defer fb.close()
	var r bytes.Reader
	b.SetBytes(int64(w * h * 4))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		fb.zrleDec.close()
		r.Reset(encoded)
		if err := fb.decodeZRLE(&r, 0, 0, w, h); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDecodeZRLE_PackedPalette_2bpp_640x480(b *testing.B) {
	const w, h = 640, 480
	var raw bytes.Buffer
	for ty := 0; ty < h; ty += 64 {
		th := min(64, h-ty)
		for tx := 0; tx < w; tx += 64 {
			tw := min(64, w-tx)
			raw.WriteByte(4) // 4-color packed palette (2 bpp)
			raw.Write([]byte{1, 2, 3, 40, 50, 60, 100, 110, 120, 200, 210, 220})
			rowBytes := (tw*2 + 7) / 8
			for row := range th {
				for col := range rowBytes {
					raw.WriteByte(byte(0xE4 ^ (row + col)))
				}
			}
		}
	}
	var comp bytes.Buffer
	zw := zlib.NewWriter(&comp)
	_, _ = zw.Write(raw.Bytes())
	_ = zw.Close()
	var pkt bytes.Buffer
	_ = binary.Write(&pkt, binary.BigEndian, uint32(comp.Len()))
	pkt.Write(comp.Bytes())
	encoded := pkt.Bytes()

	fb := newFramebuffer(w, h)
	defer fb.close()
	var r bytes.Reader
	b.SetBytes(int64(w * h * 4))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		fb.zrleDec.close()
		r.Reset(encoded)
		if err := fb.decodeZRLE(&r, 0, 0, w, h); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDecodeCopyRect_1080p(b *testing.B) {
	const w, h = 1920, 1080
	fb := newFramebuffer(w, h)
	defer fb.close()
	for i := range fb.pix {
		fb.pix[i] = byte(i)
	}
	var pos [4]byte
	binary.BigEndian.PutUint16(pos[0:2], 0)
	binary.BigEndian.PutUint16(pos[2:4], 16)
	var r bytes.Reader
	b.SetBytes(int64(w * (h - 16) * 4))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		r.Reset(pos[:])
		if err := fb.decodeCopyRect(&r, 0, 0, w, h-16); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDecodeCursor_64x64(b *testing.B) {
	const w, h = 64, 64
	maskStride := (w + 7) / 8
	raw := make([]byte, w*h*4+maskStride*h)
	for i := range w * h * 4 {
		raw[i] = byte(i)
	}
	for i := w * h * 4; i < len(raw); i++ {
		raw[i] = 0xAA
	}
	var r bytes.Reader
	b.SetBytes(int64(w * h * 4))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		r.Reset(raw)
		sh, err := decodeCursor(&r, 4, 4, w, h)
		if err != nil || sh == nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkPushFrame_1080p(b *testing.B) {
	const w, h = 1920, 1080
	fb := newFramebuffer(w, h)
	defer fb.close()
	c := &Client{
		fbW:        w,
		fbH:        h,
		frameReady: make(chan struct{}, 1),
		curReady:   make(chan struct{}, 1),
		stopCh:     make(chan struct{}),
		done:       make(chan struct{}),
	}
	ctx := b.Context()
	b.SetBytes(int64(w * h * 4))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		c.pushFrame(fb)
		f, err := c.NextFrame(ctx)
		if err != nil || f == nil {
			b.Fatal(err)
		}
	}
}

func TestDecodeZRLE_PersistentMultiRectAllSubencodings(t *testing.T) {
	// Mix all ZRLE subencodings across multiple Z_SYNC_FLUSH rectangles on a
	// single persistent zlib stream, verifying exact pixel placement for both
	// full 64x64 and odd-sized edge tiles.
	const fbW, fbH = 73, 71
	fb := newFramebuffer(fbW, fbH)
	defer fb.close()

	var comp bytes.Buffer
	zw := zlib.NewWriter(&comp)

	sendRect := func(x, y, w, h int, tilePayload []byte) {
		t.Helper()
		start := comp.Len()
		if _, err := zw.Write(tilePayload); err != nil {
			t.Fatal(err)
		}
		if err := zw.Flush(); err != nil {
			t.Fatal(err)
		}
		chunk := comp.Bytes()[start:]
		var pkt bytes.Buffer
		_ = binary.Write(&pkt, binary.BigEndian, uint32(len(chunk)))
		pkt.Write(chunk)
		if err := fb.decodeZRLE(&pkt, x, y, w, h); err != nil {
			t.Fatalf("decodeZRLE(%d,%d,%dx%d): %v", x, y, w, h, err)
		}
	}

	// Rect 1: Solid fill whole 73x71 framebuffer (4 tiles: 64x64, 9x64, 64x7, 9x7).
	var p1 bytes.Buffer
	for range 4 {
		p1.Write([]byte{1, 0x11, 0x22, 0x33})
	}
	sendRect(0, 0, fbW, fbH, p1.Bytes())
	for i := 0; i < len(fb.pix); i += 4 {
		if fb.pix[i] != 0x11 || fb.pix[i+1] != 0x22 || fb.pix[i+2] != 0x33 || fb.pix[i+3] != 0xFF {
			t.Fatalf("solid pixel %d = %x", i/4, fb.pix[i:i+4])
		}
	}

	// Rect 2: 1bpp packed palette (2 colors) on odd 11x5 sub-rect at (3, 4).
	var p2 bytes.Buffer
	p2.WriteByte(2)
	p2.Write([]byte{0xAA, 0xBB, 0xCC, 0x10, 0x20, 0x30})
	// Row width 11 -> 2 bytes/row: 0b10101010, 0b110_00000 -> bits: 1,0,1,0,1,0,1,0, 1,1,0.
	for range 5 {
		p2.Write([]byte{0xAA, 0xC0})
	}
	sendRect(3, 4, 11, 5, p2.Bytes())
	bits1 := [11]int{1, 0, 1, 0, 1, 0, 1, 0, 1, 1, 0}
	for dy := range 5 {
		for dx := range 11 {
			off := ((4+dy)*fbW + (3 + dx)) * 4
			want := [4]byte{0xAA, 0xBB, 0xCC, 0xFF}
			if bits1[dx] == 1 {
				want = [4]byte{0x10, 0x20, 0x30, 0xFF}
			}
			if [4]byte(fb.pix[off:off+4]) != want {
				t.Fatalf("1bpp (%d,%d) = %x, want %x", dx, dy, fb.pix[off:off+4], want)
			}
		}
	}

	// Rect 3: 2bpp packed palette (3 colors, tests bounds-checked 2bpp path) on 7x3 at (20, 10).
	var p3 bytes.Buffer
	p3.WriteByte(3)
	p3.Write([]byte{1, 2, 3, 4, 5, 6, 7, 8, 9})
	// 7 pixels -> 2 bytes/row: (0,1,2,0)=0x18, (2,1,0,_)=0x90.
	for range 3 {
		p3.Write([]byte{0x18, 0x90})
	}
	sendRect(20, 10, 7, 3, p3.Bytes())
	idx2 := [7]int{0, 1, 2, 0, 2, 1, 0}
	pal2 := [3][4]byte{{1, 2, 3, 255}, {4, 5, 6, 255}, {7, 8, 9, 255}}
	for dy := range 3 {
		for dx := range 7 {
			off := ((10+dy)*fbW + (20 + dx)) * 4
			if [4]byte(fb.pix[off:off+4]) != pal2[idx2[dx]] {
				t.Fatalf("2bpp (%d,%d) = %x, want %x", dx, dy, fb.pix[off:off+4], pal2[idx2[dx]])
			}
		}
	}

	// Rect 4: Plain RLE with run > 255 on 64x10 at (0, 20).
	var p4 bytes.Buffer
	p4.WriteByte(128)
	// 300 pixels of (50,60,70): run-1 = 299 = 255 + 44 -> bytes [255, 44]
	p4.Write([]byte{50, 60, 70, 255, 44})
	// 1 pixel of (80,90,100): run-1 = 0 -> [0]
	p4.Write([]byte{80, 90, 100, 0})
	// Remaining 339 pixels of (110,120,130): run-1 = 338 = 255 + 83 -> [255, 83]
	p4.Write([]byte{110, 120, 130, 255, 83})
	sendRect(0, 20, 64, 10, p4.Bytes())
	for i := range 64 * 10 {
		px, py := i%64, 20+i/64
		off := (py*fbW + px) * 4
		var want [4]byte
		switch {
		case i < 300:
			want = [4]byte{50, 60, 70, 255}
		case i == 300:
			want = [4]byte{80, 90, 100, 255}
		default:
			want = [4]byte{110, 120, 130, 255}
		}
		if [4]byte(fb.pix[off:off+4]) != want {
			t.Fatalf("plain RLE pixel %d = %x, want %x", i, fb.pix[off:off+4], want)
		}
	}

	// Rect 5: Palette RLE mixing run=1 (high bit clear) and long run > 255 on 64x6 at (5, 35).
	var p5 bytes.Buffer
	p5.WriteByte(128 + 2)
	p5.Write([]byte{0xDE, 0xAD, 0xBE, 0xCA, 0xFE, 0xBA})
	p5.WriteByte(0)                  // 1 pixel of idx 0
	p5.Write([]byte{0x81, 255, 127}) // 1 + 255 + 127 = 383 pixels of idx 1 (total 384 = 64*6)
	sendRect(5, 35, 64, 6, p5.Bytes())
	for i := range 64 * 6 {
		px, py := 5+i%64, 35+i/64
		off := (py*fbW + px) * 4
		want := [4]byte{0xCA, 0xFE, 0xBA, 255}
		if i == 0 {
			want = [4]byte{0xDE, 0xAD, 0xBE, 255}
		}
		if [4]byte(fb.pix[off:off+4]) != want {
			t.Fatalf("palette RLE pixel %d = %x, want %x", i, fb.pix[off:off+4], want)
		}
	}
}

func TestDecodeCopyRectOverlapDirections(t *testing.T) {
	const w, h = 16, 12
	for _, tc := range []struct {
		name                   string
		sx, sy, dx, dy, rw, rh int
	}{
		{"scroll_up_full", 0, 3, 0, 0, w, h - 3},
		{"scroll_down_full", 0, 0, 0, 3, w, h - 3},
		{"overlap_right", 2, 2, 5, 2, 8, 6},
		{"overlap_left", 5, 2, 2, 2, 8, 6},
		{"overlap_down_right", 1, 1, 4, 4, 8, 6},
		{"overlap_up_left", 4, 4, 1, 1, 8, 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fb := newFramebuffer(w, h)
			ref := make([]byte, w*h*4)
			for i := range fb.pix {
				fb.pix[i] = byte(i*13 + 5)
			}
			copy(ref, fb.pix)
			// Snapshot source region into reference.
			stride := w * 4
			srcSnap := make([]byte, tc.rw*tc.rh*4)
			for row := range tc.rh {
				copy(srcSnap[row*tc.rw*4:(row+1)*tc.rw*4], ref[(tc.sy+row)*stride+tc.sx*4:(tc.sy+row)*stride+(tc.sx+tc.rw)*4])
			}
			for row := range tc.rh {
				copy(ref[(tc.dy+row)*stride+tc.dx*4:(tc.dy+row)*stride+(tc.dx+tc.rw)*4], srcSnap[row*tc.rw*4:(row+1)*tc.rw*4])
			}

			var pos [4]byte
			binary.BigEndian.PutUint16(pos[0:2], uint16(tc.sx))
			binary.BigEndian.PutUint16(pos[2:4], uint16(tc.sy))
			if err := fb.decodeCopyRect(bytes.NewReader(pos[:]), tc.dx, tc.dy, tc.rw, tc.rh); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(fb.pix, ref) {
				t.Fatalf("CopyRect %s mismatch", tc.name)
			}
		})
	}
}

func TestClientFramePoolReuse(t *testing.T) {
	const w, h = 16, 12
	fb := newFramebuffer(w, h)
	defer fb.close()
	c := &Client{
		fbW:        w,
		fbH:        h,
		frameReady: make(chan struct{}, 1),
		curReady:   make(chan struct{}, 1),
		stopCh:     make(chan struct{}),
		done:       make(chan struct{}),
	}
	c.pushFrame(fb)
	f1, err := c.NextFrame(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	p1 := &f1.Data[0]
	f1.Done()
	f1.Done() // double Done must be safe
	c.pushFrame(fb)
	f2, err := c.NextFrame(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if &f2.Data[0] != p1 {
		t.Error("expected pushFrame to reuse released frame buffer")
	}
	f2.Done()
}

func BenchmarkPushFrame_1080p_Reuse(b *testing.B) {
	const w, h = 1920, 1080
	fb := newFramebuffer(w, h)
	defer fb.close()
	c := &Client{
		fbW:        w,
		fbH:        h,
		frameReady: make(chan struct{}, 1),
		curReady:   make(chan struct{}, 1),
		stopCh:     make(chan struct{}),
		done:       make(chan struct{}),
	}
	ctx := b.Context()
	// Warm up pool.
	c.pushFrame(fb)
	f, _ := c.NextFrame(ctx)
	f.Done()

	b.SetBytes(int64(w * h * 4))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		c.pushFrame(fb)
		f, err := c.NextFrame(ctx)
		if err != nil || f == nil {
			b.Fatal(err)
		}
		f.Done()
	}
}

func BenchmarkHIDToKeysym(b *testing.B) {
	usages := [16]uint16{0x04, 0x1E, 0x28, 0x29, 0x2C, 0x35, 0x3A, 0x4F, 0x52, 0x58, 0x62, 0x64, 0xE0, 0xE1, 0xE2, 0xE3}
	var sink uint32
	b.ReportAllocs()
	b.ResetTimer()
	for i := range b.N {
		s, _ := hidToKeysym(usages[i&15], i&16 != 0)
		sink ^= s
	}
	if sink == 0xFFFFFFFF {
		b.Fatal("impossible")
	}
}

func TestDecodeCursorSWARParity(t *testing.T) {
	for _, dim := range [][2]int{{1, 1}, {7, 3}, {8, 4}, {13, 5}, {32, 8}, {64, 64}} {
		w, h := dim[0], dim[1]
		maskStride := (w + 7) / 8
		raw := make([]byte, w*h*4+maskStride*h)
		for i := range w * h * 4 {
			raw[i] = byte((i*17 + 3) & 0xFF)
		}
		patterns := [5]byte{0x00, 0xFF, 0xAA, 0x55, 0x81}
		for i := range maskStride * h {
			raw[w*h*4+i] = patterns[i%len(patterns)]
		}
		sh, err := decodeCursor(bytes.NewReader(raw), 1, 2, w, h)
		if err != nil {
			t.Fatalf("%dx%d: %v", w, h, err)
		}
		pix := raw[:w*h*4]
		mask := raw[w*h*4:]
		for y := range h {
			for x := range w {
				off := (y*w + x) * 4
				var want [4]byte
				if mask[y*maskStride+(x>>3)]&(0x80>>(x&7)) != 0 {
					want = [4]byte{pix[off+2], pix[off+1], pix[off], 255}
				}
				if [4]byte(sh.Pixels[off:off+4]) != want {
					t.Fatalf("%dx%d (%d,%d): got %v want %v", w, h, x, y, sh.Pixels[off:off+4], want)
				}
			}
		}
	}
}

func TestHIDToKeysymMappings(t *testing.T) {
	cases := []struct {
		usage   uint16
		shifted bool
		want    uint32
		ok      bool
	}{
		{0x04, false, 'a', true},
		{0x04, true, 'A', true},
		{0x1E, false, '1', true},
		{0x1E, true, '!', true},
		{0x28, false, xkReturn, true},
		{0x3A, false, xkF1, true},
		{0x64, true, '|', true},
		{0xE1, false, xkShiftL, true},
		{0xFFFF, false, 0, false},
		{0x00, false, 0, false},
	}
	for _, tc := range cases {
		got, ok := hidToKeysym(tc.usage, tc.shifted)
		if got != tc.want || ok != tc.ok {
			t.Fatalf("hidToKeysym(%#x, %v) = (%#x, %v), want (%#x, %v)", tc.usage, tc.shifted, got, ok, tc.want, tc.ok)
		}
	}
}

func TestZlibStreamPoolReuseAndCorruptRecovery(t *testing.T) {
	const w, h = 16, 16
	makeZlibRect := func(seed byte) []byte {
		raw := make([]byte, w*h*4)
		for i := range raw {
			raw[i] = seed + byte(i)
		}
		var comp bytes.Buffer
		zw := zlib.NewWriter(&comp)
		_, _ = zw.Write(raw)
		_ = zw.Close()
		var pkt bytes.Buffer
		_ = binary.Write(&pkt, binary.BigEndian, uint32(comp.Len()))
		pkt.Write(comp.Bytes())
		return pkt.Bytes()
	}

	fb := newFramebuffer(w, h)
	defer fb.close()

	// 1. Valid decode + close recycles reader into pool.
	p1 := makeZlibRect(10)
	if err := fb.decodeZlib(bytes.NewReader(p1), 0, 0, w, h); err != nil {
		t.Fatalf("first decodeZlib: %v", err)
	}
	fb.zlibDec.close()

	// 2. Second decode reuses pooled reader via Reset.
	p2 := makeZlibRect(42)
	if err := fb.decodeZlib(bytes.NewReader(p2), 0, 0, w, h); err != nil {
		t.Fatalf("second decodeZlib (pooled): %v", err)
	}
	for i := range w * h * 4 {
		if want := byte(42 + i); fb.pix[i] != want {
			t.Fatalf("pooled pixel byte %d = %d, want %d", i, fb.pix[i], want)
		}
	}
	fb.zlibDec.close()

	// 3. Corrupt zlib header must fail cleanly without poisoning the pool.
	var bad bytes.Buffer
	_ = binary.Write(&bad, binary.BigEndian, uint32(6))
	bad.Write([]byte{0x00, 0x00, 0xFF, 0xFF, 0xAA, 0xBB})
	if err := fb.decodeZlib(&bad, 0, 0, w, h); err == nil {
		t.Fatal("expected error for corrupt zlib header")
	}

	// 4. Subsequent valid stream succeeds cleanly.
	p3 := makeZlibRect(99)
	if err := fb.decodeZlib(bytes.NewReader(p3), 0, 0, w, h); err != nil {
		t.Fatalf("decodeZlib after corrupt stream: %v", err)
	}
	for i := range w * h * 4 {
		if want := byte(99 + i); fb.pix[i] != want {
			t.Fatalf("post-corrupt pixel byte %d = %d, want %d", i, fb.pix[i], want)
		}
	}
}

func BenchmarkDecodeZRLE_PersistentStream_640x480(b *testing.B) {
	const w, h = 640, 480
	var raw bytes.Buffer
	for ty := 0; ty < h; ty += 64 {
		th := min(64, h-ty)
		for tx := 0; tx < w; tx += 64 {
			tw := min(64, w-tx)
			raw.WriteByte(16) // 16-color packed palette (4 bpp)
			for i := range 16 {
				raw.WriteByte(byte(i * 15))
				raw.WriteByte(byte(255 - i*15))
				raw.WriteByte(byte(i * 7))
			}
			rowBytes := (tw + 1) / 2
			for row := range th {
				for col := range rowBytes {
					raw.WriteByte(byte(((row+col)&0xF)<<4 | ((row + col + 1) & 0xF)))
				}
			}
		}
	}
	rawBytes := raw.Bytes()
	var comp bytes.Buffer
	zw := zlib.NewWriter(&comp)
	chunks := make([][]byte, 32)
	for i := range chunks {
		start := comp.Len()
		_, _ = zw.Write(rawBytes)
		_ = zw.Flush()
		chunk := comp.Bytes()[start:]
		pkt := make([]byte, 4+len(chunk))
		binary.BigEndian.PutUint32(pkt[:4], uint32(len(chunk)))
		copy(pkt[4:], chunk)
		chunks[i] = pkt
	}

	fb := newFramebuffer(w, h)
	defer fb.close()
	var r bytes.Reader
	b.SetBytes(int64(w * h * 4))
	b.ReportAllocs()
	b.ResetTimer()
	idx := 0
	for range b.N {
		if idx == 0 {
			fb.zrleDec.close()
		}
		r.Reset(chunks[idx])
		if err := fb.decodeZRLE(&r, 0, 0, w, h); err != nil {
			b.Fatal(err)
		}
		idx = (idx + 1) % len(chunks)
	}
}

func TestDecodeZRLE_NextSliceBufferBoundary(t *testing.T) {
	// 256x192 = 12 64x64 tiles (> 32 KiB decompressed) mixing Raw, Packed
	// Palette (16-color), Plain RLE (multi-row), and Palette RLE (multi-row)
	// so zrleReader.nextSlice exercises both in-buffer and fallback-copy paths.
	const w, h = 256, 192
	fb := newFramebuffer(w, h)
	defer fb.close()

	want := make([]byte, w*h*4)
	var raw bytes.Buffer
	tileIdx := 0
	for ty := 0; ty < h; ty += 64 {
		for tx := 0; tx < w; tx += 64 {
			switch tileIdx % 4 {
			case 0: // Raw (12288 bytes)
				raw.WriteByte(0)
				for row := range 64 {
					for col := range 64 {
						b := byte((tx + col + tileIdx*11) & 0xFF)
						g := byte((ty + row + tileIdx*7) & 0xFF)
						r := byte((row*3 + col*5) & 0xFF)
						raw.Write([]byte{b, g, r})
						off := ((ty+row)*w + (tx + col)) * 4
						want[off], want[off+1], want[off+2], want[off+3] = b, g, r, 0xFF
					}
				}
			case 1: // 16-color packed palette
				raw.WriteByte(16)
				var pal [16][3]byte
				for i := range 16 {
					pal[i] = [3]byte{byte(i * 15), byte(255 - i*13), byte(i*9 + tileIdx)}
					raw.Write(pal[i][:])
				}
				for row := range 64 {
					for col := 0; col < 64; col += 2 {
						i0 := (row + col) & 15
						i1 := (row + col + 1) & 15
						raw.WriteByte(byte(i0<<4 | i1))
						o0 := ((ty+row)*w + (tx + col)) * 4
						want[o0], want[o0+1], want[o0+2], want[o0+3] = pal[i0][0], pal[i0][1], pal[i0][2], 0xFF
						o1 := o0 + 4
						want[o1], want[o1+1], want[o1+2], want[o1+3] = pal[i1][0], pal[i1][1], pal[i1][2], 0xFF
					}
				}
			case 2: // Plain RLE spanning multiple full rows with partial start & end
				raw.WriteByte(128)
				runs := []struct {
					c [3]byte
					n int
				}{
					{[3]byte{10, 20, 30}, 17},
					{[3]byte{40, 50, 60}, 64*5 + 23},
					{[3]byte{70, 80, 90}, 1},
					{[3]byte{100, 110, 120}, 4096 - 17 - (64*5 + 23) - 1},
				}
				pos := 0
				for _, rn := range runs {
					raw.Write(rn.c[:])
					rem := rn.n - 1
					for rem >= 255 {
						raw.WriteByte(255)
						rem -= 255
					}
					raw.WriteByte(byte(rem))
					for range rn.n {
						off := ((ty+pos/64)*w + (tx + pos%64)) * 4
						want[off], want[off+1], want[off+2], want[off+3] = rn.c[0], rn.c[1], rn.c[2], 0xFF
						pos++
					}
				}
			case 3: // Palette RLE spanning multiple full rows
				raw.WriteByte(128 + 3)
				pal := [3][3]byte{{11, 22, 33}, {44, 55, 66}, {77, 88, 99}}
				for i := range pal {
					raw.Write(pal[i][:])
				}
				runs := []struct {
					idx byte
					n   int
				}{
					{0, 1},
					{1, 64*4 + 19},
					{2, 4096 - 1 - (64*4 + 19)},
				}
				pos := 0
				for _, rn := range runs {
					if rn.n == 1 {
						raw.WriteByte(rn.idx)
					} else {
						raw.WriteByte(0x80 | rn.idx)
						rem := rn.n - 1
						for rem >= 255 {
							raw.WriteByte(255)
							rem -= 255
						}
						raw.WriteByte(byte(rem))
					}
					c := pal[rn.idx]
					for range rn.n {
						off := ((ty+pos/64)*w + (tx + pos%64)) * 4
						want[off], want[off+1], want[off+2], want[off+3] = c[0], c[1], c[2], 0xFF
						pos++
					}
				}
			}
			tileIdx++
		}
	}

	var comp bytes.Buffer
	zw := zlib.NewWriter(&comp)
	if _, err := zw.Write(raw.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	var pkt bytes.Buffer
	_ = binary.Write(&pkt, binary.BigEndian, uint32(comp.Len()))
	pkt.Write(comp.Bytes())

	if err := fb.decodeZRLE(&pkt, 0, 0, w, h); err != nil {
		t.Fatalf("decodeZRLE: %v", err)
	}
	if !bytes.Equal(fb.pix, want) {
		t.Fatal("ZRLE multi-tile boundary decode mismatch")
	}
}
