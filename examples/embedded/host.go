// Package embedded is an application-side example, not another desktop SDK.
// It demonstrates sharing one explicitly opened capture between local
// automation and a renderer, without a VNC/RDP/Session encode-decode hop.
package embedded

import (
	"context"
	"fmt"
	"image"

	godesktop "github.com/VaalaCat/go-desktop"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
)

// Host owns one persistent SDK session. The caller selects the provider,
// display and permissions via normal SDK options. No input/clipboard option
// is inferred from the presence of an automation or UI consumer.
type Host struct{ session *godesktop.Session }

func Open(ctx context.Context, opts ...godesktop.Option) (*Host, error) {
	s, err := godesktop.Open(ctx, opts...)
	if err != nil {
		return nil, err
	}
	caps, err := s.Capabilities(ctx)
	if err != nil || !caps.Capture {
		_ = s.Close()
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("embedded: source does not report capture capability")
	}
	return &Host{session: s}, nil
}
func (h *Host) Close() error { return h.session.Close() }
func (h *Host) Capabilities(ctx context.Context) (desktop.Capabilities, error) {
	return h.session.Capabilities(ctx)
}

// Screenshot returns a caller-owned standard image; encode PNG/JPEG only
// if a downstream API actually needs the compressed bytes.
func (h *Host) Screenshot(ctx context.Context) (*image.NRGBA, error) {
	return h.session.Screenshot(ctx)
}

// NextPixels subscribes to observed changes. It does not request a new OS
// capture, busy poll, or itself convert or clone BGRA pixels. A provider
// may still need to produce CPU pixels (e.g. native GPU readback).
// The returned immutable Snapshot must be closed. Keep after in this API's
// sequence domain, starting at 0; never substitute a protocol sequence.
func (h *Host) NextPixels(ctx context.Context, after uint64) (frame.Snapshot, error) {
	return h.session.WaitSnapshot(ctx, after, godesktop.SnapshotCPU)
}

// ReadView supplies a read-only attachment to a renderer or protocol server.
// Close it when that consumer finishes. Host remains the owner, so the
// capture may continue serving screenshot or other views.
func (h *Host) ReadView() (desktop.Desktop, error) { return h.session.Attach(false) }

// These small wrappers are useful if an application exposes its own
// input/clipboard RPC methods. Query the live provider capability, not GOOS,
// and propagate SDK/OS permission errors. The caller must explicitly opt in.
func (h *Host) TypeText(ctx context.Context, text string) error {
	c, err := h.Capabilities(ctx)
	if err != nil {
		return err
	}
	if !c.Input || !c.TextInput {
		return desktop.ErrUnsupportedInput
	}
	return h.session.TypeText(ctx, text)
}
func (h *Host) Click(ctx context.Context, p image.Point, button godesktop.Button) error {
	c, err := h.Capabilities(ctx)
	if err != nil {
		return err
	}
	if !c.Input {
		return desktop.ErrUnsupportedInput
	}
	return h.session.Click(ctx, p.X, p.Y, button)
}
func (h *Host) Clipboard(ctx context.Context) (desktop.ClipboardContent, error) {
	c, err := h.Capabilities(ctx)
	if err != nil {
		return desktop.ClipboardContent{}, err
	}
	if !c.Clipboard {
		return desktop.ClipboardContent{}, desktop.ErrUnsupportedClipboard
	}
	return h.session.Clipboard(ctx)
}
func (h *Host) SetClipboard(ctx context.Context, c desktop.ClipboardContent) error {
	caps, err := h.Capabilities(ctx)
	if err != nil {
		return err
	}
	if !caps.Clipboard {
		return desktop.ErrUnsupportedClipboard
	}
	return h.session.SetClipboard(ctx, c)
}
