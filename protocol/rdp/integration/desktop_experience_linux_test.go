//go:build linux && !android

package integration_test

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/testlink/gtkdesk"
	"github.com/VaalaCat/go-desktop/protocol/rdp/client"
	"github.com/VaalaCat/go-desktop/protocol/rdp/server"
)

func TestOwnedGTKDesktopInteraction(t *testing.T) {
	gtkdesk.Run(t, "rdp-auto", func(ctx context.Context, d desktop.Desktop, a, b net.Conn) (gtkdesk.Peer, error) {
		tlsCfg, pin := cert(t)
		s, e := server.NewServer(server.ServerConfig{TLSConfig: tlsCfg, Authorize: func(context.Context, *server.ConnInfo) error { return nil }, Open: func(context.Context, *server.ConnInfo) (desktop.Desktop, error) { return d, nil }, AllowInput: true})
		if e != nil {
			return gtkdesk.Peer{}, e
		}
		done := make(chan error, 1)
		go func() { done <- s.ServeConn(ctx, a) }()
		c, e := client.Connect(ctx, b, client.ClientConfig{Username: "fixture", Password: "test-only", CertificateFingerprint: pin, Width: 800, Height: 600})
		if e != nil {
			a.Close()
			<-done
			return gtkdesk.Peer{}, e
		}
		return gtkdesk.Peer{Input: func(_ context.Context, ev desktop.Event) error { return c.SendInput(ev) }, Close: func() { c.Close(); a.Close(); <-done }, Next: func(ctx context.Context) (*frame.Buffer, error) {
			for ctx.Err() == nil {
				f, e := c.ReadFrame(100 * time.Millisecond)
				if errors.Is(e, client.ErrNoUpdate) {
					continue
				}
				return f.Buffer, e
			}
			return nil, ctx.Err()
		}}, nil
	})
}
