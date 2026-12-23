package rfb

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/nsgo-dev/nsgo-remote/server"
)

const (
	// DefaultLoopbackAddress is macOS Screen Sharing's local RFB listener.
	DefaultLoopbackAddress = "127.0.0.1:5900"

	lockPollInterval = 200 * time.Millisecond
)

var (
	// ErrScreenSharingUnavailable reports that macOS is locked and local Screen
	// Sharing (127.0.0.1:5900) is not reachable.
	ErrScreenSharingUnavailable = errors.New("capture: macOS is locked and Screen Sharing is not reachable on 127.0.0.1:5900; " +
		"enable Screen Sharing in System Settings > General > Sharing > Screen Sharing")

	// ErrUnlocked reports that the host screen unlocked while waiting to
	// connect or authenticate over loopback RFB.
	ErrUnlocked = errors.New("rfb: screen unlocked")
)

// BridgeConfig configures a lock-screen RFB Bridge.
type BridgeConfig struct {
	// Address is the local RFB address; empty defaults to 127.0.0.1:5900.
	Address string
	// IsLocked reports whether the host screen is currently locked.
	IsLocked func() bool
	// Dial, when set, replaces net.DialContext for testing.
	Dial func(ctx context.Context, addr string) (net.Conn, error)
	// PollInterval overrides how often auth waits check IsLocked; 0 uses default.
	PollInterval time.Duration
}

// Bridge coordinates a loopback RFB session shared across capture, input, and
// cursor while macOS is locked, automatically tearing down and wiping
// credentials on unlock or session end.
type Bridge struct {
	cfg BridgeConfig

	mu       sync.Mutex
	client   *Client
	authReq  server.AuthRequester
	credUser string
	credPass string
	hasCred  bool
	credNeed bool
	stateCh  chan struct{}
}

// NewBridge returns a Bridge configured by cfg.
func NewBridge(cfg BridgeConfig) *Bridge {
	if cfg.Address == "" {
		cfg.Address = DefaultLoopbackAddress
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = lockPollInterval
	}
	return &Bridge{
		cfg:     cfg,
		stateCh: make(chan struct{}),
	}
}

// IsLocked reports whether the host screen is currently locked.
func (b *Bridge) IsLocked() bool {
	if b.cfg.IsLocked == nil {
		return false
	}
	return b.cfg.IsLocked()
}

// SetAuthRequester installs or clears the active session's credential
// requester. Passing nil indicates the session ended, which also tears down
// any active RFB connection and wipes cached credentials.
func (b *Bridge) SetAuthRequester(fn server.AuthRequester) {
	b.mu.Lock()
	b.authReq = fn
	b.mu.Unlock()
	if fn == nil {
		b.Deactivate()
	}
}

// Client returns the active RFB client while locked, or nil when unlocked.
func (b *Bridge) Client() *Client {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.client
}

// StateChanged returns a channel closed the next time the bridge activates or
// deactivates an RFB client.
func (b *Bridge) StateChanged() <-chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.stateCh
}

// EnsureConnected returns the active loopback RFB client, dialing and
// authenticating if needed. It retries with an error message when credentials
// are rejected, returns ErrUnlocked if the screen unlocks before connecting,
// and returns ErrScreenSharingUnavailable if 127.0.0.1:5900 is unreachable.
func (b *Bridge) EnsureConnected(ctx context.Context) (*Client, error) {
	if c := b.Client(); c != nil {
		return c, nil
	}
	if !b.IsLocked() {
		return nil, ErrUnlocked
	}

	var lastErrMsg string
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !b.IsLocked() {
			return nil, ErrUnlocked
		}

		// Cancel dial/auth promptly if the user unlocks the Mac locally.
		waitCtx, cancelWait := context.WithCancel(ctx)
		unlocked := make(chan struct{})
		go func() {
			t := time.NewTicker(b.cfg.PollInterval)
			defer t.Stop()
			for {
				select {
				case <-waitCtx.Done():
					return
				case <-t.C:
					if !b.IsLocked() {
						close(unlocked)
						cancelWait()
						return
					}
				}
			}
		}()

		conn, err := b.dial(waitCtx)
		if err != nil {
			cancelWait()
			select {
			case <-unlocked:
				return nil, ErrUnlocked
			default:
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, fmt.Errorf("%w (%v)", ErrScreenSharingUnavailable, err)
		}

		var (
			usedUser, usedPass string
			usedNeedUser       bool
			usedCred           bool
		)
		cli, err := DialConn(waitCtx, conn, func(authCtx context.Context, ch AuthChallenge) (string, string, error) {
			if attempt == 0 {
				b.mu.Lock()
				has, need, u, p := b.hasCred, b.credNeed, b.credUser, b.credPass
				b.mu.Unlock()
				if has && need == ch.NeedUsername {
					usedUser, usedPass, usedNeedUser, usedCred = u, p, ch.NeedUsername, true
					return u, p, nil
				}
			}
			b.mu.Lock()
			req := b.authReq
			b.mu.Unlock()
			if req == nil {
				return "", "", ErrAuthCanceled
			}
			u, p, rerr := req(authCtx, server.AuthRequest{
				NeedUsername: ch.NeedUsername,
				Message:      lastErrMsg,
			})
			if rerr != nil {
				return "", "", rerr
			}
			if u == "" && p == "" {
				return "", "", ErrAuthCanceled
			}
			usedUser, usedPass, usedNeedUser, usedCred = u, p, ch.NeedUsername, true
			return u, p, nil
		})
		cancelWait()

		if err != nil {
			_ = conn.Close()
			select {
			case <-unlocked:
				return nil, ErrUnlocked
			default:
			}
			if errors.Is(err, ErrAuthFailed) {
				b.clearCredentials()
				lastErrMsg = "Authentication failed. Check your credentials and try again."
				continue
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, err
		}

		// If the screen unlocked right as handshake finished, tear down cleanly.
		if !b.IsLocked() {
			_ = cli.Close()
			b.clearCredentials()
			return nil, ErrUnlocked
		}

		b.mu.Lock()
		old := b.client
		b.client = cli
		if usedCred {
			b.credUser = usedUser
			b.credPass = usedPass
			b.credNeed = usedNeedUser
			b.hasCred = true
		}
		b.notifyLocked()
		b.mu.Unlock()
		if old != nil {
			_ = old.Close()
		}
		return cli, nil
	}
}

// DisconnectClient closes the current RFB connection without clearing cached
// locked-session credentials, used when reconnecting while still locked.
func (b *Bridge) DisconnectClient() {
	b.mu.Lock()
	cli := b.client
	b.client = nil
	if cli != nil {
		b.notifyLocked()
	}
	b.mu.Unlock()
	if cli != nil {
		_ = cli.Close()
	}
}

// Deactivate closes any active RFB connection and clears all in-memory
// credentials (called on unlock or session end).
func (b *Bridge) Deactivate() {
	b.mu.Lock()
	cli := b.client
	b.client = nil
	b.credUser = ""
	b.credPass = ""
	b.hasCred = false
	b.credNeed = false
	b.notifyLocked()
	b.mu.Unlock()
	if cli != nil {
		_ = cli.Close()
	}
}

func (b *Bridge) clearCredentials() {
	b.mu.Lock()
	b.credUser = ""
	b.credPass = ""
	b.hasCred = false
	b.credNeed = false
	b.mu.Unlock()
}

func (b *Bridge) notifyLocked() {
	close(b.stateCh)
	b.stateCh = make(chan struct{})
}

func (b *Bridge) dial(ctx context.Context) (net.Conn, error) {
	if b.cfg.Dial != nil {
		return b.cfg.Dial(ctx, b.cfg.Address)
	}
	d := net.Dialer{Timeout: 3 * time.Second}
	return d.DialContext(ctx, "tcp", b.cfg.Address)
}
