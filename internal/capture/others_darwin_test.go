package capture

import (
	"slices"
	"testing"
)

func TestOtherCovers(t *testing.T) {
	windows := []window{
		{id: 9, pid: 2, level: CoverLevel, title: CoverTitle},
		{id: 4, pid: 3, level: CoverLevel, title: CoverTitle},
		{id: 5, pid: 1, level: CoverLevel, title: CoverTitle}, // our own, which Exclude knows
		{id: 6, pid: 2, level: 0, title: CoverTitle},
		{id: 7, pid: 2, level: CoverLevel, title: "a screen saver"},
		{id: 8, pid: 2, level: CoverLevel},
	}
	if got := otherCovers(windows, 1); !slices.Equal(got, []uint32{4, 9}) {
		t.Errorf("otherCovers = %v, want the covers of processes 2 and 3", got)
	}
	if got := otherCovers(nil, 1); len(got) != 0 {
		t.Errorf("otherCovers of nothing = %v", got)
	}
}
