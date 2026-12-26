//go:build !windows && !android && !ios

package control

import "context"

func (d MAKCDriver) injectText(ctx context.Context, s string) error {
	return d.Client.Keyboard.TypeText(ctx, s)
}
