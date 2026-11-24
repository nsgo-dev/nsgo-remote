package main

import (
	"strings"
	"testing"
)

func TestUsage(t *testing.T) {
	for _, args := range [][]string{nil, {"help"}} {
		var out strings.Builder
		if code := run(args, &out); code != 2 {
			t.Errorf("run(%q) = %d, want 2", args, code)
		}
		if !strings.HasPrefix(out.String(), "usage: nsgo-remote") {
			t.Errorf("run(%q) printed %q, want the usage", args, out.String())
		}
	}
}
