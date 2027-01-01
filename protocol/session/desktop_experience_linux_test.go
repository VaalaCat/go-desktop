//go:build linux && !android

package session

import (
	"context"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/testlink/gtkdesk"
	"net"
	"testing"
)

// Actual isolated GTK interaction through the negotiated GDS1 stream.
func TestOwnedGTKDesktopInteraction(t *testing.T) {
	gtkdesk.Run(t, "gds1", func(ctx context.Context, d desktop.Desktop, a, b net.Conn) (gtkdesk.Peer, error) {
		done := make(chan error, 1)
		go func() {
			done <- NewServer(d, ServerConfig{TrustedStream: true, AllowInput: true, AllowJPEG: true, Hybrid: &AdaptiveVideoPolicy{}, Pacing: &PacingPolicy{}}).ServeConn(ctx, a)
		}()
		c, e := Connect(ctx, b, ClientConfig{TrustedStream: true, Requested: FeatureFrames | FeatureHybridVisual | FeatureVisualRaster | FeatureRetainedExact | FeatureInput, BorrowFrameBuffers: true})
		if e != nil {
			a.Close()
			<-done
			return gtkdesk.Peer{}, e
		}
		var canvas *frame.Buffer
		return gtkdesk.Peer{Input: c.Input, Close: func() { c.Close(); a.Close(); <-done }, Next: func(ctx context.Context) (*frame.Buffer, error) {
			for {
				v, e := c.NextVisual(ctx)
				if e != nil {
					return nil, e
				}
				switch v.Mode {
				case VisualLossless:
					canvas = v.Frame.Buffer.Clone()
				case VisualRaster:
					if canvas == nil {
						return nil, ErrProtocol
					}
					for _, tile := range v.Raster.Rects {
						img, e := tile.Decode()
						if e != nil {
							return nil, e
						}
						for y := 0; y < tile.Rect.Dy(); y++ {
							row := canvas.Row(tile.Rect.Min.Y+y, tile.Rect.Min.X, tile.Rect.Dx())
							for x := 0; x < tile.Rect.Dx(); x++ {
								r, g, b, _ := img.At(x, y).RGBA()
								row[4*x], row[4*x+1], row[4*x+2], row[4*x+3] = byte(b>>8), byte(g>>8), byte(r>>8), 255
							}
						}
					}
				default:
					continue
				}
				return canvas, nil
			}
		}}, nil
	})
}
