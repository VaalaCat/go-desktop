package session

import (
	"context"
	"io"

	"github.com/VaalaCat/go-desktop/desktop"
)

// ServeAuthenticatedTarget binds an already authenticated host identity to
// an authorized target before the Native Session handshake. The outer
// transport (SSH, TLS or trusted local IPC) owns authentication; this function
// does not treat a peer-supplied string as credentials. Each call owns an
// independent protocol instance and exact source binding. App groups may be
// resolved to a selected child; a group is never rendered as a full desktop.
func ServeAuthenticatedTarget(ctx context.Context, conn io.ReadWriteCloser, connector desktop.TargetConnector, identity string, requested desktop.TargetRef, cfg ServerConfig) error {
	return ServeAuthenticatedTargetLanes(ctx, Lanes{Control: conn}, connector, identity, requested, cfg)
}

// ServeAuthenticatedTargetLanes is the split-stream variant of the same
// authorized target binding. The caller authenticates and pairs both lanes.
func ServeAuthenticatedTargetLanes(ctx context.Context, lanes Lanes, connector desktop.TargetConnector, identity string, requested desktop.TargetRef, cfg ServerConfig) error {
	handedOff := false
	defer func() {
		if !handedOff {
			(&ownedLanes{Lanes: lanes}).close()
		}
	}()
	if lanes.Control == nil {
		return ErrProtocol
	}
	if !cfg.TrustedStream || connector == nil || identity == "" {
		return ErrUntrusted
	}
	b, e := connector.BindAuthenticated(ctx, identity, requested)
	if e != nil {
		return e
	}
	defer b.Close()
	meta, e := b.CurrentTarget(ctx)
	if e != nil {
		return e
	}
	// None of these extensions follows from an app/window grant. A host
	// needing separately authorized native clipboard or semantic operations
	// constructs its own custom source/server and grants them explicitly.
	cfg.AllowInput = cfg.AllowInput && b.AllowInput() && (meta.Input.Pointer || meta.Input.Keys || meta.Input.PhysicalKeys || meta.Input.Text)
	cfg.AllowClipboard = false
	cfg.AllowResize = false
	cfg.AllowDisplayManagement = false
	cfg.Displays = nil
	cfg.Files = nil
	cfg.Semantic = nil
	cfg.VirtualOutputs = nil
	cfg.AllowVirtualOutputManagement = false
	cfg.DisableCursor = true
	handedOff = true
	return NewServer(b, cfg).ServeLanes(ctx, lanes)
}
