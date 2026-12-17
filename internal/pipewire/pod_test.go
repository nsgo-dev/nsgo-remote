package pipewire

import (
	"bytes"
	"encoding/binary"
	"slices"
	"testing"
)

func words(b []byte) []uint32 {
	w := make([]uint32, len(b)/4)
	for i := range w {
		w[i] = binary.LittleEndian.Uint32(b[i*4:])
	}
	return w
}

func TestEnumFormat(t *testing.T) {
	b := enumFormat()
	if len(b)%8 != 0 {
		t.Fatalf("the POD is %d bytes, not padded to 8", len(b))
	}
	w := words(b)
	if int(w[0])+8 != len(b) || w[1] != typeObject || w[2] != objectFormat || w[3] != paramEnumFormat {
		t.Fatalf("header %v", w[:4])
	}
	// The media type property: key, flags, then an Id POD of 4 bytes.
	if w[4] != formatMediaType || w[6] != 4 || w[7] != typeID || w[8] != mediaTypeVideo {
		t.Errorf("media type %v", w[4:10])
	}
	// After the media type and subtype, the formats: an enum choice of
	// Ids, the default first.
	i := 4 + 2*6
	if w[i] != formatVideoFormat || w[i+3] != typeChoice || w[i+4] != choiceEnum || w[i+6] != 4 || w[i+7] != typeID || w[i+8] != FormatBGRx {
		t.Errorf("formats %v", w[i:i+14])
	}
}

func TestParseFormat(t *testing.T) {
	var p pod
	p.object(objectFormat, paramFormat, func() {
		p.prop(formatMediaType)
		p.id(mediaTypeVideo)
		p.prop(formatVideoFormat)
		// A fixed value may come as a choice of none.
		p.choice(choiceNone, typeID, 4, FormatRGBA)
		p.prop(formatVideoSize)
		at := p.open(typeRectangle)
		p.u32(1280)
		p.u32(800)
		p.close(at)
	})
	f, err := parseFormat(p.buf)
	if err != nil || f != (Format{Format: FormatRGBA, Width: 1280, Height: 800}) {
		t.Errorf("parseFormat = %+v, %v", f, err)
	}
	for n := 0; n < len(p.buf)-8; n += 4 {
		if _, err := parseFormat(p.buf[:n]); err == nil {
			t.Errorf("parsing %d of %d bytes succeeded", n, len(p.buf))
		}
	}
	if _, err := parseFormat(bufferParams(true)[0]); err == nil {
		t.Error("a buffers param parsed as a format")
	}
}

func TestBufferParams(t *testing.T) {
	params := bufferParams(true)
	if len(params) != 3 || len(bufferParams(false)) != 2 {
		t.Fatalf("%d params with the cursor", len(params))
	}
	cur := words(params[2])
	if cur[2] != objectParamMeta || cur[3] != paramMeta || cur[8] != metaCursor {
		t.Errorf("cursor meta %v", cur)
	}
	// The cursor meta's size ranges from a 1 × 1 bitmap to 1024 × 1024,
	// 64 × 64 by default.
	want := []uint32{uint32(cursorMetaSize(64, 64)), uint32(cursorMetaSize(1, 1)), uint32(cursorMetaSize(1024, 1024))}
	if cur[13] != typeChoice || cur[14] != choiceRange || !slices.Equal(cur[18:21], want) {
		t.Errorf("cursor meta sizes %v", cur)
	}
}

func cursorMeta(id uint32, x, y, hotX, hotY int32, bitmap []byte) []byte {
	b := binary.LittleEndian.AppendUint32(nil, id)
	b = binary.LittleEndian.AppendUint32(b, 0)
	for _, v := range []int32{x, y, hotX, hotY} {
		b = binary.LittleEndian.AppendUint32(b, uint32(v))
	}
	off := uint32(0)
	if bitmap != nil {
		off = metaCursorSize
	}
	b = binary.LittleEndian.AppendUint32(b, off)
	return append(b, bitmap...)
}

func bitmapMeta(format, w, h uint32, stride int32, pixels []byte) []byte {
	b := binary.LittleEndian.AppendUint32(nil, format)
	b = binary.LittleEndian.AppendUint32(b, w)
	b = binary.LittleEndian.AppendUint32(b, h)
	b = binary.LittleEndian.AppendUint32(b, uint32(stride))
	off := uint32(metaBitmapSize)
	if pixels == nil {
		off = 0
	}
	b = binary.LittleEndian.AppendUint32(b, off)
	return append(b, pixels...)
}

func TestParseCursor(t *testing.T) {
	if c, ok := parseCursor(cursorMeta(0, 5, 5, 0, 0, nil)); !ok || c.Visible {
		t.Errorf("an id of 0 parses as %+v, %v", c, ok)
	}
	if c, ok := parseCursor(cursorMeta(1, -3, 7, 0, 0, nil)); !ok || !c.Visible || c.X != -3 || c.Y != 7 || c.Bitmap != nil {
		t.Errorf("a moved cursor parses as %+v", c)
	}
	pix := bytes.Repeat([]byte{1, 2, 3, 4}, 6)
	c, ok := parseCursor(cursorMeta(1, 10, 20, 2, 1, bitmapMeta(FormatRGBA, 2, 3, 8, pix)))
	if !ok || c.Bitmap == nil || c.Bitmap.Width != 2 || c.Bitmap.Height != 3 || c.Bitmap.HotX != 2 || c.Bitmap.HotY != 1 || !bytes.Equal(c.Bitmap.Pixels, pix) {
		t.Errorf("a cursor with a bitmap parses as %+v %+v", c, c.Bitmap)
	}
	// An empty bitmap hides the cursor; one overrunning the metadata too.
	for _, m := range [][]byte{
		cursorMeta(1, 0, 0, 0, 0, bitmapMeta(FormatRGBA, 0, 0, 0, []byte{})),
		cursorMeta(1, 0, 0, 0, 0, bitmapMeta(FormatRGBA, 64, 64, 256, pix)),
	} {
		if c, ok := parseCursor(m); !ok || c.Bitmap == nil || c.Bitmap.Width != 0 {
			t.Errorf("a cursor without pixels parses as %+v %+v", c, c.Bitmap)
		}
	}
	if _, ok := parseCursor(make([]byte, 10)); ok {
		t.Error("short metadata parsed")
	}
}
