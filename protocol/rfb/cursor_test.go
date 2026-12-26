package rfb

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"net"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
)

type cursorFixture struct {
	*memory.Desktop
	mu    sync.Mutex
	value desktop.Cursor
	ch    chan struct{}
	calls int
}

func (f *cursorFixture) CursorSnapshot(ctx context.Context) (desktop.Cursor, <-chan struct{}, error) {
	if err := ctx.Err(); err != nil {
		return desktop.Cursor{}, nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.value, f.ch, nil
}
func (f *cursorFixture) set(v desktop.Cursor) {
	f.mu.Lock()
	f.value = v
	close(f.ch)
	f.ch = make(chan struct{})
	f.mu.Unlock()
}

func TestRichCursorMaskAndNegotiation(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		t.Run(map[bool]string{true: "negotiated", false: "unadvertised"}[enabled], func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			d, e := memory.New(picture(32, 32))
			if e != nil {
				t.Fatal(e)
			}
			defer d.Close()
			shape := image.NewNRGBA(image.Rect(0, 0, 9, 2))
			shape.SetNRGBA(0, 0, color.NRGBA{R: 255, A: 255})
			shape.SetNRGBA(8, 0, color.NRGBA{B: 255, A: 128})
			shape.SetNRGBA(0, 1, color.NRGBA{G: 255, A: 127})
			value := desktop.Cursor{Shape: shape, ShapeID: 7, Hotspot: image.Pt(8, 1), Position: image.Pt(15, 17), Visible: true}
			f := &cursorFixture{Desktop: d, value: value, ch: make(chan struct{})}
			a, b := net.Pipe()
			p := PixelFormat{BitsPerPixel: 16, Depth: 16, TrueColor: true, BigEndian: true, RedMax: 31, GreenMax: 63, BlueMax: 31, RedShift: 11, GreenShift: 5}
			go NewServer(f, ServerConfig{AllowNone: true}).ServeConn(ctx, a)
			c, e := Connect(ctx, b, ClientConfig{AllowNone: true, EnableCursor: enabled, PixelFormat: &p})
			if e != nil {
				t.Fatal(e)
			}
			defer c.Close()
			first := request(t, c, image.Rect(0, 0, 32, 32), false)
			initialBuffer := bytes.Clone(first.Buffer.Pix)
			v, ok := c.Cursor()
			if !enabled {
				if ok {
					t.Fatal("unnegotiated cursor delivered")
				}
				f.mu.Lock()
				calls := f.calls
				f.mu.Unlock()
				if calls != 0 {
					t.Fatal("lazy cursor source opened without negotiation")
				}
				return
			}
			if !ok || !v.Visible || v.Position != value.Position || v.Hotspot != value.Hotspot ||
				v.Shape.NRGBAAt(0, 0) != (color.NRGBA{R: 255, A: 255}) ||
				v.Shape.NRGBAAt(8, 0) != (color.NRGBA{B: 255, A: 255}) ||
				v.Shape.NRGBAAt(0, 1).A != 0 {
				t.Fatalf("RGB565 mask/metadata mismatch: %+v", v)
			}
			value.Visible = false
			f.set(value)
			u := request(t, c, image.Rect(0, 0, 32, 32), true)
			v, _ = c.Cursor()
			if v.Visible || v.Shape != nil || len(u.Damage) != 0 || !bytes.Equal(initialBuffer, u.Buffer.Pix) {
				t.Fatal("hide cursor changed framebuffer")
			}
		})
	}
}

func TestVMwarePointerPos(t *testing.T) {
	for _, tc := range []struct {
		name     string
		encoding int32
		wire     []byte
	}{
		{"standard", -232, []byte{0xff, 0xff, 0xff, 0x18}},
		{"VMware", 0x574d5666, []byte{0x57, 0x4d, 0x56, 0x66}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, peer, encodings := connectWireFixture(t, "RFB 003.008\n", ClientConfig{EnableCursor: true})
			if !slices.Contains(encodings, tc.encoding) {
				t.Fatalf("did not advertise encoding %d in %v", tc.encoding, encodings)
			}
			// One pointer-only rectangle at (2,0) with no pixel payload.
			update := append([]byte{0, 0, 0, 1, 0, 2, 0, 0, 0, 0, 0, 0}, tc.wire...)
			wrote := make(chan error, 1)
			go func() { _, err := peer.Write(update); wrote <- err }()
			u, err := c.ReadUpdate()
			if err != nil || len(u.Damage) != 0 {
				t.Fatalf("pointer-only update: %v %v", u.Damage, err)
			}
			cur, ok := c.Cursor()
			if !ok || cur.Position != image.Pt(2, 0) {
				t.Fatalf("position = %v, received=%v", cur.Position, ok)
			}
			if err := <-wrote; err != nil {
				t.Fatal(err)
			}
		})
	}
}
