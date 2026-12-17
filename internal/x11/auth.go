//go:build linux

package x11

import (
	"encoding/binary"
	"os"
	"path/filepath"
)

// Xauthority's address families.
const (
	familyLocal = 256
	familyWild  = 65535
)

const cookieName = "MIT-MAGIC-COOKIE-1"

// cookieFor returns the MIT-MAGIC-COOKIE-1 that XAUTHORITY, or else
// ~/.Xauthority, holds for local display number, or nothing for a server
// that asks for none.
func cookieFor(number string) (string, []byte) {
	path := os.Getenv("XAUTHORITY")
	if path == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", nil
		}
		path = filepath.Join(home, ".Xauthority")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", nil
	}
	host, _ := os.Hostname()
	return findCookie(data, host, number)
}

// findCookie returns the cookie of an Xauthority file's data for display
// number on host.
func findCookie(data []byte, host, number string) (string, []byte) {
	field := func() ([]byte, bool) {
		if len(data) < 2 {
			return nil, false
		}
		n := int(binary.BigEndian.Uint16(data))
		if len(data) < 2+n {
			return nil, false
		}
		f := data[2 : 2+n]
		data = data[2+n:]
		return f, true
	}
	for len(data) >= 2 {
		family := binary.BigEndian.Uint16(data)
		data = data[2:]
		addr, ok1 := field()
		num, ok2 := field()
		name, ok3 := field()
		cookie, ok4 := field()
		if !ok1 || !ok2 || !ok3 || !ok4 {
			break
		}
		if string(name) != cookieName {
			continue
		}
		if family != familyWild && (family != familyLocal || string(addr) != host) {
			continue
		}
		if len(num) == 0 || string(num) == number {
			return cookieName, cookie
		}
	}
	return "", nil
}
