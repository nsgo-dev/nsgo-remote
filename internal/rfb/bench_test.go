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
