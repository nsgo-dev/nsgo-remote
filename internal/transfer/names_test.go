package transfer

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestCandidate(t *testing.T) {
	for _, c := range []struct {
		name string
		dir  bool
		n    int
		want string
	}{
		{"a.txt", false, 1, "a.txt"},
		{"a.txt", false, 2, "a (2).txt"},
		{"archive.tar.gz", false, 3, "archive.tar (3).gz"},
		{".bashrc", false, 2, ".bashrc (2)"},
		{"v1.2", true, 2, "v1.2 (2)"},
		{"README", false, 2, "README (2)"},
	} {
		if got := candidate(c.name, c.dir, c.n); got != c.want {
			t.Errorf("candidate(%q, %v, %d) = %q, want %q", c.name, c.dir, c.n, got, c.want)
		}
	}
}

func TestCreateUnique(t *testing.T) {
	dir := t.TempDir()
	for _, want := range []string{"a.txt", "a (2).txt", "a (3).txt"} {
		path, f, err := createUnique(dir, "a.txt", false, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		f.Close()
		if filepath.Base(path) != want {
			t.Errorf("created %s, want %s", filepath.Base(path), want)
		}
	}
	os.WriteFile(filepath.Join(dir, "d"), nil, 0o644)
	if path, _, err := createUnique(dir, "d", true, 0); err != nil || filepath.Base(path) != "d (2)" {
		t.Errorf("a folder beside a file named d: %s, %v", path, err)
	}
}

func TestSplitPath(t *testing.T) {
	for _, bad := range []string{"", "..", "a/../b", "/a", "a//b", "./a", "a/\x00"} {
		if _, err := splitPath(bad, false); err == nil {
			t.Errorf("splitPath(%q) passed", bad)
		}
	}
	if got, err := splitPath("dir/a:b?.txt", true); err != nil || !slices.Equal(got, []string{"dir", "a_b_.txt"}) {
		t.Errorf("a name Windows forbids: %v, %v", got, err)
	}
	if got, _ := splitPath("con.txt/x. ", true); !slices.Equal(got, []string{"_con.txt", "x"}) {
		t.Errorf("reserved and trailing: %v", got)
	}
	if _, err := splitPath(`a\..`, false); err != nil {
		t.Errorf("a backslash in a name off Windows: %v", err)
	}
	if _, err := splitPath("...", true); err == nil {
		t.Error("a name of dots passed on Windows")
	}
}

func TestUniqueTops(t *testing.T) {
	got := uniqueTops([]string{"a", "A", "b.txt", "b.txt"}, []bool{true, true, false, false})
	if !slices.Equal(got, []string{"a", "A (2)", "b.txt", "b (2).txt"}) {
		t.Errorf("uniqueTops = %v", got)
	}
}
