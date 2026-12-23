package main

import (
	"crypto/rand"
	"encoding/hex"
	"net"
	"slices"
	"strconv"
	"strings"

	"github.com/nsgo-dev/nsgo-remote/client"
	"github.com/nsgo-dev/nsgo/core"
)

// defaultPort is the port a server listens on unless its user changes it.
const defaultPort = "47100"

// Connection is a saved connection: a name, the IP address and port it
// dials as one address, which way its clipboard goes, the codec it forces,
// empty for the best both ends have, whether it plays the server's sound,
// and whether it connects read-only.
type Connection struct {
	ID        string               `json:"id"`
	Name      string               `json:"name"`
	Address   string               `json:"address"`
	Clipboard client.ClipboardMode `json:"clipboard,omitempty"`
	Codec     string               `json:"codec,omitempty"`
	NoSound   bool                 `json:"noSound,omitempty"`
	ReadOnly  bool                 `json:"readOnly,omitempty"`
}

// Host and Port are the address's parts.
func (c Connection) Host() string { h, _, _ := net.SplitHostPort(c.Address); return h }
func (c Connection) Port() string { _, p, _ := net.SplitHostPort(c.Address); return p }

// Valid reports whether c has a name and an address with a host and a
// port.
func (c Connection) Valid() bool {
	return strings.TrimSpace(c.Name) != "" && validAddress(c.Address)
}

// validAddress reports whether address has a host and a port number.
func validAddress(address string) bool {
	host, port, err := net.SplitHostPort(address)
	if err != nil || host == "" {
		return false
	}
	n, err := strconv.Atoi(port)
	return err == nil && n > 0 && n < 1<<16
}

// joinAddress is host and port as one address, port the default when
// empty.
func joinAddress(host, port string) string {
	host, port = strings.TrimSpace(host), strings.TrimSpace(port)
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if port == "" {
		port = defaultPort
	}
	return net.JoinHostPort(host, port)
}

// Connections are the saved connections, in the order they were added.
type Connections struct{ p *core.Persisted[[]Connection] }

func newConnections(cx *core.Scope) Connections {
	return Connections{core.NewPersisted(cx, "connections", []Connection(nil), core.PersistOptions{})}
}

// All returns the connections, tracked, without those an earlier version
// saved as commands, which have no address.
func (cs Connections) All() []Connection {
	return slices.DeleteFunc(slices.Clone(cs.p.Get()), func(c Connection) bool { return c.Address == "" })
}

// Save adds c, or replaces the connection with its ID.
func (cs Connections) Save(c Connection) {
	c.Name, c.Address = strings.TrimSpace(c.Name), strings.TrimSpace(c.Address)
	if c.ID == "" {
		c.ID = newID()
	}
	cs.p.Update(func(all []Connection) []Connection {
		all = slices.DeleteFunc(slices.Clone(all), func(o Connection) bool { return o.Address == "" })
		if i := slices.IndexFunc(all, func(o Connection) bool { return o.ID == c.ID }); i >= 0 {
			all[i] = c
			return all
		}
		return append(all, c)
	})
}

// Delete removes the connection with id.
func (cs Connections) Delete(id string) {
	cs.p.Update(func(all []Connection) []Connection {
		return slices.DeleteFunc(slices.Clone(all), func(o Connection) bool { return o.ID == id })
	})
}

func newID() string {
	b := make([]byte, 8)
	rand.Read(b)
	return hex.EncodeToString(b)
}
