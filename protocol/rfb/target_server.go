package rfb

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"fmt"
	"io"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/protocol/rfb/internal/wire"
)

// VNCPrincipal identifies a host-configured account via ordinary VNCAuth.
// Standard VNC has no username field: distinct, non-equivalent passwords
// select identities. Target is optional, and may specify one child of an
// authorized App group. No password or target identifier is sent as a
// proprietary extension. Use encrypted authenticated transport.
type VNCPrincipal struct {
	Identity, Password string
	Target             desktop.TargetRef
}

type TargetServer struct {
	cfg        ServerConfig
	router     desktop.TargetConnector
	principals []VNCPrincipal
	slots      chan struct{}
}

func NewTargetServer(router desktop.TargetConnector, cfg ServerConfig, accounts []VNCPrincipal) (*TargetServer, error) {
	// A multi-target server must have explicit VNCAuth authority; no None
	// downgrade and no ambiguous single-password alternative.
	if router == nil || cfg.AllowNone || cfg.VNCPassword != "" || len(accounts) == 0 || len(accounts) > 64 {
		return nil, ErrSecurity
	}
	seenNames := make(map[string]bool)
	seenKeys := make(map[[16]byte]bool)
	for _, a := range accounts {
		if a.Identity == "" || seenNames[a.Identity] || !validVNCPassword(a.Password) || !a.Target.Empty() && !a.Target.Valid() {
			return nil, ErrSecurity
		}
		// DES parity bits do not distinguish all VNC password strings.
		// Reject equivalent challenge keys before accepting any connection.
		key, e := vncResponse(a.Password, [16]byte{})
		if e != nil || seenKeys[key] {
			return nil, ErrSecurity
		}
		seenNames[a.Identity] = true
		seenKeys[key] = true
	}
	if cfg.MaxViewers <= 0 {
		cfg.MaxViewers = 8
	}
	if cfg.MaxViewers > 64 {
		return nil, ErrSecurity
	}
	if cfg.HandshakeTimeout <= 0 {
		cfg.HandshakeTimeout = 10 * time.Second
	}
	// Target scope never grants system clipboard or display resize.
	cfg.AllowClipboard = false
	cfg.AllowResize = false
	return &TargetServer{cfg: cfg, router: router, principals: append([]VNCPrincipal(nil), accounts...), slots: make(chan struct{}, cfg.MaxViewers)}, nil
}

// ServeConn authenticates before opening any capture. Each accepted
// connection has a host-authorized target and independent encoding state;
// the common TargetRouter enforces control leases across protocol adapters.
func (s *TargetServer) ServeConn(parent context.Context, conn io.ReadWriteCloser) error {
	if conn == nil {
		return fmt.Errorf("rfb: nil connection")
	}
	defer conn.Close()
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	if e := ctx.Err(); e != nil {
		return e
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	default:
		return fmt.Errorf("rfb: viewer limit reached")
	}
	timer := time.AfterFunc(s.cfg.HandshakeTimeout, func() { _ = conn.Close() })
	defer timer.Stop()
	a, e := s.authenticate(conn)
	if e != nil {
		return e
	}
	openCtx, cancelOpen := context.WithTimeout(ctx, s.cfg.HandshakeTimeout)
	binding, e := s.router.BindAuthenticated(openCtx, a.Identity, a.Target)
	cancelOpen()
	if e != nil {
		return e
	}
	defer binding.Close()
	meta, e := binding.CurrentTarget(ctx)
	if e != nil {
		return e
	}
	cfg := s.cfg
	cfg.ReadOnly = cfg.ReadOnly || !binding.AllowInput() || !(meta.Input.Pointer || meta.Input.Keys || meta.Input.PhysicalKeys || meta.Input.Text)
	cfg.AllowTypeText = cfg.AllowTypeText && binding.AllowInput() && meta.Input.Text
	timer.Stop()
	return NewServer(binding, cfg).serveConn(ctx, conn, true)
}

func (s *TargetServer) authenticate(conn io.ReadWriter) (VNCPrincipal, error) {
	var zero VNCPrincipal
	if err := wire.Write(conn, []byte(version38)); err != nil {
		return zero, err
	}
	v, e := version(conn, false)
	if e != nil {
		return zero, e
	}
	if v == 3 {
		var b [4]byte
		wire.Put32(b[:], uint32(securityVNCAuth))
		if e = wire.Write(conn, b[:]); e != nil {
			return zero, e
		}
	} else {
		if e = wire.Write(conn, []byte{1, securityVNCAuth}); e != nil {
			return zero, e
		}
		var selected [1]byte
		if e = wire.Read(conn, selected[:]); e != nil {
			return zero, e
		}
		if selected[0] != securityVNCAuth {
			return zero, ErrSecurity
		}
	}
	var challenge, actual [16]byte
	if _, e = rand.Read(challenge[:]); e != nil {
		return zero, e
	}
	if e = wire.Write(conn, challenge[:]); e != nil {
		return zero, e
	}
	if e = wire.Read(conn, actual[:]); e != nil {
		return zero, e
	}
	match, count := 0, 0
	for i, a := range s.principals {
		expected, e := vncResponse(a.Password, challenge)
		if e != nil {
			return zero, e
		}
		ok := subtle.ConstantTimeCompare(expected[:], actual[:])
		match = subtle.ConstantTimeSelect(ok, i, match)
		count += ok
	}
	if count != 1 {
		if e = wire.Write(conn, []byte{0, 0, 0, 1}); e != nil {
			return zero, e
		}
		if v == 8 {
			if e = wire.WriteString(conn, "Authentication failed", s.cfg.Limits.normalized().MaxText); e != nil {
				return zero, e
			}
		}
		return zero, ErrAuthentication
	}
	if e = wire.Write(conn, []byte{0, 0, 0, 0}); e != nil {
		return zero, e
	}
	return s.principals[match], nil
}
