//go:build !windows

package accessibility

import "context"

func openUIA(context.Context, UIAOptions) (Session, error) { return nil, ErrUnsupported }
