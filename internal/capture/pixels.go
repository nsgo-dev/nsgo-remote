package capture

import "encoding/binary"

// SwapRB swaps the red and blue bytes of each 4-byte pixel, turning RGBA
// rows into BGRA in place.
func SwapRB(data []byte, width, height, stride int) {
	if width <= 0 || height <= 0 {
		return
	}
	rowBytes := width * 4
	if stride == rowBytes {
		swapRBRow(data[:height*rowBytes])
		return
	}
	for y := range height {
		swapRBRow(data[y*stride : y*stride+rowBytes])
	}
}

func swapRBRow(row []byte) {
	for len(row) >= 64 {
		_ = row[63]
		v0 := binary.LittleEndian.Uint64(row[0:])
		v1 := binary.LittleEndian.Uint64(row[8:])
		v2 := binary.LittleEndian.Uint64(row[16:])
		v3 := binary.LittleEndian.Uint64(row[24:])
		v4 := binary.LittleEndian.Uint64(row[32:])
		v5 := binary.LittleEndian.Uint64(row[40:])
		v6 := binary.LittleEndian.Uint64(row[48:])
		v7 := binary.LittleEndian.Uint64(row[56:])
		binary.LittleEndian.PutUint64(row[0:], (v0&0xFF00FF00FF00FF00)|((v0&0x000000FF000000FF)<<16)|((v0&0x00FF000000FF0000)>>16))
		binary.LittleEndian.PutUint64(row[8:], (v1&0xFF00FF00FF00FF00)|((v1&0x000000FF000000FF)<<16)|((v1&0x00FF000000FF0000)>>16))
		binary.LittleEndian.PutUint64(row[16:], (v2&0xFF00FF00FF00FF00)|((v2&0x000000FF000000FF)<<16)|((v2&0x00FF000000FF0000)>>16))
		binary.LittleEndian.PutUint64(row[24:], (v3&0xFF00FF00FF00FF00)|((v3&0x000000FF000000FF)<<16)|((v3&0x00FF000000FF0000)>>16))
		binary.LittleEndian.PutUint64(row[32:], (v4&0xFF00FF00FF00FF00)|((v4&0x000000FF000000FF)<<16)|((v4&0x00FF000000FF0000)>>16))
		binary.LittleEndian.PutUint64(row[40:], (v5&0xFF00FF00FF00FF00)|((v5&0x000000FF000000FF)<<16)|((v5&0x00FF000000FF0000)>>16))
		binary.LittleEndian.PutUint64(row[48:], (v6&0xFF00FF00FF00FF00)|((v6&0x000000FF000000FF)<<16)|((v6&0x00FF000000FF0000)>>16))
		binary.LittleEndian.PutUint64(row[56:], (v7&0xFF00FF00FF00FF00)|((v7&0x000000FF000000FF)<<16)|((v7&0x00FF000000FF0000)>>16))
		row = row[64:]
	}
	for len(row) >= 8 {
		v := binary.LittleEndian.Uint64(row)
		binary.LittleEndian.PutUint64(row, (v&0xFF00FF00FF00FF00)|((v&0x000000FF000000FF)<<16)|((v&0x00FF000000FF0000)>>16))
		row = row[8:]
	}
	if len(row) >= 4 {
		row[0], row[2] = row[2], row[0]
	}
}

// flipRows turns the picture upside down in place.
func flipRows(data []byte, height, stride int) {
	if height <= 1 || stride <= 0 {
		return
	}
	// Stack-allocated chunk buffer stays in L1 cache and lets Go's built-in
	// copy use SIMD memmove instead of scalar 8-byte swaps.
	var tmp [4096]byte
	for top, bottom := 0, height-1; top < bottom; top, bottom = top+1, bottom-1 {
		a := data[top*stride : (top+1)*stride]
		b := data[bottom*stride : (bottom+1)*stride]
		for off := 0; off < stride; off += len(tmp) {
			n := min(len(tmp), stride-off)
			copy(tmp[:n], a[off:off+n])
			copy(a[off:off+n], b[off:off+n])
			copy(b[off:off+n], tmp[:n])
		}
	}
}
