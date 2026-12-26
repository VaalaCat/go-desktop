package accessibility

import "context"

// AT-SPIOptions explicitly identify one application or subtree. BusName is
// resolved to its unique D-Bus owner; ObjectPath must be caller-selected.
// No desktop registry enumeration or session bus autolaunch is performed.
type ATSPIOptions struct {
	Enable       bool
	AllowActions bool
	// AccessibilityBusAddress is the AT-SPI D-Bus address. When empty,
	// SessionBusAddress is used to call org.a11y.Bus.GetAddress.
	AccessibilityBusAddress string
	SessionBusAddress       string
	BusName                 string
	ObjectPath              string
	Limits                  Limits
}

// OpenATSPI opens a Linux accessibility session on a local Unix D-Bus socket.
// Other platforms report ErrUnsupported.
func OpenATSPI(ctx context.Context, options ATSPIOptions) (Session, error) {
	if !options.Enable {
		return nil, ErrPermission
	}
	limits, err := options.Limits.normalize()
	if err != nil {
		return nil, err
	}
	options.Limits = limits
	return openATSPI(ctx, options)
}
