package rfb

import (
	"bytes"
	"compress/zlib"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"math/rand"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/protocol/rfb/internal/wire"
)

func clipboardImage(t *testing.T, seed int64) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 96, 64))
	rand.New(rand.NewSource(seed)).Read(img.Pix)
	var b bytes.Buffer
	if e := png.Encode(&b, img); e != nil {
		t.Fatal(e)
	}
	return b.Bytes()
}
func sameImage(t *testing.T, a, b []byte) bool {
	t.Helper()
	if len(a) == 0 || len(b) == 0 {
		return len(a) == len(b)
	}
	x, e := png.Decode(bytes.NewReader(a))
	if e != nil {
		t.Fatal(e)
	}
	y, e := png.Decode(bytes.NewReader(b))
	if e != nil {
		t.Fatal(e)
	}
	if x.Bounds() != y.Bounds() {
		return false
	}
	for j := 0; j < x.Bounds().Dy(); j++ {
		for i := 0; i < x.Bounds().Dx(); i++ {
			if color.NRGBAModel.Convert(x.At(i, j)) != color.NRGBAModel.Convert(y.At(i, j)) {
				return false
			}
		}
	}
	return true
}
func waitClipboardContent(t *testing.T, ctx context.Context, source desktop.ClipboardSource, want desktop.ClipboardContent) desktop.ClipboardSnapshot {
	t.Helper()
	for {
		snap, ch, e := source.ClipboardSnapshot(ctx)
		if e != nil {
			t.Fatal(e)
		}
		if snap.Sequence != 0 && snap.Content.Text == want.Text && sameImage(t, snap.Content.PNG, want.PNG) {
			return snap
		}
		select {
		case <-ctx.Done():
			t.Fatalf("clipboard mismatch: text=%q png=%d want=%q png=%d", snap.Content.Text, len(snap.Content.PNG), want.Text, len(want.PNG))
		case <-ch:
		}
	}
}
func TestExtendedClipboardRoundTrip(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	m, e := memory.New(picture(32, 32))
	if e != nil {
		t.Fatal(e)
	}
	defer m.Close()
	f := &clipboardFixture{Desktop: m, ch: make(chan struct{})}
	initial := desktop.ClipboardContent{Text: "服务端\n你好😀", PNG: clipboardImage(t, 11)}
	if e = f.SetClipboard(ctx, initial); e != nil {
		t.Fatal(e)
	}
	a, b := net.Pipe()
	server := NewServer(f, ServerConfig{AllowNone: true, AllowClipboard: true, ReadOnly: true})
	done := make(chan error, 1)
	go func() { done <- server.ServeConn(ctx, fragmented{a, 7}) }()
	c, e := Connect(ctx, fragmented{b, 5}, ClientConfig{AllowNone: true, EnableClipboard: true, LegacyClipboardUTF8Fallback: true})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	reading := make(chan error, 1)
	go func() { _, e := c.ReadUpdate(); reading <- e }()
	first := waitClipboardContent(t, ctx, c, initial)
	if !c.ExtendedClipboardSupported() {
		t.Fatal("caps not negotiated")
	}
	first.Content.PNG[0] ^= 255
	if s, _, e := c.ClipboardSnapshot(ctx); e != nil || !sameImage(t, s.Content.PNG, initial.PNG) {
		t.Fatal("borrowed clipboard data")
	}
	// Explicit Peek exercises Notify -> Request -> Provide independently of
	// pixel update requests.
	peek, e := encodeExtendedClipboard(msgCutText, clipExtended{flags: clipPeek}, c.limits)
	if e != nil {
		t.Fatal(e)
	}
	if e = c.send(peek); e != nil {
		t.Fatal(e)
	}
	back := desktop.ClipboardContent{Text: "客户端\né🦉", PNG: clipboardImage(t, 21)}
	if e = c.SetClipboard(ctx, back); e != nil {
		t.Fatal(e)
	}
	waitClipboardContent(t, ctx, f, back)
	time.Sleep(50 * time.Millisecond)
	if s, _, e := c.ClipboardSnapshot(ctx); e != nil || s.Sequence != first.Sequence {
		t.Fatal("remote echo or duplicate peek changed sequence", s, e)
	}
	if e = f.SetClipboard(ctx, desktop.ClipboardContent{Text: "结束"}); e != nil {
		t.Fatal(e)
	}
	waitClipboardContent(t, ctx, c, desktop.ClipboardContent{Text: "结束"})
	if e = c.Request(image.Rect(0, 0, 32, 32), false); e != nil {
		t.Fatal(e)
	}
	select {
	case e = <-reading:
		if e != nil {
			t.Fatal(e)
		}
	case <-ctx.Done():
		t.Fatal("frame blocked by clipboard")
	}
	c.Close()
	<-done
	t.Log("fragmented RFB: caps/notify/request/provide/peek, bidirectional Unicode and DIBv5 image pixels, dedup and independent framebuffer")
}
func TestExtendedClipboardWireValidation(t *testing.T) {
	l := Limits{MaxText: 16}.normalized()
	good, e := encodeExtendedClipboard(msgCutText, clipExtended{flags: clipProvide | clipText, content: desktop.ClipboardContent{Text: "中\nA"}}, l)
	if e != nil {
		t.Fatal(e)
	}
	text, x, e := readCutText(bytes.NewReader(good[4:]), l)
	if e != nil || text != "" || x == nil || x.content.Text != "中\nA" {
		t.Fatal(text, x, e)
	}
	provide := func(data []byte, flush bool) []byte {
		var buf bytes.Buffer
		var flags [4]byte
		wire.Put32(flags[:], clipProvide|clipText)
		buf.Write(flags[:])
		w := zlib.NewWriter(&buf)
		w.Write(data)
		if flush {
			w.Flush()
		} else {
			w.Close()
		}
		return buf.Bytes()
	}
	validRaw := []byte{0, 0, 0, 4, 'A', '\r', '\n', 0}
	fullFlush := provide(validRaw, true)
	if ext, e := decodeExtendedClipboard(fullFlush, l); e != nil || ext.content.Text != "A\n" {
		t.Fatal("full-flush compatibility", ext, e)
	}
	checked := append([]byte(nil), good[8:]...)
	checked[len(checked)-1] ^= 1
	bad := [][]byte{
		{}, {0, 0, 0, 0}, {0x0a, 0, 0, 1}, {0x01, 0, 0, 1}, {0x10, 0, 0, 0x10},
		append(append([]byte(nil), good[8:]...), 1),
		checked,
		provide([]byte{0, 0, 0, 4, 'a', 0, 'b', 0}, false),
		provide([]byte{0, 0, 0, 3, 'a', 'b', 'c'}, false),
		provide([]byte{0, 0, 0, 100}, false),
		provide(append(validRaw, 42), false),
		fullFlush[:len(fullFlush)-1],
	}
	for i, p := range bad {
		if _, e = decodeExtendedClipboard(p, l); e == nil {
			t.Fatalf("accepted malformed %d %x", i, p)
		}
	}
	if _, _, e = readCutText(bytes.NewReader([]byte{0x80, 0, 0, 0}), l); e == nil {
		t.Fatal("accepted signed MinInt32")
	}
	if _, _, e = readCutText(bytes.NewReader([]byte{0, 0, 0, 17}), l); e == nil {
		t.Fatal("accepted excessive classic text")
	}
}
func TestExtendedClipboardPermissions(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	m, e := memory.New(picture(8, 8))
	if e != nil {
		t.Fatal(e)
	}
	defer m.Close()
	a, b := net.Pipe()
	go NewServer(m, ServerConfig{AllowNone: true}).ServeConn(ctx, a)
	c, e := Connect(ctx, b, ClientConfig{AllowNone: true})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	if e = c.SetClipboard(ctx, desktop.ClipboardContent{Text: "private"}); !errors.Is(e, desktop.ErrUnsupportedClipboard) {
		t.Fatal(e)
	}
	if c.ExtendedClipboardSupported() {
		t.Fatal("clipboard default enabled")
	}
}

type surfaceClipboardFixture struct {
	*surfaceFixtureSource
	clip *clipboardFixture
}

func (s *surfaceClipboardFixture) ClipboardSnapshot(ctx context.Context) (desktop.ClipboardSnapshot, <-chan struct{}, error) {
	return s.clip.ClipboardSnapshot(ctx)
}
func (s *surfaceClipboardFixture) SetClipboard(ctx context.Context, v desktop.ClipboardContent) error {
	return s.clip.SetClipboard(ctx, v)
}
func TestExtendedClipboardNativeSurfaceLoop(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	src := &surfaceClipboardFixture{surfaceFixtureSource: &surfaceFixtureSource{}, clip: &clipboardFixture{ch: make(chan struct{})}}
	size := image.Pt(320, 180)
	src.publish(t, size, 1, nil)
	defer src.store.Close()
	packets := packetsFixture(t)
	var calls, resets, encoderCloses, decoderCloses, decoderReleased atomic.Int32
	initial := desktop.ClipboardContent{Text: "native 视频", PNG: clipboardImage(t, 31)}
	if e := src.SetClipboard(ctx, initial); e != nil {
		t.Fatal(e)
	}
	left, right := net.Pipe()
	server := NewServer(src, ServerConfig{AllowNone: true, AllowClipboard: true, H264SurfaceEncoder: func(context.Context, image.Point) (h264.SurfaceEncoder, error) {
		return &surfaceFixtureEncoder{packets: packets, calls: &calls, resets: &resets, closes: &encoderCloses}, nil
	}})
	done := make(chan error, 1)
	go func() { done <- server.ServeConn(ctx, fragmented{left, 9}) }()
	c, e := Connect(ctx, fragmented{right, 7}, ClientConfig{AllowNone: true, EnableClipboard: true, H264SurfaceDecoder: func(_ context.Context, size image.Point) (h264.SurfaceDecoder, error) {
		return &surfaceFixtureDecoder{packets: packets, size: size, closed: &decoderCloses, released: &decoderReleased}, nil
	}})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	read := make(chan error, 1)
	go func() {
		u, e := c.ReadSurfaceUpdate()
		if e == nil {
			e = u.Close()
		}
		read <- e
	}()
	waitClipboardContent(t, ctx, c, initial)
	back := desktop.ClipboardContent{Text: "native 返回", PNG: clipboardImage(t, 32)}
	if e = c.SetClipboard(ctx, back); e != nil {
		t.Fatal(e)
	}
	waitClipboardContent(t, ctx, src, back)
	if e = c.Request(image.Rectangle{Max: size}, false); e != nil {
		t.Fatal(e)
	}
	select {
	case e = <-read:
		if e != nil {
			t.Fatal(e)
		}
	case <-ctx.Done():
		t.Fatal("surface blocked")
	}
	if src.cpu.Load() != 0 || c.buffer != nil || calls.Load() != 1 {
		t.Fatal("native clipboard path fell back to CPU video")
	}
	c.Close()
	<-done
	t.Log("strict native surface loop metadata bidirectional, no CPU framebuffer")
}

func TestClassicClipboardUTF8(t *testing.T) {
	for _, tc := range []struct {
		name, wireText, want string
		fallback             bool
	}{
		{"disabled", "中文", "ä¸\u00adæ\u0096\u0087", false},
		{"valid UTF-8", "中文", "中文", true},
		{"Latin-1", "\xe9", "é", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, peer, _ := connectWireFixture(t, "RFB 003.008\n", ClientConfig{EnableClipboard: true, LegacyClipboardUTF8Fallback: tc.fallback})
			_, changed, err := c.ClipboardSnapshot(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { _, err := c.ReadUpdate(); done <- err }()
			if err := writeServerCutText(peer, []byte(tc.wireText)); err != nil {
				t.Fatal(err)
			}
			select {
			case <-changed:
			case <-time.After(time.Second):
				t.Fatal("classic clipboard did not notify while framebuffer was idle")
			}
			snap, _, err := c.ClipboardSnapshot(context.Background())
			if err != nil || snap.Content.Text != tc.want {
				t.Fatalf("clipboard = %q, %v; want %q", snap.Content.Text, err, tc.want)
			}
			peer.Close()
			<-done
		})
	}
}

func TestClipboardCapsFallback(t *testing.T) {
	const libVNCCaps = clipCaps | clipRequest | clipPeek | clipProvide | clipText
	for _, tc := range []struct {
		name     string
		flags    uint32
		max      uint32
		extended bool
	}{
		{"LibVNCServer 0.9.x profile", libVNCCaps, 1 << 20, false},
		{"text-only peer supports Notify", libVNCCaps | clipNotify, 1 << 20, true},
		{"other text-only peer", libVNCCaps, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, peer, _ := connectWireFixture(t, "RFB 003.008\n", ClientConfig{EnableClipboard: true})
			read := make(chan error, 1)
			go func() {
				update, err := c.ReadUpdate()
				if err == nil && (update.Buffer.Bounds().Size() != image.Pt(3, 1) || len(update.Damage) != 1 || !bytes.Equal(update.Buffer.Pix[:4], []byte{1, 2, 3, 255})) {
					err = errors.New("unexpected framebuffer update")
				}
				read <- err
			}()
			defer peer.Close()
			caps, err := encodeExtendedClipboard(3, clipExtended{flags: tc.flags, sizes: [16]uint32{tc.max}}, c.limits)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = peer.Write(caps); err != nil {
				t.Fatal(err)
			}
			var header [4]byte
			if err = wire.Read(peer, header[:]); err != nil || header[0] != msgCutText {
				t.Fatalf("reply to caps: %x, %v", header, err)
			}
			_, reply, err := readCutText(peer, c.limits, true)
			want := clipCaps
			if tc.extended {
				want = clipCapabilities().flags
			}
			if err != nil || reply == nil || reply.flags != want || c.ExtendedClipboardSupported() != tc.extended {
				t.Fatalf("reply to caps: %+v, %v; want flags %#x", reply, err, want)
			}
			if tc.extended {
				return
			}
			if err = c.SetClipboard(t.Context(), desktop.ClipboardContent{Text: "中文"}); !errors.Is(err, desktop.ErrUnsupportedClipboard) {
				t.Fatalf("classic Unicode clipboard: %v", err)
			}
			sent := make(chan error, 1)
			go func() { sent <- c.SetClipboard(t.Context(), desktop.ClipboardContent{Text: "plain ASCII"}) }()
			if err = wire.Read(peer, header[:]); err != nil || header[0] != msgCutText {
				t.Fatalf("classic clipboard header: %x, %v", header, err)
			}
			text, ext, err := readCutText(peer, c.limits)
			if err != nil || ext != nil || text != "plain ASCII" {
				t.Fatalf("classic clipboard: %q, %+v, %v", text, ext, err)
			}
			if err = <-sent; err != nil {
				t.Fatal(err)
			}
			notify, err := encodeExtendedClipboard(3, clipExtended{flags: clipNotify | clipText}, c.limits)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := peer.Write(notify); err != nil {
				t.Fatal(err)
			}
			if err := writeServerCutText(peer, []byte("classic response")); err != nil {
				t.Fatal(err)
			}
			// One 3×1 raw rectangle in the negotiated 32-bit pixel format.
			if _, err := peer.Write([]byte{0, 0, 0, 1, 0, 0, 0, 0, 0, 3, 0, 1, 0, 0, 0, 0, 1, 2, 3, 0, 0, 0, 0, 0, 0, 0, 0, 0}); err != nil {
				t.Fatal(err)
			}
			if err := <-read; err != nil {
				t.Fatal(err)
			}
			snap, _, err := c.ClipboardSnapshot(t.Context())
			if err != nil || snap.Content.Text != "classic response" {
				t.Fatalf("classic clipboard after Notify: %q, %v", snap.Content.Text, err)
			}

		})
	}
}
