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
	n := len(row)
	if n == 0 {
		return
	}
	_ = row[n-1]
	i := 0
	for ; i+32 <= n; i += 32 {
		v0 := binary.LittleEndian.Uint64(row[i:])
		v1 := binary.LittleEndian.Uint64(row[i+8:])
		v2 := binary.LittleEndian.Uint64(row[i+16:])
		v3 := binary.LittleEndian.Uint64(row[i+24:])
		binary.LittleEndian.PutUint64(row[i:], (v0&0xFF00FF00FF00FF00)|((v0&0x000000FF000000FF)<<16)|((v0&0x00FF000000FF0000)>>16))
		binary.LittleEndian.PutUint64(row[i+8:], (v1&0xFF00FF00FF00FF00)|((v1&0x000000FF000000FF)<<16)|((v1&0x00FF000000FF0000)>>16))
		binary.LittleEndian.PutUint64(row[i+16:], (v2&0xFF00FF00FF00FF00)|((v2&0x000000FF000000FF)<<16)|((v2&0x00FF000000FF0000)>>16))
		binary.LittleEndian.PutUint64(row[i+24:], (v3&0xFF00FF00FF00FF00)|((v3&0x000000FF000000FF)<<16)|((v3&0x00FF000000FF0000)>>16))
	}
	for ; i+8 <= n; i += 8 {
		v := binary.LittleEndian.Uint64(row[i:])
		binary.LittleEndian.PutUint64(row[i:], (v&0xFF00FF00FF00FF00)|((v&0x000000FF000000FF)<<16)|((v&0x00FF000000FF0000)>>16))
	}
	for ; i+4 <= n; i += 4 {
		row[i], row[i+2] = row[i+2], row[i]
	}
}

// flipRows turns the picture upside down in place.
func flipRows(data []byte, height, stride int) {
	if height <= 1 || stride <= 0 {
		return
	}
	for top, bottom := 0, height-1; top < bottom; top, bottom = top+1, bottom-1 {
		a := data[top*stride : (top+1)*stride]
		b := data[bottom*stride : (bottom+1)*stride]
		_ = a[stride-1]
		_ = b[stride-1]
		i := 0
		for ; i+32 <= stride; i += 32 {
			a0, b0 := binary.LittleEndian.Uint64(a[i:]), binary.LittleEndian.Uint64(b[i:])
			a1, b1 := binary.LittleEndian.Uint64(a[i+8:]), binary.LittleEndian.Uint64(b[i+8:])
			a2, b2 := binary.LittleEndian.Uint64(a[i+16:]), binary.LittleEndian.Uint64(b[i+16:])
			a3, b3 := binary.LittleEndian.Uint64(a[i+24:]), binary.LittleEndian.Uint64(b[i+24:])
			binary.LittleEndian.PutUint64(a[i:], b0)
			binary.LittleEndian.PutUint64(b[i:], a0)
			binary.LittleEndian.PutUint64(a[i+8:], b1)
			binary.LittleEndian.PutUint64(b[i+8:], a1)
			binary.LittleEndian.PutUint64(a[i+16:], b2)
			binary.LittleEndian.PutUint64(b[i+16:], a2)
			binary.LittleEndian.PutUint64(a[i+24:], b3)
			binary.LittleEndian.PutUint64(b[i+24:], a3)
		}
		for ; i+8 <= stride; i += 8 {
			a0, b0 := binary.LittleEndian.Uint64(a[i:]), binary.LittleEndian.Uint64(b[i:])
			binary.LittleEndian.PutUint64(a[i:], b0)
			binary.LittleEndian.PutUint64(b[i:], a0)
		}
		for ; i < stride; i++ {
			a[i], b[i] = b[i], a[i]
		}
	}
}
