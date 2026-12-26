//go:build !darwin

package accessibility

import "context"

func openAX(context.Context, AXOptions) (Session, error) { return nil, ErrUnsupported }
