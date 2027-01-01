package session

import (
	"context"
	"image"
	"net"
	"os"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/testlink/interaction"
	"github.com/VaalaCat/go-desktop/protocol/rfb"
)

// TestWeakLinkVisibleInteraction measures the time to see actual typed
// glyphs while another area continually moves on a persistent 1 Mbps link.
func TestWeakLinkVisibleInteraction(t *testing.T) {
	if os.Getenv("GO_DESKTOP_INTERACTION") != "1" {
		t.Skip("opt-in visible feedback benchmark")
	}
	modes := []string{"pull", "hybrid-jpeg", "hybrid-auto", "hybrid-low-latency", "rfb", "rfb-tight", "rfb-jpeg"}
	if mode := os.Getenv("GO_DESKTOP_INTERACTION_MODE"); mode != "" {
		modes = []string{mode}
	}
	for _, mode := range modes {
		t.Run(mode, func(t *testing.T) {
			interaction.Run(t, mode, func(ctx context.Context, d *memory.Desktop, a, b net.Conn) (interaction.Peer, error) {
				done := make(chan error, 1)
				if mode == "rfb" || mode == "rfb-tight" || mode == "rfb-jpeg" {
					allowJPEG := mode == "rfb-jpeg"
					quality := 0
					if allowJPEG {
						quality = 50
					}
					go func() {
						done <- rfb.NewServer(d, rfb.ServerConfig{AllowNone: true, AllowJPEG: allowJPEG}).ServeConn(ctx, a)
					}()
					c, e := rfb.Connect(ctx, b, rfb.ClientConfig{AllowNone: true, PreferTight: mode != "rfb", JPEGQuality: quality})
					if e != nil {
						a.Close()
						return interaction.Peer{}, e
					}
					bounds := image.Rect(0, 0, interaction.Width, interaction.Height)
					incremental := false
					return interaction.Peer{Receive: func(context.Context) (interaction.Picture, error) {
						if e := c.Request(bounds, incremental); e != nil {
							return interaction.Picture{}, e
						}
						incremental = true
						u, e := c.ReadUpdate()
						kind := "exact"
						if allowJPEG {
							kind = "mixed"
						}
						return interaction.Picture{Pixels: u.Buffer, Mode: kind}, e
					}, Send: func(_ context.Context, event desktop.Event) error { return c.SendInput(event) }, Close: func() { c.Close(); a.Close(); <-done }}, nil
				}
				cfg := ServerConfig{TrustedStream: true, AllowInput: true, VideoFPS: 20}
				features := FeatureFrames | FeatureInput
				if mode == "hybrid-jpeg" || mode == "hybrid-auto" || mode == "hybrid-low-latency" {
					cfg.Hybrid = &AdaptiveVideoPolicy{}
					cfg.AllowJPEG = true
					cfg.Pacing = &PacingPolicy{DisablePictureLatency: mode == "hybrid-jpeg"}
					if os.Getenv("GO_DESKTOP_INTERACTION_TRACE") == "1" {
						cfg.Pacing.OnSample = func(s PacingSample) {
							t.Logf("picture %dB write=%v budget=%d q=%d", s.PayloadBytes, s.WriteTime, s.JPEGEntryBytes, s.JPEGQuality)
						}
					}
					if mode == "hybrid-low-latency" {
						cfg.Pacing.TargetPictureLatency = 120 * time.Millisecond
					}
					features |= FeatureHybridVisual | FeatureRetainedExact | FeatureVisualRaster
				}
				go func() { done <- NewServer(d, cfg).ServeConn(ctx, a) }()
				c, e := Connect(ctx, b, ClientConfig{TrustedStream: true, Requested: features, BorrowFrameBuffers: true})
				if e != nil {
					a.Close()
					return interaction.Peer{}, e
				}
				var canvas *frame.Buffer
				return interaction.Peer{Receive: func(ctx context.Context) (interaction.Picture, error) {
					v, e := c.NextVisual(ctx)
					if e != nil {
						return interaction.Picture{}, e
					}
					kind := "exact"
					switch v.Mode {
					case VisualLossless:
						if canvas == nil {
							canvas = v.Frame.Buffer.Clone()
						} else {
							copy(canvas.Pix, v.Frame.Buffer.Pix)
						}
					case VisualRaster:
						kind = "jpeg"
						for _, r := range v.Raster.Rects {
							img, e := r.Decode()
							if e != nil {
								return interaction.Picture{}, e
							}
							for y := 0; y < r.Rect.Dy(); y++ {
								row := canvas.Row(r.Rect.Min.Y+y, r.Rect.Min.X, r.Rect.Dx())
								for x := 0; x < r.Rect.Dx(); x++ {
									rr, gg, bb, _ := img.At(x, y).RGBA()
									row[x*4], row[x*4+1], row[x*4+2], row[x*4+3] = byte(bb>>8), byte(gg>>8), byte(rr>>8), 255
								}
							}
						}
					default:
						return interaction.Picture{}, ErrProtocol
					}
					return interaction.Picture{Pixels: canvas, Sequence: v.Sequence(), Mode: kind}, nil
				}, Send: c.Input, Close: func() { c.Close(); a.Close(); <-done }}, nil
			})
		})
	}
}
