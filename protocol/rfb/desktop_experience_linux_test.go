//go:build linux && !android

package rfb

import (
	"context"
	"net"
	"testing"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/testlink/gtkdesk"
)

func TestOwnedGTKDesktopInteraction(t *testing.T) {
	gtkdesk.Run(t, "vnc-tight-auto", func(ctx context.Context, d desktop.Desktop, a, b net.Conn) (gtkdesk.Peer, error) {
		done := make(chan error, 1)
		go func() { done <- NewServer(d, ServerConfig{AllowNone: true, AllowJPEG: true}).ServeConn(ctx, a) }()
		c, e := Connect(ctx, b, ClientConfig{AllowNone: true, PreferTight: true, JPEGQuality: 70, ContinuousUpdates: true})
		if e != nil {
			a.Close()
			<-done
			return gtkdesk.Peer{}, e
		}
		first := true
		return gtkdesk.Peer{Input: func(_ context.Context, ev desktop.Event) error { return c.SendInput(ev) }, Close: func() { c.Close(); a.Close(); <-done }, Next: func(_ context.Context) (*frame.Buffer, error) {
			_, active := c.ContinuousUpdates()
			if first || !active {
				if err := c.Request(c.framebufferBounds(), !first); err != nil {
					return nil, err
				}
				first = false
			}
			u, e := c.ReadUpdate()
			return u.Buffer, e
		}}, nil
	})
}
