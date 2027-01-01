package integration_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/internal/testlink/interaction"
	"github.com/VaalaCat/go-desktop/protocol/rdp/client"
	"github.com/VaalaCat/go-desktop/protocol/rdp/server"
	yard "github.com/tailscale/yardparty/rdp"
)

func TestRDPWeakLinkVisibleInteraction(t *testing.T) {
	if os.Getenv("GO_DESKTOP_INTERACTION") != "1" {
		t.Skip("opt-in visible feedback benchmark")
	}
	for _, mode := range []string{"rdp-bitmap", "rdp-gfx", "rdp-auto"} {
		gfx := mode != "rdp-bitmap"
		exact := mode == "rdp-gfx"
		t.Run(mode, func(t *testing.T) {
			interaction.Run(t, mode, func(ctx context.Context, d *memory.Desktop, a, b net.Conn) (interaction.Peer, error) {
				tlsCfg, pin := cert(t)
				s, e := server.NewServer(server.ServerConfig{TLSConfig: tlsCfg, Authorize: func(_ context.Context, ci *yard.ConnInfo) error {
					if ci.User != "fixture" || ci.Password != "test-only" {
						return fmt.Errorf("fixture authorization")
					}
					return nil
				}, Open: func(context.Context, *yard.ConnInfo) (desktop.Desktop, error) { return d, nil }, AllowInput: true, LosslessGFX: exact, FrameInterval: 50 * time.Millisecond})
				if e != nil {
					return interaction.Peer{}, e
				}
				done := make(chan error, 1)
				go func() { done <- s.ServeConn(ctx, a) }()
				c, e := client.Connect(ctx, b, client.ClientConfig{Username: "fixture", Password: "test-only", CertificateFingerprint: pin, Width: interaction.Width, Height: interaction.Height, DisableGFX: !gfx, Timeout: 10 * time.Second})
				if e != nil {
					a.Close()
					return interaction.Peer{}, e
				}
				return interaction.Peer{Receive: func(context.Context) (interaction.Picture, error) {
					f, e := c.ReadFrame(250 * time.Millisecond)
					if errors.Is(e, client.ErrNoUpdate) {
						return interaction.Picture{}, interaction.ErrNoPicture
					}
					label := "exact"
					if mode == "rdp-auto" {
						label = "adaptive"
					}
					return interaction.Picture{Pixels: f.Buffer, Mode: label}, e
				}, Send: func(_ context.Context, ev desktop.Event) error { return c.SendInput(ev) }, Close: func() { c.Close(); a.Close(); <-done }}, nil
			})
		})
	}
}
