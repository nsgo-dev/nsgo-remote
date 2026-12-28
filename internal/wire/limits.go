package wire

// TypeLimits is what the server cannot do for its sessions, which it tells a
// client that announced CapLimits. It is numbered after SaveData's.
const TypeLimits Type = 60

// CapLimits, from a client, takes Limits.
const CapLimits Capabilities = 1 << 18

// Limits says what of a session has no effect at the server: its input, and
// its view's size on the display shown. The server sends it as a session
// starts where there is one, and whenever they change.
type Limits struct{ NoInput, NoResize bool }

func (*Limits) Type() Type { return TypeLimits }

func (m *Limits) appendTo(b []byte) []byte { return appendBool(appendBool(b, m.NoInput), m.NoResize) }
func (m *Limits) decode(d *decoder)        { m.NoInput, m.NoResize = d.bool(), d.bool() }
