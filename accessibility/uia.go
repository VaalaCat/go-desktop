package accessibility

import "context"

// UIAOptions selects exactly one existing native HWND and its expected
// owning process. No desktop/window enumeration or process lookup by name.
type UIAOptions struct {
	Enable       bool
	AllowActions bool
	HWND         uintptr
	PID          uint32
	Limits       Limits
}

// OpenUIA opens a scoped Windows UI Automation COM session.
func OpenUIA(ctx context.Context, o UIAOptions) (Session, error) {
	if !o.Enable || o.HWND == 0 || o.PID == 0 {
		return nil, ErrPermission
	}
	l, err := o.Limits.normalize()
	if err != nil {
		return nil, err
	}
	o.Limits = l
	return openUIA(ctx, o)
}
