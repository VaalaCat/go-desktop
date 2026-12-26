// Package rail implements bounded wire codecs for the RDP Remote Programs
// Virtual Channel Extension (MS-RDPERP). It does not launch applications or
// provide a complete RemoteApp session; policy and channel negotiation belong
// to the authenticated RDP adapter.
package rail

import (
	"encoding/binary"
	"errors"
	"fmt"
	"unicode/utf16"
	"unicode/utf8"
)

var (
	ErrMalformed   = errors.New("rail: malformed wire message")
	ErrUnsupported = errors.New("rail: unsupported wire message")
)

type Order uint16

const (
	Execute         Order = 0x0001
	Activate        Order = 0x0002
	SystemParameter Order = 0x0003
	SystemCommand   Order = 0x0004
	Handshake       Order = 0x0005
	WindowMove      Order = 0x0008
	ClientStatus    Order = 0x000b
	HandshakeEx     Order = 0x0013
	ExecuteResult   Order = 0x0080
)
const (
	CapabilityRemotePrograms uint16 = 0x0017
	CapabilityWindow         uint16 = 0x0018
	RemoteProgramsSupported  uint32 = 1
	HandshakeExSupported     uint32 = 0x80
	WindowLevelSupported     uint32 = 1
	WindowLevelSupportedEx   uint32 = 2
	InfoRail                 uint32 = 0x00008000
	HandshakeHidef           uint32 = 1
)

var le = binary.LittleEndian

func u16(b []byte, v uint16) []byte { return le.AppendUint16(b, v) }
func u32(b []byte, v uint32) []byte { return le.AppendUint32(b, v) }

// Capabilities describe explicitly negotiated protocol support. Other Remote
// Programs flags are deliberately not advertised by these wire primitives.
type Capabilities struct {
	RemotePrograms   uint32
	WindowLevel      uint32
	IconCaches       uint8
	IconCacheEntries uint16
}

func (c Capabilities) RemoteProgramsBody() []byte { return u32(nil, c.RemotePrograms) }
func (c Capabilities) WindowBody() []byte {
	return u16(append(u32(nil, c.WindowLevel), c.IconCaches), c.IconCacheEntries)
}
func (c *Capabilities) Parse(typ uint16, body []byte) error {
	switch typ {
	case CapabilityRemotePrograms:
		if len(body) != 4 {
			return ErrMalformed
		}
		c.RemotePrograms = le.Uint32(body)
	case CapabilityWindow:
		if len(body) != 7 || le.Uint32(body) > WindowLevelSupportedEx {
			return ErrMalformed
		}
		c.WindowLevel = le.Uint32(body)
		c.IconCaches = body[4]
		c.IconCacheEntries = le.Uint16(body[5:])
	default:
		return ErrUnsupported
	}
	return nil
}
func (c Capabilities) Enhanced() bool {
	return c.RemotePrograms&(RemoteProgramsSupported|HandshakeExSupported) == RemoteProgramsSupported|HandshakeExSupported && c.WindowLevel >= WindowLevelSupportedEx
}

// PDU is one complete RAIL virtual-channel message, excluding channel framing.
type PDU struct {
	Type Order
	Body []byte
}

func (p PDU) MarshalBinary() ([]byte, error) {
	if len(p.Body) > 65531 {
		return nil, ErrMalformed
	}
	return append(u16(u16(nil, uint16(p.Type)), uint16(len(p.Body)+4)), p.Body...), nil
}

// ParsePDU consumes one length-prefixed order, allowing a caller to iterate
// over an already bounded channel buffer.
func ParsePDU(b []byte) (PDU, []byte, error) {
	if len(b) < 4 {
		return PDU{}, nil, ErrMalformed
	}
	n := int(le.Uint16(b[2:]))
	if n < 4 || n > len(b) {
		return PDU{}, nil, ErrMalformed
	}
	return PDU{Order(le.Uint16(b)), b[4:n]}, b[n:], nil
}

// HandshakeMessage is a client/server Handshake or a server-only HandshakeEx.
type HandshakeMessage struct {
	Build    uint32
	Extended bool
	Flags    uint32
}

func (h HandshakeMessage) PDU() PDU {
	b := u32(nil, h.Build)
	if h.Extended {
		return PDU{HandshakeEx, u32(b, h.Flags)}
	}
	return PDU{Handshake, b}
}
func ParseHandshake(p PDU) (HandshakeMessage, error) {
	switch p.Type {
	case Handshake:
		if len(p.Body) == 4 {
			return HandshakeMessage{Build: le.Uint32(p.Body)}, nil
		}
	case HandshakeEx:
		if len(p.Body) == 8 {
			return HandshakeMessage{le.Uint32(p.Body), true, le.Uint32(p.Body[4:])}, nil
		}
	default:
		return HandshakeMessage{}, ErrUnsupported
	}
	return HandshakeMessage{}, ErrMalformed
}
func encodeString(s string, max int, required bool) ([]byte, error) {
	if !utf8.ValidString(s) || (required && len(s) == 0) {
		return nil, ErrMalformed
	}
	// Check a lower bound before allocation (UTF-16 byte length >= UTF-8
	// byte length / 2 for valid strings).
	if len(s) > max*2 {
		return nil, ErrMalformed
	}
	var b []byte
	for _, ch := range utf16.Encode([]rune(s)) {
		if ch == 0 {
			return nil, ErrMalformed
		}
		b = u16(b, ch)
	}
	if len(b) > max {
		return nil, ErrMalformed
	}
	return b, nil
}
func decodeString(b []byte, max int, required bool) (string, error) {
	if len(b)%2 != 0 || len(b) > max || (required && len(b) == 0) {
		return "", ErrMalformed
	}
	var rs []rune
	for len(b) > 0 {
		r := rune(le.Uint16(b))
		b = b[2:]
		if r == 0 {
			return "", ErrMalformed
		}
		if r >= 0xd800 && r <= 0xdbff {
			if len(b) < 2 {
				return "", ErrMalformed
			}
			r2 := rune(le.Uint16(b))
			b = b[2:]
			if r2 < 0xdc00 || r2 > 0xdfff {
				return "", ErrMalformed
			}
			r = utf16.DecodeRune(r, r2)
		} else if r >= 0xdc00 && r <= 0xdfff {
			return "", ErrMalformed
		}
		rs = append(rs, r)
	}
	return string(rs), nil
}

// ExecuteRequest is untrusted data. Never execute ExeOrFile or Arguments
// directly; the host must resolve an exact authorized application alias.
type ExecuteRequest struct {
	Flags                            uint16
	ExeOrFile, WorkingDir, Arguments string
}

func (e ExecuteRequest) PDU() (PDU, error) {
	a, err := encodeString(e.ExeOrFile, 520, true)
	if err != nil {
		return PDU{}, err
	}
	b, err := encodeString(e.WorkingDir, 520, false)
	if err != nil {
		return PDU{}, err
	}
	c, err := encodeString(e.Arguments, 16000, false)
	if err != nil {
		return PDU{}, err
	}
	p := u16(u16(u16(u16(nil, e.Flags), uint16(len(a))), uint16(len(b))), uint16(len(c)))
	p = append(p, a...)
	p = append(p, b...)
	p = append(p, c...)
	return PDU{Execute, p}, nil
}
func ParseExecute(p PDU) (ExecuteRequest, error) {
	if p.Type != Execute {
		return ExecuteRequest{}, ErrUnsupported
	}
	b := p.Body
	if len(b) < 8 {
		return ExecuteRequest{}, ErrMalformed
	}
	f := le.Uint16(b)
	a, n, c := int(le.Uint16(b[2:])), int(le.Uint16(b[4:])), int(le.Uint16(b[6:]))
	b = b[8:]
	if a+n+c != len(b) {
		return ExecuteRequest{}, ErrMalformed
	}
	exe, err := decodeString(b[:a], 520, true)
	if err != nil {
		return ExecuteRequest{}, err
	}
	wd, err := decodeString(b[a:a+n], 520, false)
	if err != nil {
		return ExecuteRequest{}, err
	}
	args, err := decodeString(b[a+n:], 16000, false)
	if err != nil {
		return ExecuteRequest{}, err
	}
	return ExecuteRequest{f, exe, wd, args}, nil
}

type ExecCode uint16

const (
	ExecOK            ExecCode = 0
	ExecHookNotLoaded ExecCode = 1
	ExecDecodeFailed  ExecCode = 2
	ExecNotAllowed    ExecCode = 3
	ExecFileNotFound  ExecCode = 5
	ExecFailed        ExecCode = 6
	ExecSessionLocked ExecCode = 7
)

func (e ExecCode) valid() bool { return e <= 3 || e >= 5 && e <= 7 }

type ExecuteResponse struct {
	Flags     uint16
	Result    ExecCode
	RawResult uint32
	ExeOrFile string
}

func (e ExecuteResponse) PDU() (PDU, error) {
	if !e.Result.valid() {
		return PDU{}, ErrMalformed
	}
	a, err := encodeString(e.ExeOrFile, 520, true)
	if err != nil {
		return PDU{}, err
	}
	b := u16(u16(u32(u16(u16(nil, e.Flags), uint16(e.Result)), e.RawResult), 0), uint16(len(a)))
	return PDU{ExecuteResult, append(b, a...)}, nil
}
func ParseExecuteResult(p PDU) (ExecuteResponse, error) {
	if p.Type != ExecuteResult {
		return ExecuteResponse{}, ErrUnsupported
	}
	b := p.Body
	if len(b) < 12 || int(le.Uint16(b[10:])) != len(b)-12 {
		return ExecuteResponse{}, ErrMalformed
	}
	res := ExecCode(le.Uint16(b[2:]))
	if !res.valid() {
		return ExecuteResponse{}, fmt.Errorf("%w: result %d", ErrUnsupported, res)
	}
	exe, err := decodeString(b[12:], 520, true)
	if err != nil {
		return ExecuteResponse{}, err
	}
	return ExecuteResponse{le.Uint16(b), res, le.Uint32(b[4:]), exe}, nil
}
