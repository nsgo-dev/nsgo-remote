package wire

// TypePreferSharp is how the client wants a link that falls behind treated,
// which a server takes only when it announced CapPreferSharp. It is numbered
// apart from the others, after the displays'.
const TypePreferSharp Type = 56

// CapPreferSharp says the server takes PreferSharp.
const CapPreferSharp Capabilities = 1 << 15

// PreferSharp asks the server to spend a link that falls behind on fewer
// pictures rather than on blurrier ones, or to stop doing so.
type PreferSharp struct{ On bool }

func (*PreferSharp) Type() Type { return TypePreferSharp }

func (m *PreferSharp) appendTo(b []byte) []byte { return appendBool(b, m.On) }
func (m *PreferSharp) decode(d *decoder)        { m.On = d.bool() }
