package main

import (
	"crypto/rand"
	"encoding/hex"
	"net"
	"slices"
	"strings"

	"github.com/nsgo-dev/nsgo/core"
)

// Kind is how a connection reaches its server.
type Kind string

const (
	// KindCommand runs a command whose standard input and output carry the
	// stream.
	KindCommand Kind = "command"
	// KindTCP dials a TCP address.
	KindTCP Kind = "tcp"
)

// Connection is a saved connection.
type Connection struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Kind    Kind   `json:"kind"`
	Command string `json:"command,omitempty"`
	Address string `json:"address,omitempty"`
}

// Target is the command or the address.
func (c Connection) Target() string {
	if c.Kind == KindTCP {
		return c.Address
	}
	return c.Command
}

// Valid reports whether c has a name and a command, or an address with a
// host and a port.
func (c Connection) Valid() bool {
	if strings.TrimSpace(c.Name) == "" {
		return false
	}
	if c.Kind == KindTCP {
		host, port, err := net.SplitHostPort(c.Address)
		return err == nil && host != "" && port != ""
	}
	return strings.TrimSpace(c.Command) != ""
}

// trimmed is c without the space around its fields, keeping only the
// field of its kind.
func (c Connection) trimmed() Connection {
	c.Name = strings.TrimSpace(c.Name)
	c.Command, c.Address = strings.TrimSpace(c.Command), strings.TrimSpace(c.Address)
	if c.Kind == KindTCP {
		c.Command = ""
	} else {
		c.Kind, c.Address = KindCommand, ""
	}
	return c
}

// Connections are the saved connections, in the order they were added.
type Connections struct{ p *core.Persisted[[]Connection] }

func newConnections(cx *core.Scope) Connections {
	return Connections{core.NewPersisted(cx, "connections", []Connection(nil), core.PersistOptions{})}
}

// All returns the connections, tracked.
func (cs Connections) All() []Connection { return cs.p.Get() }

// Save adds c, or replaces the connection with its ID.
func (cs Connections) Save(c Connection) {
	c = c.trimmed()
	if c.ID == "" {
		c.ID = newID()
	}
	cs.p.Update(func(all []Connection) []Connection {
		all = slices.Clone(all)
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
