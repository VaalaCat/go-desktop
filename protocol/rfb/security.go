package rfb

import (
	"crypto/des"
	"crypto/rand"
	"crypto/subtle"
	"fmt"
	"io"
	"math/bits"
	"strings"

	"github.com/VaalaCat/go-desktop/protocol/rfb/internal/wire"
)

const (
	securityNone    byte = 1
	securityVNCAuth byte = 2
)

// VNCAuth is the legacy RFB security type 2. It authenticates a password
// using a random 16-byte challenge and two DES blocks with reversed key bits.
// It provides no transport encryption or server identity. Use an encrypted,
// authenticated outer transport for remote access. Reject >8 bytes rather
// than silently truncating a stronger-looking password.
func validVNCPassword(p string) bool { return len(p) > 0 && len(p) <= 8 && !strings.ContainsRune(p, 0) }
func securityKind(allow bool, password string) (byte, error) {
	if password != "" {
		if !validVNCPassword(password) {
			return 0, fmt.Errorf("%w: VNC password must be 1..8 non-NUL bytes", ErrSecurity)
		}
		return securityVNCAuth, nil
	}
	if allow {
		return securityNone, nil
	}
	return 0, ErrSecurity
}
func vncResponse(password string, challenge [16]byte) (out [16]byte, err error) {
	var key [8]byte
	for i := 0; i < len(password); i++ {
		key[i] = bits.Reverse8(password[i])
	}
	// DES may be disabled in FIPS-only runtimes. Fail closed.
	block, err := des.NewCipher(key[:])
	if err != nil {
		return out, ErrSecurity
	}
	block.Encrypt(out[:8], challenge[:8])
	block.Encrypt(out[8:], challenge[8:])
	return out, nil
}
func serverSecurity(conn io.ReadWriter, v int, c ServerConfig, l Limits) error {
	kind, err := securityKind(c.AllowNone, c.VNCPassword)
	if err != nil {
		return err
	}
	if v == 3 {
		var b [4]byte
		wire.Put32(b[:], uint32(kind))
		if err = wire.Write(conn, b[:]); err != nil {
			return err
		}
	} else {
		if err = wire.Write(conn, []byte{1, kind}); err != nil {
			return err
		}
		var selected [1]byte
		if err = wire.Read(conn, selected[:]); err != nil {
			return err
		}
		if selected[0] != kind {
			return ErrSecurity
		}
	}
	if kind == securityVNCAuth {
		var challenge, actual [16]byte
		if _, err = rand.Read(challenge[:]); err != nil {
			return err
		}
		if err = wire.Write(conn, challenge[:]); err != nil {
			return err
		}
		if err = wire.Read(conn, actual[:]); err != nil {
			return err
		}
		expected, err := vncResponse(c.VNCPassword, challenge)
		if err != nil {
			return err
		}
		if subtle.ConstantTimeCompare(actual[:], expected[:]) != 1 {
			if err = wire.Write(conn, []byte{0, 0, 0, 1}); err != nil {
				return err
			}
			if v == 8 {
				if err = wire.WriteString(conn, "Authentication failed", l.MaxText); err != nil {
					return err
				}
			}
			return ErrAuthentication
		}
	}
	// VNCAuth always has SecurityResult; None has it only in RFB 3.8.
	if kind == securityVNCAuth || v == 8 {
		return wire.Write(conn, []byte{0, 0, 0, 0})
	}
	return nil
}
func clientSecurity(conn io.ReadWriter, v int, l Limits, allow bool, password string) error {
	want, err := securityKind(allow, password)
	if err != nil {
		return err
	}
	if v == 3 {
		var sec [4]byte
		if err = wire.Read(conn, sec[:]); err != nil {
			return err
		}
		kind := wire.U32(sec[:])
		if kind == 0 {
			_, err = wire.String(conn, l.MaxText)
			if err != nil {
				return err
			}
			return ErrSecurity
		}
		if kind != uint32(want) {
			return ErrSecurity
		}
	} else {
		var count [1]byte
		if err = wire.Read(conn, count[:]); err != nil {
			return err
		}
		if count[0] == 0 {
			_, err = wire.String(conn, l.MaxText)
			if err != nil {
				return err
			}
			return ErrSecurity
		}
		kinds := make([]byte, int(count[0]))
		if err = wire.Read(conn, kinds); err != nil {
			return err
		}
		found := false
		for _, k := range kinds {
			if k == want {
				found = true
				break
			}
		}
		if !found {
			return ErrSecurity
		}
		if err = wire.Write(conn, []byte{want}); err != nil {
			return err
		}
	}
	if want == securityVNCAuth {
		var challenge [16]byte
		if err = wire.Read(conn, challenge[:]); err != nil {
			return err
		}
		response, err := vncResponse(password, challenge)
		if err != nil {
			return err
		}
		if err = wire.Write(conn, response[:]); err != nil {
			return err
		}
	}
	if want == securityVNCAuth || v == 8 {
		var result [4]byte
		if err = wire.Read(conn, result[:]); err != nil {
			return err
		}
		if wire.U32(result[:]) != 0 {
			if v == 8 {
				if _, err = wire.String(conn, l.MaxText); err != nil {
					return err
				}
			}
			return ErrAuthentication
		}
	}
	return nil
}
