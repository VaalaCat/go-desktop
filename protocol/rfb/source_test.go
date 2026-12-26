package rfb

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"math/rand"
	"net"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/session"
)

func TestSourceSession(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	old, err := frame.New(320, 224, 0)
	if err != nil {
		t.Fatal(err)
	}
	rand.New(rand.NewSource(42)).Read(old.Pix)
	for i := 3; i < len(old.Pix); i += 4 {
		old.Pix[i] = 255
	}
	mem, err := memory.New(old)
	if err != nil {
		t.Fatal(err)
	}
	defer mem.Close()
	backend := &sourceFixture{
		cursor: cursorFixture{Desktop: mem, ch: make(chan struct{})},
		clip:   clipboardFixture{Desktop: mem, ch: make(chan struct{})},
	}
	shape := image.NewNRGBA(image.Rect(0, 0, 1, 1))
	copy(shape.Pix, []byte{200, 150, 100, 255})
	cursor := desktop.Cursor{Visible: true, Shape: shape, ShapeID: 1, Position: image.Pt(2, 3)}
	backend.cursor.set(cursor)

	a, b := net.Pipe()
	defer b.Close()
	upstreamDone := make(chan error, 1)
	go func() {
		upstreamDone <- NewServer(backend, ServerConfig{AllowNone: true, AllowClipboard: true}).ServeConn(ctx, a)
	}()
	stream := &readCounter{ReadWriteCloser: b}
	rfbClient, err := Connect(ctx, stream, ClientConfig{AllowNone: true, EnableClipboard: true, EnableCursor: true, DisableZRLE: true, DisableTight: true})
	if err != nil {
		t.Fatal(err)
	}
	source := NewSource(rfbClient)
	sourceCtx, stopSource := context.WithCancel(ctx)
	defer stopSource()
	runDone := startSource(t, sourceCtx, source)
	retained, frameChanged, err := source.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	assertPixels(t, old, retained.Buffer)
	pixelRetained, sameChanged, err := source.PixelSnapshot(ctx)
	if err != nil || pixelRetained.Sequence != retained.Sequence || sameChanged != frameChanged {
		t.Fatalf("incoherent Source snapshot: %v", err)
	}

	x, y := net.Pipe()
	defer y.Close()
	sessionDone := make(chan error, 1)
	go func() {
		s := session.NewServer(source, session.ServerConfig{TrustedStream: true, AllowInput: true, AllowClipboard: true, AllowResize: source.IsResizeSupported()})
		sessionDone <- s.ServeConn(ctx, x)
	}()
	client, err := session.Connect(ctx, y, session.ClientConfig{TrustedStream: true, Requested: session.FeatureFrames | session.FeatureCursor | session.FeatureClipboard | session.FeatureInput | session.FeatureTypeText | session.FeatureResize})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if client.Features().Has(session.FeatureResize) {
		t.Fatal("GDS1 negotiated resize without a single-screen EDS advertisement")
	}
	first, err := client.NextFrame(ctx)
	if err != nil {
		t.Fatal(err)
	}
	assertPixels(t, old, first.Buffer)

	// The real RFB encoder sends a small CopyRect update, not a full raw update.
	want := scroll(old, 32)
	before := stream.bytes.Load()
	if err := mem.PublishOwned(want); err != nil {
		t.Fatal(err)
	}
	second, err := client.NextFrame(ctx)
	if err != nil {
		t.Fatal(err)
	}
	assertPixels(t, want, second.Buffer)
	if delta := stream.bytes.Load() - before; delta >= int64(len(want.Pix)/2) {
		t.Fatalf("RFB CopyRect not exercised: %d upstream bytes", delta)
	}
	select {
	case <-frameChanged:
	default:
		t.Fatal("pixel frame did not notify")
	}
	assertPixels(t, old, retained.Buffer)
	assertPixels(t, old, first.Buffer)
	pixelNext, frameChanged, err := source.PixelSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	assertPixels(t, want, frame.ClonePixels(pixelNext.Buffer))
	assertPixels(t, old, frame.ClonePixels(pixelRetained.Buffer))
	if _, ok := pixelNext.DamageSince(pixelRetained.Sequence); !ok {
		t.Fatal("missing conservative Source damage history")
	}
	if proof, ok := pixelNext.Buffer.(frame.TranslatedRowsProver); !ok || proof.ProvenTranslatedRows(pixelRetained.Buffer, image.Rect(0, 0, 320, 192), image.Pt(0, 32)) == 0 {
		t.Fatal("RFB CopyRect did not retain any aligned immutable rows")
	}

	// Independent cursor and clipboard updates must arrive with pixels unchanged.
	for {
		got, err := client.Cursor(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got.Position == cursor.Position && got.Visible {
			break
		}
		waitSourceSignal(t, ctx, client.CursorUpdates())
	}
	cursor.Position = image.Pt(21, 22)
	backend.cursor.set(cursor)
	for {
		waitSourceSignal(t, ctx, client.CursorUpdates())
		got, err := client.Cursor(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got.Position == cursor.Position && got.Visible {
			break
		}
	}
	fromServer := desktop.ClipboardContent{Text: "服务器剪贴板"}
	if err := backend.clip.SetClipboard(ctx, fromServer); err != nil {
		t.Fatal(err)
	}
	for {
		got, err := client.Clipboard(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got.Content.Text == fromServer.Text {
			break
		}
		select {
		case <-client.ClipboardUpdates():
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	toServer := desktop.ClipboardContent{Text: "客户端剪贴板"}
	if err := client.SetClipboard(ctx, toServer); err != nil {
		t.Fatal(err)
	}
	waitClipboardContent(t, ctx, &backend.clip, toServer)
	select {
	case <-frameChanged:
		t.Fatal("metadata-only updates replaced the frame")
	default:
	}

	if err := client.TypeText(ctx, "中文"); err != nil {
		t.Fatal(err)
	}
	for _, ev := range []desktop.Event{
		{Kind: desktop.Key, Keysym: 0x01004e2d, Down: true}, {Kind: desktop.Key, Keysym: 0x01004e2d},
		{Kind: desktop.Key, Keysym: 0x01006587, Down: true}, {Kind: desktop.Key, Keysym: 0x01006587},
		{Kind: desktop.Key, Keysym: 'a', Down: true}, {Kind: desktop.Pointer, Position: image.Pt(1, 1), Buttons: 1},
	} {
		if ev.Keysym == 'a' || ev.Kind == desktop.Pointer {
			if err := client.Input(ctx, ev); err != nil {
				t.Fatal(err)
			}
		}
		assertSourceInput(t, ctx, mem.Events(), ev)
	}
	client.Close()
	assertSourceInput(t, ctx, mem.Events(), desktop.Event{Kind: desktop.Key, Keysym: 'a'})
	assertSourceInput(t, ctx, mem.Events(), desktop.Event{Kind: desktop.Pointer, Position: image.Pt(1, 1)})
	// The client may close the pipe before the last input reply is written.
	if err := <-sessionDone; err != nil && !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(err)
	}
	stopSource()
	if err := <-runDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("Run returned %v", err)
	}
	<-upstreamDone
}

func TestSourceResize(t *testing.T) {
	for _, tc := range []struct {
		name      string
		extended  bool
		requested image.Point
		wantErr   error
	}{
		{"single screen", true, image.Pt(72, 48), nil},
		{"no EDS", false, image.Pt(72, 48), desktop.ErrUnsupportedDisplayMode},
		{"rejected", true, image.Pt(82, 58), desktop.ErrDisplayModeUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			mem, err := memory.New(picture(64, 40))
			if err != nil {
				t.Fatal(err)
			}
			defer mem.Close()
			backend := &resizeFixture{Desktop: mem}
			c := newResizeClient(t, ctx, NewServer(backend, ServerConfig{AllowNone: true, AllowResize: true}), tc.extended)
			s := NewSource(c)
			startSource(t, ctx, s)
			first, changed, err := s.Snapshot(ctx)
			if err != nil || s.IsResizeSupported() != tc.extended {
				t.Fatalf("initial capability = %v; snapshot error %v", s.IsResizeSupported(), err)
			}
			if err := s.Resize(ctx, tc.requested); !errors.Is(err, tc.wantErr) {
				t.Fatalf("Resize returned %v, want %v", err, tc.wantErr)
			}
			if !tc.extended && backend.calls.Load() != 0 {
				t.Fatal("unnegotiated resize reached the server")
			}
			if tc.wantErr != nil {
				if tc.extended {
					// The preceding refusal is not terminal; the next resize succeeds.
					if err := s.Resize(ctx, image.Pt(72, 48)); err != nil {
						t.Fatal(err)
					}
				} else {
					next := picture(64, 40)
					next.Pix[0] = 200
					if err := mem.PublishOwned(next); err != nil {
						t.Fatal(err)
					}
				}
			}
			waitSourceSignal(t, ctx, changed)
			next, _, err := s.Snapshot(ctx)
			want := image.Pt(64, 40)
			if tc.extended {
				want = image.Pt(72, 48)
			}
			if err != nil || next.Sequence <= first.Sequence || next.Buffer.Bounds().Size() != want {
				t.Fatalf("new snapshot = %+v, error %v, want %v", next, err, want)
			}
		})
	}

	t.Run("no reply", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 9*time.Second)
		defer cancel()
		c, peer, _ := connectWireFixture(t, "RFB 003.008\n", ClientConfig{EnableExtendedDesktopSize: true})
		s := NewSource(c)
		startSource(t, ctx, s)
		full := []byte{3, 0, 0, 0, 0, 0, 0, 3, 0, 1}
		incremental := []byte{3, 1, 0, 0, 0, 0, 0, 3, 0, 1}
		assertWireMessage(t, peer, full)
		initial := []byte{0, 0, 0, 2, 0, 0, 0, 0, 0, 3, 0, 1, 0xff, 0xff, 0xfe, 0xcc,
			1, 0, 0, 0, 0, 0, 0, 7, 0, 0, 0, 0, 0, 3, 0, 1, 0, 0, 0, 0,
			0, 0, 0, 0, 0, 3, 0, 1, 0, 0, 0, 0, 10, 0, 0, 0, 20, 0, 0, 0, 30, 0, 0, 0}
		if _, err := peer.Write(initial); err != nil {
			t.Fatal(err)
		}
		assertWireMessage(t, peer, incremental)
		first, changed, err := s.Snapshot(ctx)
		if err != nil || !s.IsResizeSupported() {
			t.Fatalf("initial frame not available: %v", err)
		}
		resizeDone := make(chan error, 1)
		start := time.Now()
		go func() { resizeDone <- s.Resize(ctx, image.Pt(4, 1)) }()
		assertWireMessage(t, peer, []byte{251, 0, 0, 4, 0, 1, 1, 0, 0, 0, 0, 7, 0, 0, 0, 0, 0, 4, 0, 1, 0, 0, 0, 0})
		for _, value := range []byte{40, 50} {
			if value == 50 {
				if err := <-resizeDone; !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 6*time.Second {
					t.Fatalf("resize result %v after %v", err, time.Since(start))
				}
			}
			if _, err := peer.Write([]byte{0, 0, 0, 1, 0, 0, 0, 0, 0, 1, 0, 1, 0, 0, 0, 0, value, 0, 0, 0}); err != nil {
				t.Fatal(err)
			}
			assertWireMessage(t, peer, incremental)
			waitSourceSignal(t, ctx, changed)
			var snap frame.Frame
			snap, changed, err = s.Snapshot(ctx)
			if err != nil || snap.Sequence <= first.Sequence || snap.Buffer.Pix[0] != value {
				t.Fatalf("frame %d during/after unanswered resize: %+v, %v", value, snap, err)
			}
		}
	})
}

func TestSourceDisabledClipboardAndFirstFrameError(t *testing.T) {
	c, peer, _ := connectWireFixture(t, "RFB 003.008\n", ClientConfig{})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	s := NewSource(c)
	startSource(t, ctx, s)
	assertWireMessage(t, peer, []byte{3, 0, 0, 0, 0, 0, 0, 3, 0, 1})
	if err := s.SetClipboard(ctx, desktop.ClipboardContent{Text: "disabled"}); !errors.Is(err, desktop.ErrUnsupportedClipboard) {
		t.Fatalf("disabled clipboard set returned %v", err)
	}
	if _, _, err := s.ClipboardSnapshot(ctx); !errors.Is(err, desktop.ErrUnsupportedClipboard) {
		t.Fatalf("disabled clipboard snapshot returned %v", err)
	}
	peer.Close()
	if f, _, err := s.Snapshot(ctx); f.Buffer != nil || !errors.Is(err, io.EOF) {
		t.Fatalf("first frame should fail without pixels: %+v, %v", f, err)
	}
}

// sourceFixture exposes independently changing clipboard and cursor on a real RFB server.
type sourceFixture struct {
	cursor cursorFixture
	clip   clipboardFixture
}

func (f *sourceFixture) Snapshot(ctx context.Context) (frame.Frame, <-chan struct{}, error) {
	return f.cursor.Desktop.Snapshot(ctx)
}
func (f *sourceFixture) Input(ctx context.Context, ev desktop.Event) error {
	return f.cursor.Desktop.Input(ctx, ev)
}
func (f *sourceFixture) SetClipboard(ctx context.Context, v desktop.ClipboardContent) error {
	return f.clip.SetClipboard(ctx, v)
}
func (f *sourceFixture) ClipboardSnapshot(ctx context.Context) (desktop.ClipboardSnapshot, <-chan struct{}, error) {
	return f.clip.ClipboardSnapshot(ctx)
}
func (f *sourceFixture) CursorSnapshot(ctx context.Context) (desktop.Cursor, <-chan struct{}, error) {
	return f.cursor.CursorSnapshot(ctx)
}

func startSource(t *testing.T, ctx context.Context, source *Source) <-chan error {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	result := make(chan error, 1)
	go func() { result <- source.Run(ctx); close(result) }()
	t.Cleanup(func() { cancel(); <-result })
	return result
}

func waitSourceSignal(t *testing.T, ctx context.Context, signal <-chan struct{}) {
	t.Helper()
	select {
	case <-signal:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func assertSourceInput(t *testing.T, ctx context.Context, events <-chan desktop.Event, want desktop.Event) {
	t.Helper()
	select {
	case got := <-events:
		if got != want {
			t.Fatalf("upstream input %+v, want %+v", got, want)
		}
	case <-ctx.Done():
		t.Fatalf("waiting for %+v: %v", want, ctx.Err())
	}
}

func assertWireMessage(t *testing.T, reader io.Reader, want []byte) {
	t.Helper()
	got := make([]byte, len(want))
	if _, err := io.ReadFull(reader, got); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("wire message %x, want %x: %v", got, want, err)
	}
}

func TestSourceResizeRepaint(t *testing.T) {
	for _, tc := range []struct {
		name                          string
		continuous, split, resizeBack bool
	}{
		{name: "whole repaint"},
		{name: "whole repaint with continuous updates", continuous: true},
		{name: "split repaint", split: true},
		{name: "split repaint with continuous updates", continuous: true, split: true},
		{name: "return to previous size", resizeBack: true},
		{name: "return to previous size with continuous updates", continuous: true, resizeBack: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			c, peer, _ := connectWireFixture(t, "RFB 003.008\n", ClientConfig{EnableExtendedDesktopSize: true, ContinuousUpdates: tc.continuous})
			s := NewSource(c)
			startSource(t, ctx, s)
			assertWireMessage(t, peer, sourceUpdateRequest(3, false))
			if tc.continuous {
				if _, err := peer.Write([]byte{150}); err != nil {
					t.Fatal(err)
				}
				assertWireMessage(t, peer, []byte{150, 1, 0, 0, 0, 0, 0, 3, 0, 1})
			}
			writeSourceFrame(t, peer, sourceRawRect(0, 1, 2, 3))
			if !tc.continuous {
				assertWireMessage(t, peer, sourceUpdateRequest(3, true))
			}
			old, changed, err := s.Snapshot(ctx)
			if err != nil {
				t.Fatal(err)
			}

			writeSourceFrame(t, peer, sourceEDS(0, 0, 4), sourceRawRect(3, 99))
			if tc.continuous {
				assertWireMessage(t, peer, []byte{150, 1, 0, 0, 0, 0, 0, 4, 0, 1})
			}
			assertWireMessage(t, peer, sourceUpdateRequest(4, false))
			select {
			case <-changed:
				t.Fatal("resize update was published before repaint")
			default:
			}

			width := byte(4)
			if tc.resizeBack {
				width = 3
				writeSourceFrame(t, peer, sourceEDS(0, 0, width), sourceRawRect(0, 11, 22, 33))
				if tc.continuous {
					assertWireMessage(t, peer, []byte{150, 1, 0, 0, 0, 0, 0, width, 0, 1})
				}
				assertWireMessage(t, peer, sourceUpdateRequest(width, false))
				writeSourceFrame(t, peer, sourceRawRect(0, 10, 20))
			} else if tc.split {
				writeSourceFrame(t, peer, sourceRawRect(0, 10, 20))
				if !tc.continuous {
					assertWireMessage(t, peer, sourceUpdateRequest(4, true))
				}
				waitSourceSignal(t, ctx, changed)
				first, next, err := s.Snapshot(ctx)
				if err != nil || first.Buffer.Width != 4 || first.Sequence != old.Sequence+1 || first.DamageBase != 0 {
					t.Fatalf("first paint on the new desktop: %+v, %v", first, err)
				}
				changed = next
				writeSourceFrame(t, peer, sourceRawRect(2, 30, 40))
			} else {
				writeSourceFrame(t, peer, sourceRawRect(0, 10, 20, 30, 40))
			}
			if !tc.continuous {
				assertWireMessage(t, peer, sourceUpdateRequest(width, true))
			}
			waitSourceSignal(t, ctx, changed)
			snap, _, err := s.Snapshot(ctx)
			want := []byte{10, 0, 0, 255, 20, 0, 0, 255, 30, 0, 0, 255, 40, 0, 0, 255}
			if tc.resizeBack {
				want = []byte{10, 0, 0, 255, 20, 0, 0, 255, 33, 0, 0, 255}
				if snap.Sequence != old.Sequence+1 || snap.DamageBase != 0 || len(snap.Damage) != 0 {
					t.Fatalf("first paint after resizing back reused the old baseline: %+v", snap)
				}
			}
			if err != nil || snap.Buffer.Width != int(width) || !bytes.Equal(snap.Buffer.Pix, want) {
				t.Fatalf("expected fully painted replacement frame: %+v, %v", snap, err)
			}
			if tc.continuous {
				// The next message must be input, not another refresh request.
				input := make(chan error, 1)
				go func() { input <- s.Input(ctx, desktop.Event{Kind: desktop.Pointer, Position: image.Pt(1, 0)}) }()
				assertWireMessage(t, peer, []byte{5, 0, 0, 1, 0, 0})
				if err := <-input; err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestSourceResizeLateReply(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	c, peer, _ := connectWireFixture(t, "RFB 003.008\n", ClientConfig{EnableExtendedDesktopSize: true})
	s := NewSource(c)
	startSource(t, ctx, s)
	assertWireMessage(t, peer, sourceUpdateRequest(3, false))
	writeSourceFrame(t, peer, sourceEDS(0, 0, 3), sourceRawRect(0, 1, 2, 3))
	assertWireMessage(t, peer, sourceUpdateRequest(3, true))

	firstCtx, expire := context.WithTimeout(ctx, 100*time.Millisecond)
	defer expire()
	first := make(chan error, 1)
	go func() { first <- s.Resize(firstCtx, image.Pt(4, 1)) }()
	assertWireMessage(t, peer, sourceResizeRequest(4))
	if err := <-first; !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("first Resize = %v", err)
	}
	if err := s.Resize(ctx, image.Pt(5, 1)); err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("request was not declined while awaiting a late reply: %v", err)
	}
	writeSourceFrame(t, peer, sourceEDS(1, 2, 3)) // Late rejection of the timed-out request.
	assertWireMessage(t, peer, sourceUpdateRequest(3, true))

	second := make(chan error, 1)
	go func() { second <- s.Resize(ctx, image.Pt(5, 1)) }()
	assertWireMessage(t, peer, sourceResizeRequest(5))
	for _, reason := range []byte{0, 2} {
		// An unrelated layout change can even match the requested dimensions.
		writeSourceFrame(t, peer, sourceEDS(reason, 0, 5), sourceRawRect(0, 1, 2, 3, 4, 5))
		assertWireMessage(t, peer, sourceUpdateRequest(5, reason == 2))
	}
	// Only the explicit rejection of our second request may complete it.
	writeSourceFrame(t, peer, sourceEDS(1, 2, 5))
	assertWireMessage(t, peer, sourceUpdateRequest(5, true))
	if err := <-second; !errors.Is(err, desktop.ErrDisplayModeUnavailable) {
		t.Fatalf("second Resize = %v, want its own rejection", err)
	}
}

func TestSourceResetInputTimeout(t *testing.T) {
	for _, incipientWrite := range []bool{false, true} {
		name := "release blocks"
		if incipientWrite {
			name = "previous input blocks"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			c, peer, _ := connectWireFixture(t, "RFB 003.008\n", ClientConfig{})
			s := NewSource(c)
			runDone := startSource(t, ctx, s)
			assertWireMessage(t, peer, sourceUpdateRequest(3, false))
			input := make(chan error, 1)
			go func() { input <- s.Input(ctx, desktop.Event{Kind: desktop.Key, Keysym: 'a', Down: true}) }()
			write := []byte{4, 1, 0, 0, 0, 0, 0, 'a'}
			if incipientWrite {
				assertWireMessage(t, peer, write[:1]) // The Input call owns the lock and is stuck writing.
			} else {
				assertWireMessage(t, peer, write)
				if err := <-input; err != nil {
					t.Fatal(err)
				}
			}
			resetCtx, stop := context.WithTimeout(ctx, 40*time.Millisecond)
			defer stop()
			reset := make(chan error, 1)
			go func() { reset <- s.ResetInput(resetCtx) }()
			select {
			case err := <-reset:
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("ResetInput = %v", err)
				}
			case <-time.After(500 * time.Millisecond):
				t.Fatal("ResetInput did not unblock after the peer stopped reading")
			}
			if incipientWrite {
				if err := <-input; err == nil {
					t.Fatal("partial write reported success")
				}
			}
			select {
			case <-runDone:
			case <-ctx.Done():
				t.Fatal("connection did not close")
			}
		})
	}
}

func TestSourceTypeTextPreservesHeldShift(t *testing.T) {
	for _, shift := range []byte{0xe1, 0xe2} {
		t.Run(fmt.Sprintf("shift %x", shift), func(t *testing.T) {
			c, peer, _ := connectWireFixture(t, "RFB 003.008\n", ClientConfig{})
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			s := NewSource(c)
			done := make(chan error, 1)
			go func() {
				if err := s.Input(ctx, desktop.Event{Kind: desktop.Key, Keysym: 0xff00 | uint32(shift), Down: true}); err != nil {
					done <- err
					return
				}
				if err := s.TypeText(ctx, "A!中"); err != nil {
					done <- err
					return
				}
				done <- s.ResetInput(ctx)
			}()
			assertWireMessage(t, peer, []byte{4, 1, 0, 0, 0, 0, 0xff, shift})
			for _, key := range [][]byte{{0, 0, 0, 'A'}, {0, 0, 0, '!'}, {1, 0, 0x4e, 0x2d}} {
				assertWireMessage(t, peer, append([]byte{4, 1, 0, 0}, key...))
				assertWireMessage(t, peer, append([]byte{4, 0, 0, 0}, key...))
			}
			assertWireMessage(t, peer, []byte{4, 0, 0, 0, 0, 0, 0xff, shift})
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

// The wire fixture has one scanline and screen ID 7.
func sourceUpdateRequest(width byte, incremental bool) []byte {
	msg := []byte{3, 0, 0, 0, 0, 0, 0, width, 0, 1}
	if incremental {
		msg[1] = 1
	}
	return msg
}
func sourceResizeRequest(width byte) []byte {
	return []byte{251, 0, 0, width, 0, 1, 1, 0, 0, 0, 0, 7, 0, 0, 0, 0, 0, width, 0, 1, 0, 0, 0, 0}
}
func sourceEDS(reason, status, width byte) []byte {
	return []byte{0, reason, 0, status, 0, width, 0, 1, 0xff, 0xff, 0xfe, 0xcc,
		1, 0, 0, 0, 0, 0, 0, 7, 0, 0, 0, 0, 0, width, 0, 1, 0, 0, 0, 0}
}
func sourceRawRect(x byte, blue ...byte) []byte {
	b := []byte{0, x, 0, 0, 0, byte(len(blue)), 0, 1, 0, 0, 0, 0}
	for _, value := range blue {
		b = append(b, value, 0, 0, 0)
	}
	return b
}
func writeSourceFrame(t *testing.T, peer io.Writer, rects ...[]byte) {
	t.Helper()
	msg := []byte{0, 0, 0, byte(len(rects))}
	for _, rect := range rects {
		msg = append(msg, rect...)
	}
	if _, err := peer.Write(msg); err != nil {
		t.Fatal(err)
	}
}

func TestSourcePublicationDemand(t *testing.T) {
	s := &Source{changed: make(chan struct{})}
	ctx := t.Context()
	b := picture(320, 224)
	dirty := image.Rect(3, 5, 22, 12)
	s.publish(frame.Update{Buffer: b, Damage: []image.Rectangle{b.Bounds()}}, nil, false)
	first, _, err := s.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	clear(b.Row(5, 3, 19))
	s.publish(frame.Update{Buffer: b, Damage: []image.Rectangle{dirty}}, nil, false)
	flat, _, err := s.Snapshot(ctx)
	if _, flatStorage := s.latest.Buffer.(*frame.Buffer); !flatStorage {
		t.Fatal("flat-only consumer incurred sparse materialization")
	}
	if err != nil {
		t.Fatal(err)
	}
	assertPixels(t, b, flat.Buffer)
	// The flat-only read should make the next snapshot contiguous;
	// a subsequent row consumer switches back to the shared path.
	px, _, err := s.PixelSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	clear(b.Row(6, 3, 19))
	s.publish(frame.Update{Buffer: b, Damage: []image.Rectangle{dirty}}, nil, false)
	next, _, err := s.PixelSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	assertPixels(t, b, frame.ClonePixels(next.Buffer))
	if !frame.SharesRegion(next.Buffer, px.Buffer, image.Rect(0, 64, 320, 80)) {
		t.Fatal("row demand did not enable storage sharing")
	}
	if first.Sequence+2 != next.Sequence || flat.Sequence+1 != next.Sequence {
		t.Fatal("changed sequence under demand switch")
	}
}
