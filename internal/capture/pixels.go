package capture

// swapRB swaps the red and blue bytes of each 4-byte pixel, turning RGBA
// rows into BGRA in place.
func swapRB(data []byte, width, height, stride int) {
	for y := range height {
		row := data[y*stride : y*stride+width*4]
		for i := 0; i < len(row); i += 4 {
			row[i], row[i+2] = row[i+2], row[i]
		}
	}
}

// flipRows turns the picture upside down in place.
func flipRows(data []byte, height, stride int) {
	tmp := make([]byte, stride)
	for top, bottom := 0, height-1; top < bottom; top, bottom = top+1, bottom-1 {
		a := data[top*stride : (top+1)*stride]
		b := data[bottom*stride : (bottom+1)*stride]
		copy(tmp, a)
		copy(a, b)
		copy(b, tmp)
	}
}
