package integration_test

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"net"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/rdp/client"
	"github.com/VaalaCat/go-desktop/protocol/rdp/server"
	yard "github.com/tailscale/yardparty/rdp"
)

type richDesktop struct {
	*memory.Desktop
	mu       sync.Mutex
	cursor   desktop.Cursor
	changed  chan struct{}
	resizes  []image.Point
	closedAt image.Point
}

func newRichDesktop(t *testing.T) *richDesktop {
	t.Helper()
	d, e := memory.New(gfxFixture(t, 1))
	if e != nil {
		t.Fatal(e)
	}
	im := image.NewNRGBA(image.Rect(0, 0, 5, 4))
	for y := 0; y < 4; y++ {
		for x := 0; x < 5; x++ {
			im.SetNRGBA(x, y, color.NRGBA{R: byte(10 + x*40), G: byte(20 + y*30), B: 42, A: byte(55 + x*50)})
		}
	}
	return &richDesktop{Desktop: d, cursor: desktop.Cursor{Shape: im, ShapeID: 1, Hotspot: image.Pt(1, 2), Position: image.Pt(40, 50), Visible: true}, changed: make(chan struct{})}
}
func (d *richDesktop) Resize(ctx context.Context, size image.Point) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	b, e := frame.New(size.X, size.Y, 0)
	if e != nil {
		return e
	}
	for y := 0; y < b.Height; y++ {
		for x := 0; x < b.Width; x++ {
			p := b.Row(y, x, 1)
			v := [3]byte{11, 22, 33}
			if x > 20 && x < b.Width-20 && y > 20 && y < b.Height-20 {
				v = [3]byte{239, 243, 249}
			}
			if x > 60 && x < b.Width/2-20 && y > 60 && y < b.Height-60 {
				v = [3]byte{101, 111, 19}
			}
			if x > b.Width/2+20 && x < b.Width-60 && y > 50 && y < b.Height-50 {
				v = [3]byte{242, 209, 169}
			}
			p[0], p[1], p[2], p[3] = v[0], v[1], v[2], 255
		}
	}
	if e = d.PublishOwned(b); e != nil {
		return e
	}
	d.resizes = append(d.resizes, size)
	return nil
}
func (d *richDesktop) CursorSnapshot(ctx context.Context) (desktop.Cursor, <-chan struct{}, error) {
	if e := ctx.Err(); e != nil {
		return desktop.Cursor{}, nil, e
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.cursor, d.changed, nil
}
func (d *richDesktop) setCursor(pos image.Point, visible bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.cursor.Position, d.cursor.Visible = pos, visible
	close(d.changed)
	d.changed = make(chan struct{})
}
func (d *richDesktop) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	f, _, e := d.Desktop.Snapshot(context.Background())
	if e == nil {
		d.closedAt = f.Buffer.Bounds().Size()
	}
	return d.Desktop.Close()
}

func TestRealRDPDisplayControlAndCursor(t *testing.T) {
	for _, gfx := range []bool{false, true} {
		t.Run(map[bool]string{false: "legacy", true: "GFX"}[gfx], func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
			defer cancel()
			d := newRichDesktop(t)
			shape := d.cursor.Shape
			tlsCfg, pin := cert(t)
			s, e := server.NewServer(server.ServerConfig{TLSConfig: tlsCfg, LosslessGFX: true, AllowExperimentalResize: true, SeparateCursor: true, Authorize: func(_ context.Context, ci *yard.ConnInfo) error {
				if ci.User != "fixture" || ci.Password != "test-only" {
					return errors.New("fixture auth rejected")
				}
				return nil
			}, Open: func(context.Context, *yard.ConnInfo) (desktop.Desktop, error) { return d, nil }})
			if e != nil {
				t.Fatal(e)
			}
			ln, e := net.Listen("tcp", "127.0.0.1:0")
			if e != nil {
				t.Fatal(e)
			}
			defer ln.Close()
			done := make(chan error, 1)
			go func() {
				c, e := ln.Accept()
				if e == nil {
					e = s.ServeConn(ctx, fragmentConn{c})
				}
				done <- e
			}()
			raw, e := (&net.Dialer{}).DialContext(ctx, "tcp", ln.Addr().String())
			if e != nil {
				t.Fatal(e)
			}
			c, e := client.Connect(ctx, fragmentConn{raw}, client.ClientConfig{Username: "fixture", Password: "test-only", CertificateFingerprint: pin, Width: 640, Height: 360, DisableGFX: !gfx, EnableCursor: true})
			if e != nil {
				t.Fatal(e)
			}
			defer c.Close()
			var last *frame.Buffer
			pump := func() {
				t.Helper()
				f, e := c.ReadFrame(40 * time.Millisecond)
				if e == nil {
					last = f.Buffer
				} else if !errors.Is(e, client.ErrNoUpdate) {
					t.Fatal(e)
				}
			}
			until := func(done func() bool) {
				t.Helper()
				for !done() {
					if ctx.Err() != nil {
						t.Fatal("test deadline")
					}
					pump()
				}
			}
			var ptr client.PointerSnapshot
			until(func() bool {
				ptr, _, e = c.CursorSnapshot()
				if e != nil {
					t.Fatal(e)
				}
				return last != nil && last.Bounds().Size() == image.Pt(640, 360) && ptr.Shape != nil && ptr.Visible && (!gfx || c.GFXActive())
			})
			if ptr.Default || ptr.Hotspot != image.Pt(1, 2) || !bytes.Equal(ptr.Shape.Pix, shape.Pix) {
				t.Fatalf("unexpected cursor: %+v", ptr)
			}
			if ptr.PositionKnown {
				t.Fatal("invented initial position: peer has not sent position update")
			}
			savedID, savedImage := ptr.ShapeID, ptr.Shape
			d.setCursor(image.Pt(103, 117), true)
			until(func() bool {
				ptr, _, e = c.CursorSnapshot()
				if e != nil {
					t.Fatal(e)
				}
				return ptr.PositionKnown && ptr.Position == image.Pt(103, 117)
			})
			if ptr.ShapeID != savedID || ptr.Shape != savedImage {
				t.Fatal("position-only update changed shape")
			}
			d.setCursor(image.Pt(103, 117), false)
			until(func() bool {
				ptr, _, e = c.CursorSnapshot()
				if e != nil {
					t.Fatal(e)
				}
				return !ptr.Visible
			})
			d.setCursor(image.Pt(103, 117), true)
			until(func() bool {
				ptr, _, e = c.CursorSnapshot()
				if e != nil {
					t.Fatal(e)
				}
				return ptr.Visible
			})
			if !bytes.Equal(savedImage.Pix, shape.Pix) {
				t.Fatal("retained cursor shape changed")
			}
			if e = c.RequestResize(image.Pt(801, 450)); e == nil {
				t.Fatal("odd width silently clamped")
			}
			// DisplayControl DVC opens during pumping; send the first request
			// once open. Its acknowledgement is the newly observed pixels.
			until(func() bool { return c.RequestResize(image.Pt(800, 450)) == nil })
			until(func() bool { return last != nil && last.Bounds().Size() == image.Pt(800, 450) })
			if last.Pix[0] != 11 || last.Pix[1] != 22 || last.Pix[2] != 33 {
				t.Fatal("not actual resized fixture capture")
			}
			if gfx && !c.GFXActive() {
				t.Fatal("GFX not active after resize")
			}
			if name := os.Getenv("GO_DESKTOP_RDP_RESIZE_PNG"); name != "" && gfx {
				// Save actual decoded GFX pixels. Cursor was verified separately.
				im := image.NewNRGBA(last.Bounds())
				for y := 0; y < last.Height; y++ {
					src := last.Row(y, 0, last.Width)
					dst := im.Pix[y*im.Stride : y*im.Stride+last.Width*4]
					for i := 0; i < len(dst); i += 4 {
						dst[i], dst[i+1], dst[i+2], dst[i+3] = src[i+2], src[i+1], src[i], 255
					}
				}
				f, err := os.Create(name)
				if err != nil {
					t.Fatal(err)
				}
				err = png.Encode(f, im)
				closeErr := f.Close()
				if err != nil || closeErr != nil {
					t.Fatal(err, closeErr)
				}
			}
			c.Close()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("session did not close")
			}
			d.mu.Lock()
			defer d.mu.Unlock()
			if len(d.resizes) != 2 || d.resizes[0] != image.Pt(800, 450) || d.resizes[1] != image.Pt(640, 360) || d.closedAt != image.Pt(640, 360) {
				t.Fatalf("resize/restore mismatch: %v close size %v", d.resizes, d.closedAt)
			}
			t.Log("PASS actual independent pointer shape, hotspot, remote position, hidden/show, DisplayControl resize, exact captured size, restore before close")
		})
	}
}
