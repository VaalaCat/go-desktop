package rfb

import (
	"fmt"
	"image"
	"io"
	"strconv"
	"strings"

	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/rfb/internal/wire"
)

const version38 = "RFB 003.008\n"

func version(r io.Reader, serverBanner bool) (int, error) {
	var b [12]byte
	if e := wire.Read(r, b[:]); e != nil {
		return 0, e
	}
	s := string(b[:])
	if !strings.HasPrefix(s, "RFB 003.") || s[11] != '\n' {
		return 0, fmt.Errorf("rfb: unsupported version %q", s)
	}
	minor, e := strconv.Atoi(s[8:11])
	if e != nil {
		return 0, fmt.Errorf("rfb: bad version")
	}
	if serverBanner && minor == 889 {
		return 8, nil
	}
	switch minor {
	case 3, 7, 8:
		return minor, nil
	default:
		return 0, fmt.Errorf("rfb: unsupported version %q", s)
	}
}
func serverHandshake(conn io.ReadWriter, b frame.PixelReader, c ServerConfig, l Limits) error {
	return serverHandshakeSize(conn, b.Bounds().Size(), c, l)
}
func serverHandshakeSize(conn io.ReadWriter, size image.Point, c ServerConfig, l Limits) error {
	if err := wire.Write(conn, []byte(version38)); err != nil {
		return err
	}
	v, e := version(conn, false)
	if e != nil {
		return e
	}
	if e = serverSecurity(conn, v, c, l); e != nil {
		return e
	}
	return serverInitSize(conn, size, c, l)
}

func serverInitSize(conn io.ReadWriter, size image.Point, c ServerConfig, l Limits) error {
	var e error
	var shared [1]byte
	if e = wire.Read(conn, shared[:]); e != nil {
		return e
	}
	// P0 always isolates viewer state; shared flag does not evict other viewers.
	var h [20]byte
	wire.Put16(h[:], uint16(size.X))
	wire.Put16(h[2:], uint16(size.Y))
	p := DefaultPixelFormat().marshal()
	copy(h[4:], p[:])
	if e = wire.Write(conn, h[:]); e != nil {
		return e
	}
	return wire.WriteString(conn, c.Name, l.MaxText)
}

type ServerInfo struct {
	Width, Height int
	Name          string
	NaturalFormat PixelFormat
}

func clientHandshake(conn io.ReadWriter, l Limits, allow bool, password string) (ServerInfo, error) {
	var info ServerInfo
	if _, err := securityKind(allow, password); err != nil {
		return info, err
	}
	v, e := version(conn, true)
	if e != nil {
		return info, e
	}
	if e = wire.Write(conn, []byte(fmt.Sprintf("RFB 003.%03d\n", v))); e != nil {
		return info, e
	}
	if e = clientSecurity(conn, v, l, allow, password); e != nil {
		return info, e
	}
	if e = wire.Write(conn, []byte{1}); e != nil {
		return info, e
	}
	var h [20]byte
	if e = wire.Read(conn, h[:]); e != nil {
		return info, e
	}
	info.Width = int(wire.U16(h[:]))
	info.Height = int(wire.U16(h[2:]))
	info.NaturalFormat, e = parseFormat(h[4:])
	// ServerInit may advertise an indexed format. The client immediately
	// requests its own validated true-color format before reading pixels.
	natural := info.NaturalFormat
	indexed := !natural.TrueColor && (natural.BitsPerPixel == 8 || natural.BitsPerPixel == 16 || natural.BitsPerPixel == 32) &&
		natural.Depth != 0 && natural.Depth <= natural.BitsPerPixel
	if e != nil && !indexed {
		return info, e
	}
	info.Name, e = wire.String(conn, l.MaxText)
	return info, e
}
