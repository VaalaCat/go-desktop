//go:build linux && !android

package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	"io"
	"math/rand/v2"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/wayland/portal"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/protocol/session"
	"github.com/godbus/dbus/v5"
	"github.com/jezek/xgb"
	"github.com/jezek/xgb/randr"
	"github.com/jezek/xgb/xproto"
)

type testWriteCloser struct{ io.Writer }

func (testWriteCloser) Close() error { return nil }

func TestPortalCLIProviderAndFlags(t *testing.T) {
	ctx := context.Background()
	p, e := nativeProvider(ctx, nativeOptions{backend: "portal", managedVirtual: true, virtual: true, independentCursor: true})
	if e != nil {
		t.Fatal(e)
	}
	if _, ok := p.(*portal.Provider); !ok {
		t.Fatalf("wrong provider %T", p)
	}
	for _, opt := range []nativeOptions{
		{backend: "portal", resize: true}, {backend: "portal", nativeSurfaces: true}, {backend: "portal", displayID: "foo"}, {backend: "portal", virtual: true},
		{backend: "wayland", independentCursor: true}, {backend: "x11", managedVirtual: true, virtual: true},
	} {
		if _, e = nativeProvider(ctx, opt); e == nil {
			t.Fatalf("accepted incompatible options: %+v", opt)
		}
	}
}

func portalPropertiesPeer(c net.Conn) error {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	r := bufio.NewReader(c)
	if b, e := r.ReadByte(); e != nil || b != 0 {
		return fmt.Errorf("bad auth prefix")
	}
	if line, e := r.ReadString('\n'); e != nil || strings.TrimSpace(line) != "AUTH" {
		return fmt.Errorf("bad AUTH")
	}
	if _, e := io.WriteString(c, "REJECTED EXTERNAL\r\n"); e != nil {
		return e
	}
	if line, e := r.ReadString('\n'); e != nil || !strings.HasPrefix(line, "AUTH EXTERNAL") {
		return fmt.Errorf("bad EXTERNAL")
	}
	if _, e := io.WriteString(c, "OK 1234567890abcdef1234567890abcdef\r\n"); e != nil {
		return e
	}
	if line, e := r.ReadString('\n'); e != nil || strings.TrimSpace(line) != "BEGIN" {
		return fmt.Errorf("bad BEGIN")
	}
	for i := uint32(1); i <= 3; i++ {
		req, e := dbus.DecodeMessage(r)
		if e != nil {
			return e
		}
		member, _ := req.Headers[dbus.FieldMember].Value().(string)
		var body any
		if i == 1 && member == "Hello" {
			body = ":1.1"
		} else if member == "Get" && len(req.Body) == 2 {
			switch req.Body[1] {
			case "AvailableSourceTypes":
				body = dbus.MakeVariant(uint32(5))
			case "AvailableCursorModes":
				body = dbus.MakeVariant(uint32(7))
			default:
				return fmt.Errorf("unexpected property")
			}
		} else {
			return fmt.Errorf("unexpected %s", member)
		}
		m := dbus.Message{Type: dbus.TypeMethodReply, Headers: map[dbus.HeaderField]dbus.Variant{dbus.FieldReplySerial: dbus.MakeVariant(req.Serial()), dbus.FieldSignature: dbus.MakeVariant(dbus.SignatureOf(body))}, Body: []any{body}}
		var b bytes.Buffer
		if e = m.EncodeTo(&b, binary.LittleEndian); e != nil {
			return e
		}
		binary.LittleEndian.PutUint32(b.Bytes()[8:12], i)
		if _, e = c.Write(b.Bytes()); e != nil {
			return e
		}
	}
	// Successful list must not issue CreateSession or other consent requests.
	if _, e := dbus.DecodeMessage(r); e != io.EOF {
		return fmt.Errorf("expected close without consent: %v", e)
	}
	return nil
}
func TestCLIListPortalConsentRequired(t *testing.T) {
	for _, args := range [][]string{{"-backend", "portal", "-independent-cursor"}, {}} {
		t.Run(fmt.Sprint(args), func(t *testing.T) {
			l, e := net.Listen("tcp", "127.0.0.1:0")
			if e != nil {
				t.Skipf("isolated loopback fixture unavailable: %v", e)
			}
			defer l.Close()
			t.Setenv("DBUS_SESSION_BUS_ADDRESS", fmt.Sprintf("tcp:host=127.0.0.1,port=%d", l.Addr().(*net.TCPAddr).Port))
			t.Setenv("XDG_SESSION_TYPE", "wayland")
			t.Setenv("XDG_CURRENT_DESKTOP", "KDE")
			t.Setenv("WAYLAND_DISPLAY", "not-a-compositor")
			done := make(chan error, 1)
			go func() {
				c, e := l.Accept()
				if e == nil {
					e = portalPropertiesPeer(c)
				}
				done <- e
			}()
			stdout := &bytes.Buffer{}
			if err := Run(t.Context(), append([]string{"displays"}, args...), nil, testWriteCloser{stdout}, io.Discard, VideoFactories{}); err != nil {
				t.Fatal(err)
			}
			var value map[string]any
			if e = json.NewDecoder(stdout).Decode(&value); e != nil {
				t.Fatal(e)
			}
			if value["selection_required"] != true || value["display_selection"] != "compositor-consent" || value["displays"] != nil {
				t.Fatalf("fake inventory or missing selection marker: %#v", value)
			}
			select {
			case e := <-done:
				if e != nil {
					t.Fatal(e)
				}
			case <-time.After(time.Second):
				t.Fatal("portal list did not close read-only bus")
			}
		})
	}
}

func TestNativeStdioLiveOutputSize(t *testing.T) {
	if os.Getenv("GO_DESKTOP_TEST_XVFB_SCALE") != "1" {
		t.Skip("requires a test-owned 1920x1080 Xvfb")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	x, e := xgb.NewConn()
	check(e)
	defer x.Close()
	root := xproto.Setup(x).DefaultScreen(x).Root
	paint := func(pixel uint32) {
		check(xproto.ChangeWindowAttributesChecked(x, root, xproto.CwBackPixel, []uint32{pixel}).Check())
		check(xproto.ClearAreaChecked(x, false, root, 0, 0, 0, 0).Check())
	}
	paint(0x284060)
	check(xproto.ChangeWindowAttributesChecked(x, root, xproto.CwEventMask, []uint32{xproto.EventMaskButtonPress}).Check())
	a, b := net.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, []string{"native-stdio", "-backend", "x11", "-protocol", "session", "-allow-input", "-allow-resize", "-independent-cursor", "-video", "auto"}, a, a, os.Stderr, VideoFactories{})
	}()
	defer func() { cancel(); b.Close(); <-done }()
	requested := session.FeatureFrames | session.FeatureHybridVisual | session.FeatureVisualRaster | session.FeatureOutputSize | session.FeaturePictureLatency | session.FeatureResize | session.FeatureDisplays | session.FeatureDisplayManagement | session.FeatureInput | session.FeatureCursor
	c, e := session.Connect(ctx, b, session.ClientConfig{TrustedStream: true, Requested: requested})
	check(e)
	defer c.Close()
	if !c.Features().Has(requested &^ (session.FeatureFrames | session.FeatureResize | session.FeatureDisplayManagement)) {
		t.Fatalf("features=%#x", c.Features())
	}
	raw, err := c.ListDisplays(ctx)
	check(err)
	if len(raw) != 1 || raw[0].PixelSize != image.Pt(1920, 1080) {
		t.Fatal(raw)
	}
	last := uint64(0)
	read := func(size image.Point, pixel []byte) {
		t.Helper()
		want := bytes.Repeat(pixel, size.X)
		for {
			v, e := c.NextVisual(ctx)
			check(e)
			if v.Size() != size || v.Mode != session.VisualLossless || !bytes.Equal(v.Frame.Buffer.Row(0, 0, size.X), want) {
				continue
			}
			if v.Sequence() <= last {
				t.Fatalf("non-increasing visual sequence %d", v.Sequence())
			}
			last = v.Sequence()
			for y := range size.Y {
				if !bytes.Equal(v.Frame.Buffer.Row(y, 0, size.X), want) {
					t.Fatalf("row %d is not pixel exact", y)
				}
			}
			break
		}
	}
	for _, step := range []struct {
		name          string
		scale         int
		maxSize, size image.Point
	}{
		{"original", 100, image.Point{}, image.Pt(1920, 1080)},
		{"half", 50, image.Point{}, image.Pt(960, 540)},
		{"window", 100, image.Pt(800, 600), image.Pt(800, 450)},
		{"half again", 50, image.Point{}, image.Pt(960, 540)},
	} {
		t.Run(step.name, func(t *testing.T) {
			check(c.SetOutputSize(ctx, step.scale, step.maxSize))
			read(step.size, []byte{0x60, 0x40, 0x28, 255})
		})
	}
	check(c.SetPictureLatency(ctx, 120*time.Millisecond))
	check(c.SetPictureLatency(ctx, 0))
	// Xvfb has only one RandR mode. Detach that CRTC and resize the real
	// root framebuffer through RandR; this still exercises live X11 capture.
	check(randr.Init(x))
	_, e = randr.QueryVersion(x, 1, 5).Reply()
	check(e)
	res, e := randr.GetScreenResourcesCurrent(x, root).Reply()
	check(e)
	crtc, e := randr.SetCrtcConfig(x, res.Crtcs[0], 0, res.ConfigTimestamp, 0, 0, 0, randr.RotationRotate0, nil).Reply()
	check(e)
	if crtc.Status != randr.SetConfigSuccess {
		t.Fatalf("disable Xvfb CRTC: %v", crtc.Status)
	}
	check(randr.SetScreenSizeChecked(x, root, 1280, 720, 320, 180).Check())
	paint(0x436129)
	read(image.Pt(640, 360), []byte{0x29, 0x61, 0x43, 255})
	check(c.Input(ctx, desktop.Event{Kind: desktop.Pointer, Position: image.Pt(73, 51), Buttons: 1, FrameSize: image.Pt(640, 360)}))
	events := make(chan xgb.Event, 1)
	go func() {
		for {
			ev, e := x.WaitForEvent()
			if e != nil || ev == nil {
				return
			}
			if _, ok := ev.(xproto.ButtonPressEvent); ok {
				events <- ev
				return
			}
		}
	}()
	select {
	case ev := <-events:
		press := ev.(xproto.ButtonPressEvent)
		if press.RootX != 147 || press.RootY != 103 || press.Detail != 1 {
			t.Fatal(press)
		}
	case err := <-c.InputErrors():
		t.Fatal(err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	check(c.Input(ctx, desktop.Event{Kind: desktop.Pointer, Position: image.Pt(73, 51), FrameSize: image.Pt(640, 360)}))
	check(c.SetOutputSize(ctx, 100, image.Point{}))
	read(image.Pt(1280, 720), []byte{0x29, 0x61, 0x43, 255})
	check(c.SetOutputSize(ctx, 50, image.Point{}))
	read(image.Pt(640, 360), []byte{0x29, 0x61, 0x43, 255})
	gc, e := xproto.NewGcontextId(x)
	check(e)
	check(xproto.CreateGCChecked(x, gc, xproto.Drawable(root), 0, nil).Check())
	const w, h = 640, 360
	logical := make([]byte, w*h*4)
	physical := make([]byte, w*h*16)
	random := rand.New(rand.NewPCG(1, 2))
	var lossy session.VisualUpdate
	for n := 0; n < 8; n++ {
		for y := range h {
			for xx := range w {
				p := (y*w + xx) * 4
				v := random.Uint32() | 0xff000000
				binary.LittleEndian.PutUint32(logical[p:], v)
				for dy := range 2 {
					for dx := range 2 {
						binary.LittleEndian.PutUint32(physical[((2*y+dy)*2*w+2*xx+dx)*4:], v)
					}
				}
			}
		}
		check(xproto.GrabServerChecked(x).Check())
		for y := 0; y < 2*h; y += 8 {
			check(xproto.PutImageChecked(x, xproto.ImageFormatZPixmap, xproto.Drawable(root), gc, 2*w, 8, 0, int16(y), 0, 24, physical[y*2*w*4:(y+8)*2*w*4]).Check())
		}
		check(xproto.UngrabServerChecked(x).Check())
		u, e := c.NextVisual(ctx)
		check(e)
		if u.Size() != image.Pt(w, h) {
			t.Fatal(u.Size())
		}
		t.Logf("motion frame %d: mode=%v sequence=%d", n, u.Mode, u.Sequence())
		if u.Mode == session.VisualRaster {
			lossy = u
			break
		}
	}
	if lossy.Mode != session.VisualRaster {
		t.Fatal("no JPEG while pixels changed")
	}
	repaired, e := c.NextVisual(ctx)
	check(e)
	if repaired.Mode != session.VisualLossless || !repaired.Reset || repaired.Sequence() != lossy.Sequence() || !bytes.Equal(repaired.Frame.Buffer.Pix, logical) {
		t.Fatalf("bad exact repair (mode=%v seq=%d expected=%d)", repaired.Mode, repaired.Sequence(), lossy.Sequence())
	}
	t.Logf("JPEG -> exact repair: all %d pixels match, sequence %d", w*h, repaired.Sequence())

}
