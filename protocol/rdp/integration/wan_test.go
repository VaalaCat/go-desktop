package integration_test

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/testlink/wan"
	"github.com/VaalaCat/go-desktop/protocol/rdp/client"
	"github.com/VaalaCat/go-desktop/protocol/rdp/server"
	yard "github.com/tailscale/yardparty/rdp"
)

func TestRDPWANVisibleFeedback(t *testing.T) {
	if os.Getenv("GO_DESKTOP_WAN") != "1" {
		t.Skip("opt-in WAN matrix")
	}
	for _, scenario := range wan.Matrix() {
		t.Run(scenario.Name(), func(t *testing.T) {
			t.Parallel()
			func() {
				wan.Run(t, scenario, func(ctx context.Context, d *memory.Desktop, n *wan.Network) (wan.Peer, error) {
					a, b := n.Pair()
					tlsCfg, pin := cert(t)
					s, e := server.NewServer(server.ServerConfig{TLSConfig: tlsCfg, Authorize: func(context.Context, *yard.ConnInfo) error { return nil }, Open: func(context.Context, *yard.ConnInfo) (desktop.Desktop, error) { return d, nil }, AllowInput: true, FrameInterval: 50 * time.Millisecond})
					if e != nil {
						return wan.Peer{}, e
					}
					done := make(chan error, 1)
					go func() { done <- s.ServeConn(ctx, a) }()
					c, e := client.Connect(ctx, b, client.ClientConfig{Username: "fixture", Password: "test-only", CertificateFingerprint: pin, Width: wan.Width, Height: wan.Height, Timeout: 10 * time.Second})
					if e != nil {
						return wan.Peer{}, e
					}
					return wan.Peer{AllowPointerPrelude: true, Next: func(context.Context) (*frame.Buffer, error) {
						f, e := c.ReadFrame(250 * time.Millisecond)
						if errors.Is(e, client.ErrNoUpdate) {
							return nil, wan.NoFrame
						}
						return f.Buffer, e
					}, Input: func(_ context.Context, ev desktop.Event) error { return c.SendInput(ev) }, Close: func() { c.Close(); a.Close(); <-done }}, nil
				})
			}()
		})
	}
}
