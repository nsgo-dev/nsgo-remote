package capture

import (
	"bytes"
	"testing"
)

func TestSwapRB(t *testing.T) {
	// Two pixels a row and a byte of padding past each.
	data := []byte{1, 2, 3, 4, 5, 6, 7, 8, 99, 9, 10, 11, 12, 13, 14, 15, 16, 99}
	swapRB(data, 2, 2, 9)
	want := []byte{3, 2, 1, 4, 7, 6, 5, 8, 99, 11, 10, 9, 12, 15, 14, 13, 16, 99}
	if !bytes.Equal(data, want) {
		t.Errorf("swapped to %v, want %v", data, want)
	}
}

func TestFlipRows(t *testing.T) {
	data := []byte{1, 1, 2, 2, 3, 3}
	flipRows(data, 3, 2)
	if want := []byte{3, 3, 2, 2, 1, 1}; !bytes.Equal(data, want) {
		t.Errorf("flipped to %v, want %v", data, want)
	}
}
