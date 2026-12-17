//go:build linux

package x11

import (
	"encoding/binary"
	"testing"
)

func entry(family uint16, addr, number, name string, cookie []byte) []byte {
	b := binary.BigEndian.AppendUint16(nil, family)
	for _, f := range [][]byte{[]byte(addr), []byte(number), []byte(name), cookie} {
		b = binary.BigEndian.AppendUint16(b, uint16(len(f)))
		b = append(b, f...)
	}
	return b
}

func TestFindCookie(t *testing.T) {
	var file []byte
	file = append(file, entry(familyLocal, "other", "0", cookieName, []byte{1})...)
	file = append(file, entry(familyLocal, "box", "1", cookieName, []byte{2})...)
	file = append(file, entry(familyLocal, "box", "0", "XDM-AUTHORIZATION-1", []byte{3})...)
	file = append(file, entry(familyLocal, "box", "0", cookieName, []byte{4})...)
	file = append(file, entry(familyWild, "", "7", cookieName, []byte{5})...)
	for _, tc := range []struct {
		host, number string
		want         byte
	}{
		{"box", "0", 4}, {"box", "1", 2}, {"elsewhere", "7", 5}, {"box", "9", 0},
	} {
		name, cookie := findCookie(file, tc.host, tc.number)
		switch {
		case tc.want == 0 && (name != "" || cookie != nil):
			t.Errorf("%s:%s found %q %v, want none", tc.host, tc.number, name, cookie)
		case tc.want != 0 && (name != cookieName || len(cookie) != 1 || cookie[0] != tc.want):
			t.Errorf("%s:%s found %q %v, want cookie %d", tc.host, tc.number, name, cookie, tc.want)
		}
	}
	if name, _ := findCookie(file[:7], "box", "0"); name != "" {
		t.Errorf("a cut file found %q", name)
	}
}

func TestParseDisplay(t *testing.T) {
	for _, tc := range []struct {
		display, number string
		screen          int
		ok              bool
	}{
		{":0", "0", 0, true}, {":1.2", "1", 2, true}, {"unix:3", "3", 0, true},
		{"", "", 0, false}, {"host:0", "", 0, false}, {"localhost:10.0", "", 0, false},
		{":x", "", 0, false}, {"0", "", 0, false}, {"::1", "", 0, false},
	} {
		number, screen, err := parseDisplay(tc.display)
		if (err == nil) != tc.ok || tc.ok && (number != tc.number || screen != tc.screen) {
			t.Errorf("parseDisplay(%q) = %q, %d, %v", tc.display, number, screen, err)
		}
	}
}
