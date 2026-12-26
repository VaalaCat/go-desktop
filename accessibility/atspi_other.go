//go:build !linux

package accessibility

import "context"

func openATSPI(context.Context, ATSPIOptions) (Session, error) { return nil, ErrUnsupported }
