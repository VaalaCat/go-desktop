//go:build !darwin && !windows && !android && !ios

package control

import (
	"context"
	"github.com/VaalaCat/go-desktop/desktop"
)

func (d MAKCDriver) Physical(context.Context, desktop.KeyUsage, bool) error {
	return desktop.ErrUnsupportedInput
}
