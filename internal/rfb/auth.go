package rfb

import (
	"context"
	"crypto/aes"
	"crypto/des"
	"crypto/md5"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/big"
	"math/bits"
)

// RFB security types supported by this client.
const (
	SecNone    byte = 1  // None (no authentication)
	SecVNCAuth byte = 2  // VNC Authentication (DES challenge-response)
	SecAppleDH byte = 30 // Apple Remote Desktop Diffie-Hellman (username + password)
)

var (
	// ErrAuthFailed reports credentials rejected by the RFB server.
	ErrAuthFailed = errors.New("rfb: authentication failed")
	// ErrAuthCanceled reports that the caller canceled authentication.
	ErrAuthCanceled = errors.New("rfb: authentication canceled")
	// ErrUnsupportedSecurity reports that the server offered no supported
	// security type.
	ErrUnsupportedSecurity = errors.New("rfb: server offered no supported security type")
)

// AuthChallenge describes the credentials an RFB security handshake requires.
type AuthChallenge struct {
	NeedUsername bool
}

// AuthFunc obtains credentials for an RFB security handshake. Returning both
// username and password empty signals cancellation.
type AuthFunc func(ctx context.Context, ch AuthChallenge) (username, password string, err error)

// negotiateSecurity selects a supported security type, runs its handshake, and
// reads the RFB 3.8 SecurityResult.
func negotiateSecurity(ctx context.Context, rw io.ReadWriter, auth AuthFunc) error {
	var count [1]byte
	if _, err := io.ReadFull(rw, count[:]); err != nil {
		return fmt.Errorf("rfb: reading security type count: %w", err)
	}
	if count[0] == 0 {
		reason, _ := readReasonString(rw)
		if reason != "" {
			return fmt.Errorf("rfb: connection refused: %s", reason)
		}
		return errors.New("rfb: server offered no security types")
	}
	types := make([]byte, count[0])
	if _, err := io.ReadFull(rw, types); err != nil {
		return fmt.Errorf("rfb: reading security types: %w", err)
	}

	chosen, ok := chooseSecurityType(types)
	if !ok {
		return fmt.Errorf("%w (offered %v)", ErrUnsupportedSecurity, types)
	}
	if _, err := rw.Write([]byte{chosen}); err != nil {
		return fmt.Errorf("rfb: writing security type %d: %w", chosen, err)
	}

	switch chosen {
	case SecNone:
		// No handshake payload before SecurityResult in RFB 3.8.
	case SecVNCAuth:
		if err := authVNC(ctx, rw, auth); err != nil {
			return err
		}
	case SecAppleDH:
		if err := authAppleDH(ctx, rw, auth); err != nil {
			return err
		}
	}

	return readSecurityResult(rw)
}

func chooseSecurityType(offered []byte) (byte, bool) {
	has := func(t byte) bool {
		for _, v := range offered {
			if v == t {
				return true
			}
		}
		return false
	}
	for _, pref := range []byte{SecNone, SecAppleDH, SecVNCAuth} {
		if has(pref) {
			return pref, true
		}
	}
	return 0, false
}

// authVNC performs standard RFB Security Type 2 (bit-reversed DES ECB over a
// 16-byte server challenge).
func authVNC(ctx context.Context, rw io.ReadWriter, auth AuthFunc) error {
	var challenge [16]byte
	if _, err := io.ReadFull(rw, challenge[:]); err != nil {
		return fmt.Errorf("rfb: reading VNC challenge: %w", err)
	}
	if auth == nil {
		return ErrAuthCanceled
	}
	user, pass, err := auth(ctx, AuthChallenge{NeedUsername: false})
	if err != nil {
		return err
	}
	if user == "" && pass == "" {
		return ErrAuthCanceled
	}
	resp := vncDESResponse(challenge, pass)
	if _, err := rw.Write(resp[:]); err != nil {
		return fmt.Errorf("rfb: writing VNC auth response: %w", err)
	}
	return nil
}

func vncDESResponse(challenge [16]byte, password string) [16]byte {
	var key [8]byte
	for i := 0; i < len(key) && i < len(password); i++ {
		key[i] = bits.Reverse8(password[i])
	}
	defer clear(key[:])

	block, _ := des.NewCipher(key[:])
	var resp [16]byte
	block.Encrypt(resp[0:8], challenge[0:8])
	block.Encrypt(resp[8:16], challenge[8:16])
	return resp
}

// authAppleDH performs RFB Security Type 30 (Apple Remote Desktop
// Diffie-Hellman + MD5 + AES-128-ECB over 64-byte username and 64-byte
// password blocks).
func authAppleDH(ctx context.Context, rw io.ReadWriter, auth AuthFunc) error {
	var hdr [4]byte
	if _, err := io.ReadFull(rw, hdr[:]); err != nil {
		return fmt.Errorf("rfb: reading Apple DH header: %w", err)
	}
	generator := binary.BigEndian.Uint16(hdr[0:2])
	keyLen := int(binary.BigEndian.Uint16(hdr[2:4]))
	if keyLen == 0 || keyLen > 1024 {
		return fmt.Errorf("rfb: invalid Apple DH key length %d", keyLen)
	}
	primeBytes := make([]byte, keyLen)
	if _, err := io.ReadFull(rw, primeBytes); err != nil {
		return fmt.Errorf("rfb: reading Apple DH prime: %w", err)
	}
	serverPubBytes := make([]byte, keyLen)
	if _, err := io.ReadFull(rw, serverPubBytes); err != nil {
		return fmt.Errorf("rfb: reading Apple DH server key: %w", err)
	}
	if auth == nil {
		return ErrAuthCanceled
	}
	user, pass, err := auth(ctx, AuthChallenge{NeedUsername: true})
	if err != nil {
		return err
	}
	if user == "" && pass == "" {
		return ErrAuthCanceled
	}

	payload, err := buildAppleDHResponse(generator, keyLen, primeBytes, serverPubBytes, user, pass)
	if err != nil {
		return err
	}
	if _, err := rw.Write(payload); err != nil {
		return fmt.Errorf("rfb: writing Apple DH response: %w", err)
	}
	return nil
}

func buildAppleDHResponse(generator uint16, keyLen int, primeBytes, serverPubBytes []byte, username, password string) ([]byte, error) {
	p := new(big.Int).SetBytes(primeBytes)
	if p.Cmp(big.NewInt(3)) <= 0 {
		return nil, errors.New("rfb: invalid Apple DH prime")
	}
	g := big.NewInt(int64(generator))
	serverPub := new(big.Int).SetBytes(serverPubBytes)

	// Pick random private exponent a in [2, p-2].
	maxPriv := new(big.Int).Sub(p, big.NewInt(3))
	priv, err := rand.Int(rand.Reader, maxPriv)
	if err != nil {
		return nil, fmt.Errorf("rfb: generating Apple DH key: %w", err)
	}
	priv.Add(priv, big.NewInt(2))

	clientPub := new(big.Int).Exp(g, priv, p)
	shared := new(big.Int).Exp(serverPub, priv, p)

	clientPubBytes := make([]byte, keyLen)
	clientPub.FillBytes(clientPubBytes)

	sharedBytes := make([]byte, keyLen)
	shared.FillBytes(sharedBytes)
	defer clear(sharedBytes)

	aesKey := md5.Sum(sharedBytes)
	defer clear(aesKey[:])

	var plain [128]byte
	defer clear(plain[:])
	if _, err := rand.Read(plain[:]); err != nil {
		return nil, fmt.Errorf("rfb: generating Apple DH padding: %w", err)
	}
	copyNullPadded(plain[0:64], username)
	copyNullPadded(plain[64:128], password)

	block, err := aes.NewCipher(aesKey[:])
	if err != nil {
		return nil, err
	}
	out := make([]byte, 128+keyLen)
	for off := 0; off < 128; off += aes.BlockSize {
		block.Encrypt(out[off:off+aes.BlockSize], plain[off:off+aes.BlockSize])
	}
	copy(out[128:], clientPubBytes)
	return out, nil
}

func copyNullPadded(dst []byte, s string) {
	n := min(len(s), len(dst)-1)
	copy(dst[:n], s)
	dst[n] = 0
}

func readSecurityResult(r io.Reader) error {
	var code uint32
	if err := binary.Read(r, binary.BigEndian, &code); err != nil {
		return fmt.Errorf("rfb: reading security result: %w", err)
	}
	if code == 0 {
		return nil
	}
	reason, _ := readReasonString(r)
	if reason != "" {
		return fmt.Errorf("%w: %s", ErrAuthFailed, reason)
	}
	return ErrAuthFailed
}

func readReasonString(r io.Reader) (string, error) {
	var n uint32
	if err := binary.Read(r, binary.BigEndian, &n); err != nil {
		return "", err
	}
	if n == 0 || n > 4096 {
		return "", nil
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return "", err
	}
	return string(buf), nil
}
