package host

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	native "github.com/VaalaCat/go-desktop/protocol/session"
	"github.com/VaalaCat/go-desktop/transport/queue"
)

// Every accepted transport byte is retained across backpressure; queue sizes
// intentionally differ from the foreign host's 37-byte transport chunks.
func pumpHost(t *testing.T, a, b *Session, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var ab, ba []byte
	pump := func(from, to *Session, p *[]byte) {
		if len(*p) == 0 {
			var tmp [37]byte
			n := from.Drain(tmp[:])
			*p = append((*p)[:0], tmp[:n]...)
		}
		if len(*p) > 0 {
			n, e := to.Feed(*p)
			if e != nil && e != queue.ErrFull {
				t.Fatal(e)
			}
			*p = (*p)[n:]
		}
	}
	for !ready() {
		pump(a, b, &ab)
		pump(b, a, &ba)
		runtime.Gosched()
		if time.Now().After(deadline) {
			as, _, ae := a.State()
			bs, _, be := b.State()
			t.Fatalf("timeout state %d %v / %d %v", as, ae, bs, be)
		}
	}
	// Transfer any pending accepted/undelivered fragments before returning.
	for len(ab)+len(ba) > 0 {
		pump(a, b, &ab)
		pump(b, a, &ba)
		runtime.Gosched()
		if time.Now().After(deadline) {
			t.Fatal("pending transport stalled")
		}
	}
}
func TestDirectHostFragmentedFramesMetadataAndInput(t *testing.T) {
	opt := Options{Cursor: true, Clipboard: true, Input: true}
	a, e := NewServer(83, 100000, 79, 52, true, opt)
	if e != nil {
		t.Fatal(e)
	}
	defer a.Close()
	b, e := NewClient(101, 100000, true, opt)
	if e != nil {
		t.Fatal(e)
	}
	defer b.Close()
	p := make([]byte, 79*52*4)
	for i := 0; i < len(p); i += 4 {
		p[i], p[i+1], p[i+2], p[i+3] = byte(i), byte(i>>8), byte(i>>4), 255
	}
	if e = a.PublishFrame(p, 79, 52); e != nil {
		t.Fatal(e)
	}
	pumpHost(t, a, b, func() bool { return b.FrameInfo().Sequence >= 2 })
	dst := make([]byte, len(p))
	info, e := b.CopyFrame(dst)
	if e != nil || !bytes.Equal(dst, p) {
		t.Fatal("full frame not exact", e)
	}
	p[0] ^= 255
	if e = a.PublishFrame(p, 79, 52); e != nil {
		t.Fatal(e)
	}
	pumpHost(t, a, b, func() bool { return b.FrameInfo().Sequence > info.Sequence })
	info, e = b.CopyFrame(dst)
	if e != nil || !bytes.Equal(dst, p) {
		t.Fatal("delta not exact", e)
	}
	if e = a.PublishFrame(p, 79, 52); e != nil {
		t.Fatal(e)
	}
	a.source.mu.Lock()
	seq := a.source.current.Sequence
	a.source.mu.Unlock()
	if seq != info.Sequence {
		t.Fatal("identical frame sequence advanced")
	}
	var imagePNG bytes.Buffer
	im := image.NewNRGBA(image.Rect(0, 0, 1, 1))
	im.SetNRGBA(0, 0, color.NRGBA{R: 123, A: 255})
	png.Encode(&imagePNG, im)
	v := desktop.ClipboardContent{Text: "中文😀", PNG: imagePNG.Bytes()}
	if e = b.SendClipboard(v); e != nil {
		t.Fatal(e)
	}
	var ev InputEvent
	pumpHost(t, a, b, func() bool { var ok bool; ev, ok = a.NextInput(); return ok })
	if ev.Kind != desktop.Clipboard || ev.Text != v.Text || !bytes.Equal(ev.PNG, v.PNG) {
		t.Fatal("clipboard input mismatch")
	}
	if e = a.PublishClipboardContent(v); e != nil {
		t.Fatal(e)
	}
	if e = a.PublishCursor([]byte{255, 0, 0, 255}, 1, 1, 9, 8, 0, 0, true); e != nil {
		t.Fatal(e)
	}
	pumpHost(t, a, b, func() bool {
		c, ok := b.Clipboard()
		k, yes := b.Cursor()
		return ok && yes && k.Visible && c.Content.Text == v.Text && bytes.Equal(c.Content.PNG, v.PNG)
	})
	if b.FrameInfo().Sequence != info.Sequence {
		t.Fatal("metadata advanced frame")
	}
	if e = b.SendPhysicalKey(desktop.KeyUsageA, true); e != nil {
		t.Fatal(e)
	}
	pumpHost(t, a, b, func() bool { var ok bool; ev, ok = a.NextInput(); return ok })
	if ev.Kind != PhysicalKey || ev.Keysym != uint32(desktop.KeyUsageA) || !ev.Down {
		t.Fatal("physical key mismatch")
	}
	if e = b.SendText("直接输入"); e != nil {
		t.Fatal(e)
	}
	pumpHost(t, a, b, func() bool { var ok bool; ev, ok = a.NextInput(); return ok })
	if ev.Kind != Text || ev.Text != "直接输入" {
		t.Fatal("typed text mismatch")
	}
	if _, e = b.CopyFrame(make([]byte, 1)); e == nil {
		t.Fatal("short buffer accepted")
	}
}
func TestDirectHostUnauthorizedAndDisabledControl(t *testing.T) {
	if s, e := NewClient(64, 100, false, Options{}); e == nil || s != nil {
		t.Fatal("untrusted client accepted")
	}
	if s, e := NewServer(64, 100, 8, 8, false, Options{}); e == nil || s != nil {
		t.Fatal("untrusted server accepted")
	}
	a, _ := NewServer(83, 100, 8, 8, true, Options{})
	defer a.Close()
	b, _ := NewClient(101, 100, true, Options{Cursor: true, Clipboard: true, Input: true})
	defer b.Close()
	pumpHost(t, a, b, func() bool { return b.FrameInfo().Sequence > 0 })
	if e := b.SendPhysicalKey(desktop.KeyUsageA, true); e == nil {
		t.Fatal("disabled physical key allowed")
	}
	if e := b.SendClipboard(desktop.ClipboardContent{Text: "x"}); e == nil {
		t.Fatal("disabled clipboard allowed")
	}
	if _, ok := b.Cursor(); ok {
		t.Fatal("disabled cursor advertised")
	}
}

func serveHostPeer(t *testing.T, capacity int, source desktop.Source, cfg native.ServerConfig) *Session {
	t.Helper()
	peer, ctx, err := newSession(capacity, 0, true, Options{})
	if err != nil {
		t.Fatal(err)
	}
	peer.status = Ready
	cfg.TrustedStream = true
	done := make(chan struct{})
	go func() { defer close(done); peer.finish(native.NewServer(source, cfg).ServeConn(ctx, peer.stream)) }()
	t.Cleanup(func() { peer.Close(); <-done })
	return peer
}

type hostArrival struct {
	event desktop.Event
	at    time.Time
}

type hostControlFixture struct {
	*memory.Desktop
	inputs   chan hostArrival
	rejected *atomic.Int32
}

func (d hostControlFixture) Input(ctx context.Context, event desktop.Event) error {
	if event.Kind == desktop.Key && event.Keysym >= 2000 {
		d.rejected.Add(1)
		return fmt.Errorf("%w: key %d", desktop.ErrUnsupportedInput, event.Keysym)
	}
	select {
	case d.inputs <- hostArrival{event, time.Now()}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (hostControlFixture) ClipboardSnapshot(context.Context) (desktop.ClipboardSnapshot, <-chan struct{}, error) {
	return desktop.ClipboardSnapshot{}, nil, nil
}
func (hostControlFixture) SetClipboard(context.Context, desktop.ClipboardContent) error {
	return desktop.ErrUnsupportedClipboard
}
func (hostControlFixture) Resize(context.Context, image.Point) error {
	return desktop.ErrUnsupportedDisplayMode
}

func newHostControlFixture(t *testing.T) hostControlFixture {
	t.Helper()
	b, err := frame.New(32, 24, 0)
	if err != nil {
		t.Fatal(err)
	}
	d, err := memory.NewOwned(b)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return hostControlFixture{d, make(chan hostArrival, 256), new(atomic.Int32)}
}

func TestHostOperationError(t *testing.T) {
	for _, tc := range []struct {
		name     string
		refusals int
		want     error
	}{
		{"clipboard", 0, desktop.ErrUnsupportedClipboard},
		{"resize", 0, native.ErrUnsupported},
		{"40-key-refusals", 40, desktop.ErrUnsupportedInput},
		{"140-key-refusals", 140, desktop.ErrUnsupportedInput},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				source := newHostControlFixture(t)
				peer := serveHostPeer(t, 1<<16, source, native.ServerConfig{AllowInput: true, AllowClipboard: true, AllowResize: true})
				client, err := NewClient(1<<16, 1000, true, Options{Input: true, Clipboard: true, Resize: true})
				if err != nil {
					t.Fatal(err)
				}
				defer client.Close()
				pumpHost(t, peer, client, func() bool { return client.FrameInfo().Sequence == 1 })
				if _, err := client.CopyFrame(make([]byte, 32*24*4)); err != nil {
					t.Fatal(err)
				}
				var refused error
				if tc.name == "resize" {
					done := make(chan error, 1)
					ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					defer cancel()
					go func() { done <- client.ResizeDesktop(ctx, image.Pt(40, 20)) }()
					pumpHost(t, peer, client, func() bool {
						select {
						case refused = <-done:
							return true
						default:
							return false
						}
					})
				} else if tc.name == "clipboard" {
					if err := client.SendClipboard(desktop.ClipboardContent{Text: "reject this"}); err != nil {
						t.Fatal(err)
					}
					pumpHost(t, peer, client, func() bool { refused = client.TakeOperationError(); return refused != nil })
				} else {
					press := desktop.Event{Kind: desktop.Key, Keysym: 97, Down: true}
					if err := client.SendInput(press); err != nil {
						t.Fatal(err)
					}
					pumpHost(t, peer, client, func() bool { return len(source.inputs) > 0 })
					if got := (<-source.inputs).event; got != press {
						t.Fatal(got, press)
					}
					for i := range tc.refusals {
						if err := client.SendInput(desktop.Event{Kind: desktop.Key, Keysym: uint32(2000 + i), Down: true}); err != nil {
							t.Fatalf("rejectable input %d not queued: %v", i, err)
						}
						if tc.refusals > 40 {
							// Keep the command queue empty, but never drain operation errors.
							pumpHost(t, peer, client, func() bool { return source.rejected.Load() == int32(i+1) })
						}
					}
					// The receiver must accept and dispatch the release even with unread errors.
					release := press
					release.Down = false
					if err := client.SendInput(release); err != nil {
						t.Fatal("release rejected:", err)
					}
					pumpHost(t, peer, client, func() bool {
						return len(source.inputs) > 0
					})
					if got := (<-source.inputs).event; got != release || source.rejected.Load() != int32(tc.refusals) {
						t.Fatal(got, release, source.rejected.Load())
					}
					// The release reaches the source before its reply and the previous
					// failure notifications have necessarily reached the host queue.
					pumpHost(t, peer, client, func() bool {
						synctest.Wait()
						_, a, _ := peer.State()
						return a.OutputReady == 0
					})
					for i := tc.refusals - 32; i < tc.refusals; i++ {
						pumpHost(t, peer, client, func() bool { refused = client.TakeOperationError(); return refused != nil })
						if want := fmt.Sprintf("key %d", 2000+i); !errors.Is(refused, tc.want) || !strings.HasSuffix(refused.Error(), want) {
							t.Fatal(refused, want)
						}
					}
				}
				if !errors.Is(refused, tc.want) || client.TakeOperationError() != nil {
					t.Fatal(refused)
				}
				b, _ := frame.New(40, 20, 0)
				if err := source.PublishOwned(b); err != nil {
					t.Fatal(err)
				}
				pumpHost(t, peer, client, func() bool { return client.FrameInfo().Sequence == 2 })
				if info, err := client.CopyFrame(make([]byte, len(b.Pix))); err != nil || info.Width != 40 || info.Height != 20 {
					t.Fatal(info, err)
				}
				for _, event := range []desktop.Event{{Kind: desktop.Key, Keysym: 97, Down: false}, {Kind: desktop.Pointer, Position: image.Pt(12, 8), Buttons: 1}} {
					if err := client.SendInput(event); err != nil {
						t.Fatal(err)
					}
					pumpHost(t, peer, client, func() bool { return len(source.inputs) > 0 })
					if got := (<-source.inputs).event; got != event {
						t.Fatal(got, event)
					}
				}
				if err := client.TakeOperationError(); err != nil {
					t.Fatal(err)
				}
			})
		})
	}
}

func TestHostInputPipeline(t *testing.T) {
	source := newHostControlFixture(t)
	peer := serveHostPeer(t, 1<<16, source, native.ServerConfig{AllowInput: true})
	client, err := NewClient(1<<16, 1000, true, Options{Input: true})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	const delay = 50 * time.Millisecond
	type flight struct {
		bytes []byte
		due   time.Time
	}
	type link struct {
		from, to *Session
		flight   []flight
	}
	links := []link{{from: client, to: peer}, {from: peer, to: client}}
	stop, pumped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(pumped)
		tick := time.NewTicker(time.Millisecond)
		defer tick.Stop()
		var b [4096]byte
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
				now := time.Now()
				for i := range links {
					l := &links[i]
					for len(l.flight) > 0 && !l.flight[0].due.After(now) {
						queued := &l.flight[0]
						n, _ := l.to.Feed(queued.bytes)
						queued.bytes = queued.bytes[n:]
						if len(queued.bytes) != 0 {
							break
						}
						l.flight[0] = flight{}
						l.flight = l.flight[1:]
					}
					if n := l.from.Drain(b[:]); n > 0 {
						l.flight = append(l.flight, flight{bytes.Clone(b[:n]), now.Add(delay)})
					}
				}
			}
		}
	}()
	defer func() { close(stop); <-pumped }()
	deadline := time.After(8 * time.Second)
	for client.FrameInfo().Sequence == 0 {
		select {
		case <-deadline:
			t.Fatal("host did not handshake")
		case <-time.After(time.Millisecond):
		}
	}
	const interval = 25 * time.Millisecond
	want := func(i int) desktop.Event {
		return desktop.Event{Kind: desktop.Key, Keysym: uint32(100 + i/2), Down: i%2 == 0}
	}
	start := time.Now()
	for i := range 200 {
		time.Sleep(time.Until(start.Add(time.Duration(i+1) * interval)))
		if err := client.SendInput(want(i)); err != nil {
			t.Fatalf("enqueue %d: %v", i, err)
		}
	}
	var last time.Time
	for i := range 200 {
		select {
		case <-deadline:
			t.Fatalf("only received %d of 200 events", i)
		case received := <-source.inputs:
			if received.event != want(i) {
				t.Fatalf("event %d: %+v", i, received.event)
			}
			last = received.at
		}
	}
	lag := last.Sub(start.Add(5 * time.Second))
	t.Logf("100ms RTT, 200 ordered events, final release lag %v", lag)
	if lag > 300*time.Millisecond {
		t.Fatal("final release too late", lag)
	}
}

type refusedMetadataFixture struct {
	hostControlFixture
	available atomic.Bool
}

func (s *refusedMetadataFixture) ClipboardSnapshot(context.Context) (desktop.ClipboardSnapshot, <-chan struct{}, error) {
	if !s.available.Load() {
		return desktop.ClipboardSnapshot{}, nil, desktop.ErrUnsupportedClipboard
	}
	return desktop.ClipboardSnapshot{Sequence: 1, Content: desktop.ClipboardContent{Text: "recovered"}}, nil, nil
}
func (s *refusedMetadataFixture) CursorSnapshot(context.Context) (desktop.Cursor, <-chan struct{}, error) {
	if !s.available.Load() {
		return desktop.Cursor{}, nil, desktop.ErrCursorUnavailable
	}
	return desktop.Cursor{Position: image.Pt(4, 5), ShapeID: 1, Shape: image.NewNRGBA(image.Rect(0, 0, 1, 1)), Visible: true}, nil, nil
}

func TestHostMetadataReadRefusal(t *testing.T) {
	for _, tc := range []struct {
		name         string
		clipboard    bool
		notification []byte
	}{
		{"clipboard", true, []byte{4, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 8, 0, 0, 0, 0, 0, 0, 0, 1}},
		{"cursor", false, []byte{5, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := &refusedMetadataFixture{hostControlFixture: newHostControlFixture(t)}
			peer := serveHostPeer(t, 83, source, native.ServerConfig{AllowClipboard: true, AllowInput: true})
			client, err := NewClient(101, 1000, true, Options{Clipboard: tc.clipboard, Cursor: !tc.clipboard, Input: true})
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			var refused error
			pumpHost(t, peer, client, func() bool {
				refused = client.TakeOperationError()
				st, _, _ := client.State()
				return refused != nil || st == Closed || st == Failed
			})
			want := native.ErrUnsupported
			if !tc.clipboard {
				want = desktop.ErrCursorUnavailable
			}
			if !errors.Is(refused, want) || client.TakeOperationError() != nil {
				t.Fatal("expected one recoverable read failure", refused)
			}
			pumpHost(t, peer, client, func() bool { return client.FrameInfo().Sequence == 1 })
			if _, err := client.CopyFrame(make([]byte, 32*24*4)); err != nil {
				t.Fatal(err)
			}
			if err := client.SendInput(desktop.Event{Kind: desktop.Key, Keysym: 97}); err != nil {
				t.Fatal(err)
			}
			pumpHost(t, peer, client, func() bool { return len(source.inputs) > 0 })
			source.available.Store(true)
			// The fixture's failing watcher has stopped. Send a valid peer notification
			// to verify that the client is still subscribed and refetches the metadata.
			if _, err := peer.stream.Write(tc.notification); err != nil {
				t.Fatal(err)
			}
			pumpHost(t, peer, client, func() bool {
				if tc.clipboard {
					v, ok := client.Clipboard()
					return ok && v.Content.Text == "recovered"
				}
				v, ok := client.Cursor()
				return ok && v.Position == image.Pt(4, 5)
			})
			if err := client.TakeOperationError(); err != nil {
				t.Fatal("read reported twice", err)
			}
		})
	}
}

func TestHostPendingPictureTermination(t *testing.T) {
	for _, videoOnly := range []bool{false, true} {
		for _, malformed := range []bool{false, true} {
			t.Run(fmt.Sprintf("video=%t/malformed=%t", videoOnly, malformed), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					var peer, client *Session
					var err error
					var ready func() bool
					if videoOnly {
						data, e := os.ReadFile("../../../codec/h264/hwcodec/testdata/synthetic-2frames.h264")
						if e != nil {
							t.Fatal(e)
						}
						surface, e := frame.NewSurface(frame.SurfaceDesc{Kind: frame.SurfaceCVPixelBuffer, Size: image.Pt(320, 180), Format: frame.SurfaceNV12}, 42, nil, func() {})
						if e != nil {
							t.Fatal(e)
						}
						defer surface.Close()
						peer = serveHostPeer(t, 1<<16, &videoFixture{surface: surface}, native.ServerConfig{NativeVideoOnly: true, VideoEncoder: func(context.Context, image.Point) (h264.SurfaceEncoder, error) { return fixtureEncoder{data}, nil }})
						client, err = NewVideoClient(1<<16, 100000, true, Options{})
						ready = func() bool { _, ok := client.VideoInfo(); return ok }
					} else {
						peer = serveHostPeer(t, 1<<16, newHostControlFixture(t), native.ServerConfig{})
						client, err = NewClient(1<<16, 1000, true, Options{})
						ready = func() bool { return client.FrameInfo().Sequence == 1 }
					}
					if err != nil {
						t.Fatal(err)
					}
					defer client.Close()
					pumpHost(t, peer, client, ready)
					// Finish the prefetched wire response; EOF here is not a partial packet.
					pumpHost(t, peer, client, func() bool {
						synctest.Wait()
						_, a, _ := peer.State()
						_, b, _ := client.State()
						return a.OutputReady+b.OutputReady == 0
					})
					if malformed {
						if _, err := client.Feed([]byte{1, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}); err != nil {
							t.Fatal(err)
						}
					} else {
						client.EndInput()
					}
					synctest.Wait()
					st, _, err := client.State()
					if malformed && (st != Failed || !errors.Is(err, native.ErrProtocol)) || !malformed && (st != Closed || err != nil) {
						t.Fatal(st, err)
					}
				})
			})
		}
	}
}

// onChangePump moves wire data only when a host callback says there is work.
func onChangePump(t *testing.T, a, b *Session) func(string, func() bool) {
	t.Helper()
	wake := make(chan struct{}, 1)
	notify := func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
	a.OnChange(notify)
	b.OnChange(notify)
	var ab, ba []byte
	transfer := func(from, to *Session, pending *[]byte) bool {
		if len(*pending) == 0 {
			var tmp [113]byte
			*pending = append((*pending)[:0], tmp[:from.Drain(tmp[:])]...)
		}
		if len(*pending) == 0 {
			return false
		}
		n, err := to.Feed(*pending)
		if err != nil && !errors.Is(err, queue.ErrFull) {
			t.Fatal(err)
		}
		*pending = (*pending)[n:]
		return n != 0
	}
	return func(label string, ready func() bool) {
		t.Helper()
		timer := time.NewTimer(time.Second)
		defer timer.Stop()
		for !ready() {
			forward, backward := transfer(a, b, &ab), transfer(b, a, &ba)
			if !forward && !backward {
				select {
				case <-wake:
				case <-timer.C:
					t.Fatalf("no notification for %s", label)
				}
			}
		}
	}
}

func TestOnChangeDeliversVisualMetadataInputAndExtension(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		opt := Options{Cursor: true, Clipboard: true, Input: true, Files: true, AllowJPEG: true}
		opt.FileClipboard = native.NewFileClipboard(native.FileClipboardOptions{AllowDownload: true})
		server, err := NewServer(43, 0, 48, 36, true, opt)
		if err != nil {
			t.Fatal(err)
		}
		defer server.Close()
		client, err := NewHybridClient(67, 0, true, opt)
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		until := onChangePump(t, server, client)
		until("ready and visual", func() bool { st, _, _ := client.State(); _, ok := client.VisualInfo(); return st == Ready && ok })
		first, err := client.TakeVisual()
		if err != nil || first.Mode != native.VisualLossless {
			t.Fatal(first.Mode, err)
		}
		if err := server.PublishCursor([]byte{255, 0, 0, 255}, 1, 1, 7, 8, 0, 0, true); err != nil {
			t.Fatal(err)
		}
		until("independent cursor", func() bool { cur, ok := client.Cursor(); return ok && cur.Visible && cur.Position == image.Pt(7, 8) })
		if err := server.PublishClipboard("metadata without pixels"); err != nil {
			t.Fatal(err)
		}
		until("clipboard", func() bool {
			clip, ok := client.Clipboard()
			return ok && clip.Content.Text == "metadata without pixels"
		})
		if client.FrameInfo().Sequence != first.Sequence() {
			t.Fatal("metadata caused a new picture")
		}
		if err := client.SendInput(desktop.Event{Kind: desktop.Key, Keysym: 98, Down: true}); err != nil {
			t.Fatal(err)
		}
		until("server input", func() bool { ev, ok := server.NextInput(); return ok && ev.Keysym == 98 && ev.Down })
		if err := client.BeginExtension(ExtensionRequest{Operation: "file-read", Generation: 42, Length: 8}, nil); err != nil {
			t.Fatal(err)
		}
		var result ExtensionResult
		until("extension", func() bool { var err error; result, err = client.TakeExtension(); return err == nil })
		if !strings.Contains(string(result.Metadata), `"error_code":"file_stale"`) {
			t.Fatalf("missing structured file error: %s", result.Metadata)
		}
		// Replace the transport pump and keep output full. The command dequeue
		// must wake the host even if the protocol writer cannot make progress.
		wake := make(chan struct{}, 1)
		client.OnChange(func() {
			select {
			case wake <- struct{}{}:
			default:
			}
		})
		_, state, _ := client.State()
		if _, err := client.stream.Write(make([]byte, 67-state.OutputReady)); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		select {
		case <-wake:
		default:
		}
		if err := client.SendInput(desktop.Event{Kind: desktop.Key, Keysym: 98}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		select {
		case <-wake:
		default:
			t.Fatal("input dequeue did not wake client while transport output was blocked")
		}
	})
}

func TestOnChangeDeliversOperationErrorAndTerminalState(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		source := &refusedMetadataFixture{hostControlFixture: newHostControlFixture(t)}
		peer := serveHostPeer(t, 73, source, native.ServerConfig{})
		client, err := NewClient(53, 0, true, Options{Cursor: true})
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		until := onChangePump(t, peer, client)
		until("operation error", func() bool { return errors.Is(client.TakeOperationError(), desktop.ErrCursorUnavailable) })
		terminal := make(chan Status, 1)
		client.OnChange(func() {
			st, _, _ := client.State()
			client.Drain(make([]byte, 16))
			if st == Closed || st == Failed {
				client.Close()
				terminal <- st
			}
		})
		client.EndInput()
		select {
		case <-terminal:
		case <-time.After(time.Second):
			t.Fatal("no terminal callback, or reentrant Close deadlocked")
		}
	})
}

func TestInitialColorDepthBeforeFirstPicture(t *testing.T) {
	for _, tc := range []struct {
		name      string
		depth     frame.ColorDepth
		supported bool
		want      [4]byte
	}{
		{"original", frame.ColorDepthOriginal, true, [4]byte{122, 128, 237, 255}},
		{"remembered", frame.ColorDepthOffice, true, [4]byte{102, 153, 255, 255}},
		{"unsupported", frame.ColorDepthOffice, false, [4]byte{122, 128, 237, 255}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, _ := frame.New(32, 24, 0)
			for i := 0; i < len(b.Pix); i += 4 {
				copy(b.Pix[i:], []byte{122, 128, 237, 255})
			}
			d, err := memory.NewOwned(b)
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			var source desktop.Source = d
			if tc.supported {
				source = hostColorSource{d, b}
			}
			peer := serveHostPeer(t, 1<<16, source, native.ServerConfig{})
			client, err := NewClient(1<<16, 1000, true, Options{InitialColorDepth: tc.depth})
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			pumpHost(t, peer, client, func() bool { return client.FrameInfo().Sequence != 0 })
			pixels := make([]byte, len(b.Pix))
			info, err := client.CopyFrame(pixels)
			if err != nil || [4]byte(pixels) != tc.want {
				t.Fatalf("first picture: sequence=%d pixel=%v err=%v", info.Sequence, pixels[:4], err)
			}
		})
	}
}

type hostColorSource struct {
	*memory.Desktop
	original *frame.Buffer
}

func (s hostColorSource) SetColorDepth(_ context.Context, depth frame.ColorDepth) error {
	pixels, err := depth.ReduceColors(s.original)
	if err != nil {
		return err
	}
	return s.PublishOwned((frame.PixelFrame{Buffer: pixels}).Materialize().Buffer)
}
