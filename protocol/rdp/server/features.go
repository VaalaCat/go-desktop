package server

import yard "github.com/tailscale/yardparty/rdp"

// Yardparty advertises channels by testing the concrete Desktop's method set.
// Embedding only interfaces actually available for this session keeps missing,
// disabled and unauthorized features out of capability negotiation.
func sessionFeatures(base yard.Desktop, clip yard.Clipboard, resize yard.Resizer, ptr yard.PointerSource) yard.Desktop {
	switch {
	case clip != nil && resize != nil && ptr != nil:
		return &struct {
			yard.Desktop
			yard.Clipboard
			yard.Resizer
			yard.PointerSource
		}{base, clip, resize, ptr}
	case clip != nil && resize != nil:
		return &struct {
			yard.Desktop
			yard.Clipboard
			yard.Resizer
		}{base, clip, resize}
	case clip != nil && ptr != nil:
		return &struct {
			yard.Desktop
			yard.Clipboard
			yard.PointerSource
		}{base, clip, ptr}
	case resize != nil && ptr != nil:
		return &struct {
			yard.Desktop
			yard.Resizer
			yard.PointerSource
		}{base, resize, ptr}
	case clip != nil:
		return &struct {
			yard.Desktop
			yard.Clipboard
		}{base, clip}
	case resize != nil:
		return &struct {
			yard.Desktop
			yard.Resizer
		}{base, resize}
	case ptr != nil:
		return &struct {
			yard.Desktop
			yard.PointerSource
		}{base, ptr}
	default:
		return base
	}
}
