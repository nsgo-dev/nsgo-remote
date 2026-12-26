package wire

// The privacy screen's messages. A client sends PrivacyScreen only to a
// server that announced CapPrivacyScreen, which answers each with a
// PrivacyScreenState and sends another when the state changes by itself. They
// are numbered apart from the others, after the picture's.
const (
	TypePrivacyScreen Type = 57 + iota
	TypePrivacyScreenState
)

// CapPrivacyScreen says the server takes PrivacyScreen, though its system may
// have none to show.
const CapPrivacyScreen Capabilities = 1 << 16

// PrivacyScreen asks the server to cover its own displays, or to show them
// again.
type PrivacyScreen struct{ On bool }

// PrivacyState is where the server's privacy screen stands.
type PrivacyState uint8

const (
	PrivacyOff PrivacyState = iota
	PrivacyOn
	// PrivacyLifted is off because somebody at the server lifted it.
	PrivacyLifted
	// PrivacyUnavailable is off because the server could not put or keep it
	// up.
	PrivacyUnavailable
)

// PrivacyScreenState is the privacy screen's state, and why it is
// unavailable when the server knows.
type PrivacyScreenState struct {
	State  PrivacyState
	Reason string
}

func (*PrivacyScreen) Type() Type      { return TypePrivacyScreen }
func (*PrivacyScreenState) Type() Type { return TypePrivacyScreenState }

func (m *PrivacyScreen) appendTo(b []byte) []byte { return appendBool(b, m.On) }
func (m *PrivacyScreen) decode(d *decoder)        { m.On = d.bool() }

func (m *PrivacyScreenState) appendTo(b []byte) []byte {
	return appendString(append(b, byte(m.State)), m.Reason)
}

func (m *PrivacyScreenState) decode(d *decoder) {
	m.State = PrivacyState(d.byte())
	m.Reason = d.string()
}
