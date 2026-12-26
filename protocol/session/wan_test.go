package session

import (
	"context"
	"fmt"
	"image"
	"net"
	"os"
	"testing"
	"testing/synctest"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/testlink/wan"
	"github.com/VaalaCat/go-desktop/protocol/rfb"
)

func TestWANVisibleFeedback(t *testing.T) {
	if os.Getenv("GO_DESKTOP_WAN") != "1" {
		t.Skip("opt-in WAN matrix")
	}
	for _, mode := range []string{"session-single", "session-lanes2", "session-lanes8", "rfb-pull", "rfb-continuous"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			for _, s := range wan.Matrix() {
				t.Run(s.Name(), func(t *testing.T) {
					t.Parallel()
					func() {
						wan.Run(t, s, func(ctx context.Context, d *memory.Desktop, n *wan.Network) (wan.Peer, error) {
							a, b := n.Pair()
							done := make(chan error, 1)
							if mode == "rfb-pull" || mode == "rfb-continuous" {
								continuous := mode == "rfb-continuous"
								go func() {
									done <- rfb.NewServer(d, rfb.ServerConfig{AllowNone: true, WriteTimeout: 20 * time.Second}).ServeConn(ctx, a)
								}()
								c, e := rfb.Connect(ctx, b, rfb.ClientConfig{AllowNone: true, ContinuousUpdates: continuous, PreferTight: true})
								if e != nil {
									return wan.Peer{}, e
								}
								first := true
								return wan.Peer{Next: func(context.Context) (*frame.Buffer, error) {
									_, active := c.ContinuousUpdates()
									if first || !active {
										if e := c.Request(image.Rect(0, 0, wan.Width, wan.Height), !first); e != nil {
											return nil, e
										}
										first = false
									}
									u, e := c.ReadUpdate()
									return u.Buffer, e
								}, Input: func(_ context.Context, e desktop.Event) error { return c.SendInput(e) }, Close: func() { c.Close(); a.Close(); <-done }}, nil
							}
							sl, cl := Lanes{Control: a}, Lanes{Control: b}
							window := 2
							if mode != "session-single" {
								sl.Picture, cl.Picture = n.Pair()
							}
							if mode == "session-lanes8" {
								window = 8
							}
							go func() { done <- NewServer(d, ServerConfig{TrustedStream: true, AllowInput: true}).ServeLanes(ctx, sl) }()
							c, e := ConnectLanes(ctx, cl, ClientConfig{TrustedStream: true, Requested: FeatureFrames | FeatureInput, PictureWindow: window, MaxPayload: 1 << 20, BorrowFrameBuffers: true})
							if e != nil {
								return wan.Peer{}, e
							}
							if c.PictureWindow() != window {
								t.Fatalf("window %d want %d", c.PictureWindow(), window)
							}
							return wan.Peer{Next: func(ctx context.Context) (*frame.Buffer, error) { f, e := c.NextFrame(ctx); return f.Buffer, e }, Input: c.Input, Close: func() { c.Close(); <-done }}, nil
						})
					}()
				})
			}
		})
	}
}

func TestExtendedPictureCreditNegotiationAndDrain(t *testing.T) {
	for _, separate := range []bool{false, true} {
		t.Run(fmt.Sprintf("separate=%t", separate), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				base := solid(t, 64, 48, 0)
				d, _ := memory.New(base)
				defer d.Close()
				a, b := net.Pipe()
				sl, cl := Lanes{Control: a}, Lanes{Control: b}
				if separate {
					sl.Picture, cl.Picture = net.Pipe()
				}
				done := make(chan error, 1)
				go func() {
					done <- NewServer(d, ServerConfig{TrustedStream: true, AllowInput: true}).ServeLanes(ctx, sl)
				}()
				c, e := ConnectLanes(ctx, cl, ClientConfig{TrustedStream: true, Requested: FeatureFrames | FeatureInput, PictureWindow: 8})
				if e != nil {
					t.Fatal(e)
				}
				defer func() { c.Close(); <-done }()
				if c.PictureWindow() != 8 || c.PictureCredit() != 8 {
					t.Fatal(c.PictureWindow(), c.PictureCredit())
				}
				if _, e = c.NextFrame(ctx); e != nil {
					t.Fatal(e)
				}
				synctest.Wait()
				if !c.Features().Has(FeatureExtendedPictureCredit) || len(c.pendingSlots) != 7 {
					t.Fatal(c.Features(), len(c.pendingSlots))
				}
				if e = c.SetPictureCredit(2); e != nil {
					t.Fatal(e)
				}
				for i := 1; i <= 8; i++ {
					if e = d.Publish(solid(t, 64, 48, byte(i))); e != nil {
						t.Fatal(e)
					}
					f, e := c.NextFrame(ctx)
					if e != nil || f.Buffer.Pix[0] != byte(i) {
						t.Fatal("ordered drain", i, e)
					}
				}
				synctest.Wait()
				if len(c.pendingSlots) != 1 || c.PictureCredit() != 2 {
					t.Fatal(len(c.pendingSlots), c.PictureCredit())
				}
				if e = c.SetPictureCredit(9); e == nil {
					t.Fatal("unbounded credit accepted")
				}
			})
		})
	}
}

func TestPictureBytesTarget(t *testing.T) {
	const small, large = 1024, 192 << 10
	for _, tt := range []struct {
		name        string
		target      int
		sizes, want []int
	}{
		{"small", 256 << 10, []int{small, small}, []int{2, 8}},
		{"large", 256 << 10, []int{small, small, large}, []int{2, 8, 2}},
		{"recovers", 256 << 10, []int{small, large, small, small, small, small}, []int{2, 2, 2, 3, 5, 8}},
		{"disabled", 0, []int{large, small, large}, []int{8, 8, 8}},
		{"ignores initial full picture", 256 << 10, []int{8 << 20, small}, []int{2, 8}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := &Client{pictureBytesTarget: tt.target, pictureReplies: make([]chan message, 8)}
			initial := 2
			if tt.target == 0 {
				initial = 8
			}
			if err := c.SetPictureCredit(initial); err != nil {
				t.Fatal(err)
			}
			for i, size := range tt.sizes {
				c.observePictureSize(size)
				if got := c.PictureCredit(); got != tt.want[i] {
					t.Fatalf("payload %d: window %d want %d", i, got, tt.want[i])
				}
			}
		})
	}
}
