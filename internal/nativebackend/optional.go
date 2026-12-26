package nativebackend

import (
	"context"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/desktop/engine"
)

// OptionalCapabilities drops only explicitly optional rights unsupported by
// the selected backend. Capture and input authorization are never relaxed.
func optionalCapabilities(ctx context.Context, source interface {
	Capabilities(context.Context) (desktop.Capabilities, error)
}, requested desktop.Capabilities) (desktop.Capabilities, error) {
	if !requested.Clipboard && !requested.Cursor && !requested.Resize {
		return requested, nil
	}
	caps, err := source.Capabilities(ctx)
	if err != nil {
		return desktop.Capabilities{}, err
	}
	requested.Clipboard = requested.Clipboard && caps.Clipboard
	requested.Cursor = requested.Cursor && caps.Cursor
	requested.Resize = requested.Resize && caps.Resize
	return requested, nil
}

// PrepareOptionalProvider drops unsupported settings before opening a source.
func PrepareOptionalProvider(ctx context.Context, enabled bool, requested desktop.Capabilities, makeProvider func(desktop.Capabilities) desktop.Provider) (desktop.Provider, error) {
	p := makeProvider(requested)
	if !enabled {
		return p, nil
	}
	actual, err := optionalCapabilities(ctx, p, requested)
	if err != nil {
		return nil, err
	}
	if actual != requested {
		return makeProvider(actual), nil
	}
	return p, nil
}

// ProbeOpenCapabilities checks the rights of a specific opened source, not
// merely the capabilities advertised by its provider before user consent.
func ProbeOpenCapabilities(ctx context.Context, source *engine.Session, requested desktop.Capabilities) desktop.Capabilities {
	if requested.Cursor {
		_, _, err := source.CursorSnapshot(ctx)
		requested.Cursor = err == nil
	}
	if requested.Clipboard {
		_, _, err := source.ClipboardSnapshot(ctx)
		requested.Clipboard = err == nil
	}
	if requested.Resize {
		caps, err := source.Capabilities(ctx)
		requested.Resize = err == nil && caps.Resize
	}
	return requested
}
