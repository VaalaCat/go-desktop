package desktop

import "context"

// VirtualOutput is an existing, platform-classified virtual output which
// is connected to the current interactive desktop environment. An output
// may be disabled. ID identifies the platform target and is not a capture
// display ID; CaptureDisplayID is populated only for an enabled, unique
// capturable display. Both identifiers may change after reconfiguration.
type VirtualOutput struct {
	ID, Name         string
	Enabled          bool
	CaptureDisplayID string
}

// VirtualOutputManager manages existing virtual outputs, not driver
// installation, monitor creation, independent desktops or session lifetimes.
// Mutations must be explicitly authorized by the provider owner. The caller
// must re-enumerate after any topology change or unconfirmed operation.
type VirtualOutputManager interface {
	VirtualOutputs(context.Context) ([]VirtualOutput, error)
	SetVirtualOutputEnabled(context.Context, string, bool) error
}
