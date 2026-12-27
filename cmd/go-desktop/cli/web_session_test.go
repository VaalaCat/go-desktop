package cli

import (
	"context"
	"errors"
	"image"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	godesktop "github.com/VaalaCat/go-desktop"
	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/session"
	ws "github.com/coder/websocket"
)

func TestWebSessionPreviewPacketsFitClient(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	source, wsURL := openWebSessionTest(t, ctx, false, true, false)
	control := dialWebSessionTest(t, ctx, wsURL+"/session?preview=1&sid=preview-test")
	preview := &observedPreviewSocket{Conn: dialWebSessionTest(t, ctx, wsURL+"/session/preview?sid=preview-test")}
	preview.SetReadLimit(256 << 10) // Observe oversized packets instead of hiding them behind a read failure.
	controlRead := &pauseWebSessionRead{Conn: ws.NetConn(ctx, control, ws.MessageBinary), ctx: ctx, resume: make(chan struct{})}
	client, err := session.ConnectLanes(ctx, session.Lanes{Control: controlRead, Preview: preview}, session.ClientConfig{
		TrustedStream: true, PictureWindow: 8,
		Requested: session.FeatureHybridVisual | session.FeatureVisualRaster | session.FeatureRetainedExact,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	defer close(controlRead.resume)
	if !client.Features().Has(session.FeaturePreviewLane) {
		t.Fatal("preview lane not negotiated")
	}
	first, err := client.NextVisual(ctx)
	if err != nil || first.Mode != session.VisualLossless {
		t.Fatalf("initial frame: %v, %v", first.Mode, err)
	}

	// Keep the next reliable reply unacknowledged while the preview lane delivers JPEG tiles.
	controlRead.paused.Store(true)
	changed, err := frame.New(first.Size().X, first.Size().Y, 0)
	if err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewPCG(17, 42))
	for i := 0; i < len(changed.Pix); i += 4 {
		v := rng.Uint32()
		changed.Pix[i], changed.Pix[i+1], changed.Pix[i+2], changed.Pix[i+3] = byte(v), byte(v>>8), byte(v>>16), 255
	}
	if err := source.PublishOwned(changed); err != nil {
		t.Fatal(err)
	}
	var decodedArea int
	for decodedArea < changed.Bounds().Dx()*changed.Bounds().Dy() {
		update, err := client.NextVisual(ctx)
		if err != nil || update.Mode != session.VisualPreview || update.Preview == nil || len(update.Preview.Rects) == 0 {
			t.Fatalf("preview update: %v, %v", update.Mode, err)
		}
		if got := preview.largest.Load(); got > 8192 {
			t.Fatalf("preview packet is %d bytes, client limit is 8192", got)
		}
		for _, tile := range update.Preview.Rects {
			if _, err := tile.Decode(); err != nil {
				t.Fatalf("decode preview tile %v: %v", tile.Rect, err)
			}
			decodedArea += tile.Rect.Dx() * tile.Rect.Dy()
		}
	}
	if n := preview.packets.Load(); n < 2 {
		t.Fatalf("expected the preview to span multiple packets, got %d", n)
	}
}

func TestWebSessionDisplayManagementMatchesResizePermission(t *testing.T) {
	for _, tc := range []struct {
		name                string
		canResize, viewOnly bool
		wantManagement      bool
	}{
		{name: "supported", canResize: true, wantManagement: true},
		{name: "unsupported"},
		{name: "view only", canResize: true, viewOnly: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			_, wsURL := openWebSessionTest(t, ctx, tc.viewOnly, false, tc.canResize)
			conn := dialWebSessionTest(t, ctx, wsURL+"/session")
			client, err := session.Connect(ctx, ws.NetConn(ctx, conn, ws.MessageBinary), session.ClientConfig{
				TrustedStream: true,
				Requested:     session.FeatureFrames | session.FeatureDisplays | session.FeatureDisplayManagement | session.FeatureResize,
			})
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			displays, err := client.ListDisplays(ctx)
			if err != nil || len(displays) != 1 || displays[0].ID != "fixture" {
				t.Fatalf("list displays: %v, %v", displays, err)
			}
			for _, feature := range []session.Features{session.FeatureDisplayManagement, session.FeatureResize} {
				if got := client.Features().Has(feature); got != tc.wantManagement {
					t.Errorf("feature %#x: got %t, want %t", feature, got, tc.wantManagement)
				}
			}
			err = client.SetDisplayMode(ctx, "fixture", "small")
			if tc.wantManagement {
				if err != nil {
					t.Fatal(err)
				}
				if f, err := client.NextFrame(ctx); err != nil || f.Buffer.Bounds().Size() != image.Pt(320, 240) {
					t.Fatalf("missing 320x240 frame after display mode change: %v", err)
				}
			} else if !errors.Is(err, session.ErrUnsupported) {
				t.Fatalf("unauthorized display mode change: %v", err)
			}
		})
	}
}

func openWebSessionTest(t *testing.T, ctx context.Context, viewOnly, synthetic, resize bool) (*memory.Desktop, string) {
	t.Helper()
	buffer, err := frame.New(512, 384, 0)
	if err != nil {
		t.Fatal(err)
	}
	for i := 3; i < len(buffer.Pix); i += 4 {
		buffer.Pix[i] = 255
	}
	source, err := memory.NewOwned(buffer)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { source.Close() })
	provider := webSessionTestProvider{source: source, resize: resize}
	opts := []godesktop.Option{godesktop.WithProvider(provider), godesktop.WithOptionalCapabilities()}
	if !viewOnly {
		opts = append(opts, godesktop.WithInput())
	}
	if !viewOnly && !synthetic {
		opts = append(opts, godesktop.WithResize())
	}
	sess, err := godesktop.Open(ctx, opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sess.Close() })
	d := newWebDesktop(ctx, sess, nil, viewOnly, synthetic, 30)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /session", d.serveSession)
	mux.HandleFunc("GET /session/preview", d.servePreview)
	httpServer := httptest.NewServer(mux)
	t.Cleanup(httpServer.Close)
	return source, "ws" + strings.TrimPrefix(httpServer.URL, "http")
}

func dialWebSessionTest(t *testing.T, ctx context.Context, url string) *ws.Conn {
	t.Helper()
	conn, _, err := ws.Dial(ctx, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.CloseNow() })
	return conn
}

type webSessionTestProvider struct {
	source *memory.Desktop
	resize bool
}

func (p webSessionTestProvider) Capabilities(context.Context) (desktop.Capabilities, error) {
	return desktop.Capabilities{Capture: true, Input: true, Resize: p.resize}, nil
}
func (p webSessionTestProvider) ListDisplays(context.Context) ([]desktop.Display, error) {
	return []desktop.Display{{ID: "fixture", PixelSize: image.Pt(512, 384)}}, nil
}
func (p webSessionTestProvider) Open(context.Context, desktop.Spec) (desktop.Desktop, error) {
	return p.source, nil
}
func (p webSessionTestProvider) DisplayModes(context.Context, string) ([]desktop.DisplayMode, error) {
	return []desktop.DisplayMode{{ID: "small", PixelSize: image.Pt(320, 240)}}, nil
}
func (p webSessionTestProvider) SetDisplayMode(context.Context, string, string) error {
	if !p.resize {
		return desktop.ErrUnsupportedDisplayMode
	}
	b, err := frame.New(320, 240, 0)
	if err != nil {
		return err
	}
	return p.source.PublishOwned(b)
}

type pauseWebSessionRead struct {
	net.Conn
	ctx    context.Context
	paused atomic.Bool
	resume chan struct{}
}

func (c *pauseWebSessionRead) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if err != nil || !c.paused.Load() {
		return n, err
	}
	select {
	case <-c.resume:
		return n, nil
	case <-c.ctx.Done():
		return 0, c.ctx.Err()
	}
}

type observedPreviewSocket struct {
	*ws.Conn
	largest atomic.Int64
	packets atomic.Int64
}

func (p *observedPreviewSocket) MaxDatagramSize() int           { return 8192 }
func (p *observedPreviewSocket) WaitSend(context.Context) error { return io.ErrClosedPipe }
func (p *observedPreviewSocket) TrySend([]byte) bool            { return false }
func (p *observedPreviewSocket) Receive(ctx context.Context) ([]byte, error) {
	kind, packet, err := p.Read(ctx)
	if err != nil {
		return nil, err
	}
	if kind != ws.MessageBinary {
		return nil, errors.New("expected a binary preview packet")
	}
	if size := int64(len(packet)); size > p.largest.Load() {
		p.largest.Store(size)
	}
	p.packets.Add(1)
	return packet, nil
}
func (p *observedPreviewSocket) Close() error { return p.CloseNow() }
