package rfb

import (
	"bytes"
	"context"
	"errors"
	"image"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/protocol/rfb/internal/wire"
)

func TestQEMUKeyboardCodeMappingAndWire(t *testing.T) {
	examples := map[desktop.KeyUsage]uint32{desktop.KeyUsageA: 0x1e, desktop.KeyUsageLeftControl: 0x1d, desktop.KeyUsageRightControl: 0x9d, desktop.KeyUsageRightAlt: 0xb8, 0x4f: 0xcd, 0x46: 0x54, 0x48: 0xc6, 0x54: 0xb5, 0x58: 0x9c, 0x53: 0x45, 0x62: 0x52, 0x49: 0xd2}
	for usage, want := range examples {
		xt, ok := QEMUKeycodeForHID(usage)
		if !ok || xt != want {
			t.Fatalf("HID %#x XT %#x want %#x", usage, xt, want)
		}
		got, ok := HIDForQEMUKeycode(xt)
		if !ok || got != usage {
			t.Fatal(usage, got)
		}
	}
	for i, xt := range hidQEMU {
		if xt == 0 {
			continue
		}
		got, ok := HIDForQEMUKeycode(uint32(xt))
		if !ok || got != desktop.KeyUsage(i) {
			t.Fatalf("non-bijective mapping %#x %#x %#x", i, xt, got)
		}
	}
	if got, ok := HIDForQEMUKeycode(0xb7); !ok || got != 0x46 {
		t.Fatal("legacy Print alias")
	}
	if _, ok := QEMUKeycodeForHID(0x32); ok {
		t.Fatal("guessed ambiguous HID")
	}
	if _, ok := HIDForQEMUKeycode(0xe04d); ok {
		t.Fatal("accepted concatenated scancode instead of RFB code")
	}
	// Canonical public message from QEMU spec: right arrow press/release,
	// make-keycode stays 0xcd, U16 down changes.
	packet := []byte{255, 0, 0, 1, 0, 0, 0xff, 0x53, 0, 0, 0, 0xcd}
	m, e := readClientMessage(bytes.NewReader(packet), Limits{}.normalized())
	if e != nil || m.keycode != 0xcd || m.event.Keysym != 0xff53 || !m.event.Down {
		t.Fatal("wire down", m, e)
	}
	packet[3] = 0
	m, e = readClientMessage(bytes.NewReader(packet), Limits{}.normalized())
	if e != nil || m.keycode != 0xcd || m.event.Down {
		t.Fatal("wire up", m, e)
	}
	packet[1] = 1
	if _, e = readClientMessage(bytes.NewReader(packet), Limits{}.normalized()); e == nil {
		t.Fatal("accepted QEMU audio subtype")
	}
	// Private payload is bounded before allocation; malformed UTF-8 is
	// consumed and answered with invalid status rather than injecting.
	var head [16]byte
	head[0] = msgGoDesktopTypeText
	head[1] = 1
	wire.Put32(head[4:], uint32(EncodingGoDesktopTypeText))
	wire.Put32(head[8:], 123)
	wire.Put32(head[12:], maxTypeTextBytes+1)
	if _, e = readClientMessage(bytes.NewReader(head[:]), Limits{}.normalized()); !errors.Is(e, ErrInvalidTypeText) {
		t.Fatal(e)
	}
	wire.Put32(head[12:], 1)
	m, e = readClientMessage(bytes.NewReader(append(head[:], 0xff)), Limits{}.normalized())
	if e != nil || m.textID != 123 || validTypeText(m.typeText, Limits{}.normalized()) {
		t.Fatal("UTF8 malformed parser", m, e)
	}
}

type testKeyboardEvent struct {
	kind   string
	usage  desktop.KeyUsage
	keysym uint32
	down   bool
	text   string
}
type testKeyboardSink struct {
	events chan testKeyboardEvent
	resets atomic.Int32
}

func newTestKeyboardSink() *testKeyboardSink {
	return &testKeyboardSink{events: make(chan testKeyboardEvent, 128)}
}
func (k *testKeyboardSink) emit(ctx context.Context, e testKeyboardEvent) error {
	select {
	case k.events <- e:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (k *testKeyboardSink) Input(ctx context.Context, e desktop.Event) error {
	kind := "legacy"
	if e.Kind == desktop.Clipboard {
		kind = "clip"
	}
	return k.emit(ctx, testKeyboardEvent{kind: kind, keysym: e.Keysym, down: e.Down, text: e.Text})
}
func (k *testKeyboardSink) KeyPhysical(ctx context.Context, u desktop.KeyUsage, down bool) error {
	if u == 0x46 {
		return desktop.ErrUnsupportedInput
	}
	return k.emit(ctx, testKeyboardEvent{kind: "physical", usage: u, down: down})
}
func (k *testKeyboardSink) TypeText(ctx context.Context, text string) error {
	if text == "unsupported" {
		return desktop.ErrUnsupportedInput
	}
	if text == "failure" {
		return errors.New("fixture injection failed")
	}
	if text == "block" {
		if e := k.emit(ctx, testKeyboardEvent{kind: "started", text: text}); e != nil {
			return e
		}
		<-ctx.Done()
		k.events <- testKeyboardEvent{kind: "canceled", text: text}
		return ctx.Err()
	}
	return k.emit(ctx, testKeyboardEvent{kind: "text", text: text})
}
func (k *testKeyboardSink) ResetInput(context.Context) error { k.resets.Add(1); return nil }

type keyboardCPUFixture struct {
	desktop.Source
	*testKeyboardSink
}
type keyboardNativeFixture struct {
	*surfaceFixtureSource
	*testKeyboardSink
}

func newKeyboardCPU(t *testing.T) (desktop.Source, *testKeyboardSink) {
	t.Helper()
	d, e := memory.New(picture(16, 16))
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = d.Close() })
	sink := newTestKeyboardSink()
	return &keyboardCPUFixture{Source: d, testKeyboardSink: sink}, sink
}

type keyboardPeer struct {
	c          *Client
	ctx        context.Context
	cancel     context.CancelFunc
	serverDone chan error
	readerDone chan error
	started    bool
}

func connectKeyboard(t *testing.T, s *Server, cfg ClientConfig) *keyboardPeer {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	left, right := net.Pipe()
	p := &keyboardPeer{ctx: ctx, cancel: cancel, serverDone: make(chan error, 1), readerDone: make(chan error, 1)}
	go func() { p.serverDone <- s.ServeConn(ctx, fragmented{left, 3}) }()
	c, e := Connect(ctx, fragmented{right, 2}, cfg)
	if e != nil {
		cancel()
		t.Fatal(e)
	}
	p.c = c
	t.Cleanup(func() {
		_ = c.Close()
		cancel()
		if p.started {
			select {
			case <-p.readerDone:
			case <-time.After(time.Second):
				t.Error("reader leaked")
			}
		}
		select {
		case <-p.serverDone:
		case <-time.After(time.Second):
			t.Error("server leaked")
		}
	})
	return p
}
func (p *keyboardPeer) start() {
	p.started = true
	go func() {
		if p.c.nativeMode {
			p.readerDone <- p.c.RunSurface(p.ctx, nil)
		} else {
			p.readerDone <- p.c.Run(p.ctx, nil)
		}
	}()
}
func waitKeyboard(t *testing.T, p *keyboardPeer, physical, text bool) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if p.c.ExtendedKeyEvents() == physical && p.c.TypeTextSupported() == text {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("keyboard negotiations %t/%t expected %t/%t", p.c.ExtendedKeyEvents(), p.c.TypeTextSupported(), physical, text)
}
func expectK(t *testing.T, s *testKeyboardSink, want testKeyboardEvent) {
	t.Helper()
	select {
	case e := <-s.events:
		if e != want {
			t.Fatalf("keyboard event %+v want %+v", e, want)
		}
	case <-time.After(time.Second):
		t.Fatalf("missing keyboard event %+v", want)
	}
}
func expectNoK(t *testing.T, s *testKeyboardSink) {
	t.Helper()
	select {
	case e := <-s.events:
		t.Fatalf("unexpected keyboard/clipboard event %+v", e)
	case <-time.After(40 * time.Millisecond):
	}
}
func TestNegotiatedPhysicalTextFragmented(t *testing.T) {
	src, sink := newKeyboardCPU(t)
	server := NewServer(src, ServerConfig{AllowNone: true, AllowTypeText: true})
	p := connectKeyboard(t, server, ClientConfig{AllowNone: true, EnablePhysicalKeys: true, EnableTypeText: true})
	// Server ACK cannot be observed until reader starts; first down must use
	// legacy fallback, and release must keep that route after ACK arrives.
	if e := p.c.SendPhysicalKey(desktop.KeyUsageA, 'a', true); e != nil {
		t.Fatal(e)
	}
	p.start()
	waitKeyboard(t, p, true, true)
	expectK(t, sink, testKeyboardEvent{kind: "legacy", keysym: 'a', down: true})
	if e := p.c.SendPhysicalKey(desktop.KeyUsageA, 'A', false); e != nil {
		t.Fatal(e)
	}
	expectK(t, sink, testKeyboardEvent{kind: "legacy", keysym: 'a', down: false})
	for _, down := range []bool{true, false} {
		if e := p.c.SendPhysicalKey(0x4f, 0xff53, down); e != nil {
			t.Fatal(e)
		}
		expectK(t, sink, testKeyboardEvent{kind: "physical", usage: 0x4f, down: down})
	}
	// Sink doesn't implement PrintScreen on this fixture. One explicit keysym
	// fallback must use the accepted press route through release.
	if e := p.c.SendPhysicalKey(0x46, 0xff61, true); e != nil {
		t.Fatal(e)
	}
	expectK(t, sink, testKeyboardEvent{kind: "legacy", keysym: 0xff61, down: true})
	if e := p.c.SendPhysicalKey(0x46, 0xff15, false); e != nil {
		t.Fatal(e)
	}
	expectK(t, sink, testKeyboardEvent{kind: "legacy", keysym: 0xff61, down: false})
	text := "你好🙂 Unicode\nline"
	if e := p.c.TypeText(p.ctx, text); e != nil {
		t.Fatal(e)
	}
	expectK(t, sink, testKeyboardEvent{kind: "text", text: text})
	if e := p.c.TypeText(p.ctx, "unsupported"); !errors.Is(e, desktop.ErrUnsupportedInput) {
		t.Fatal(e)
	}
	if e := p.c.TypeText(p.ctx, "failure"); !errors.Is(e, ErrRemoteTypeText) {
		t.Fatal(e)
	}
	if e := p.c.TypeText(p.ctx, string([]byte{0xff})); !errors.Is(e, ErrInvalidTypeText) {
		t.Fatal(e)
	}
	if e := p.c.TypeText(p.ctx, string(bytes.Repeat([]byte{'x'}, maxTypeTextBytes+1))); !errors.Is(e, ErrInvalidTypeText) {
		t.Fatal(e)
	}
	expectNoK(t, sink)
}
func TestStandardFallbackAndReadOnlyText(t *testing.T) {
	src, sink := newKeyboardCPU(t)
	for _, readOnly := range []bool{false, true} {
		server := NewServer(src, ServerConfig{AllowNone: true, ReadOnly: readOnly})
		cfg := ClientConfig{AllowNone: true, EnablePhysicalKeys: readOnly, EnableTypeText: true}
		p := connectKeyboard(t, server, cfg)
		p.start()
		// No private acknowledgement without explicit server opt-in. For the
		// read-only peer, no physical acknowledgement is sent either.
		if e := p.c.TypeText(p.ctx, "not delivered"); !errors.Is(e, ErrTypeTextNotNegotiated) {
			t.Fatal(e)
		}
		if e := p.c.SendPhysicalKey(desktop.KeyUsageA, 0, false); !errors.Is(e, desktop.ErrUnsupportedInput) {
			t.Fatal(e)
		}
		if e := p.c.SendPhysicalKey(desktop.KeyUsageA, 'a', true); e != nil {
			t.Fatal(e)
		}
		if !readOnly {
			expectK(t, sink, testKeyboardEvent{kind: "legacy", keysym: 'a', down: true})
		}
		if e := p.c.SendPhysicalKey(desktop.KeyUsageA, 'a', false); e != nil {
			t.Fatal(e)
		}
		if !readOnly {
			expectK(t, sink, testKeyboardEvent{kind: "legacy", keysym: 'a', down: false})
		}
		expectNoK(t, sink)
		_ = p.c.Close()
	}
}
func TestPhysicalControlReleaseAndTypeTextCancellation(t *testing.T) {
	src, sink := newKeyboardCPU(t)
	server := NewServer(src, ServerConfig{AllowNone: true, AllowTypeText: true})
	cfg := ClientConfig{AllowNone: true, EnablePhysicalKeys: true, EnableTypeText: true}
	a := connectKeyboard(t, server, cfg)
	a.start()
	waitKeyboard(t, a, true, true)
	b := connectKeyboard(t, server, cfg)
	b.start()
	waitKeyboard(t, b, true, true)
	if e := a.c.SendPhysicalKey(desktop.KeyUsageLeftControl, 0, true); e != nil {
		t.Fatal(e)
	}
	expectK(t, sink, testKeyboardEvent{kind: "physical", usage: desktop.KeyUsageLeftControl, down: true})
	if e := a.c.TypeText(a.ctx, "with ctrl"); !errors.Is(e, desktop.ErrControlBusy) {
		t.Fatal(e)
	}
	if e := b.c.TypeText(b.ctx, "competing viewer"); !errors.Is(e, desktop.ErrControlBusy) {
		t.Fatal(e)
	}
	expectNoK(t, sink)
	_ = a.c.Close()
	expectK(t, sink, testKeyboardEvent{kind: "physical", usage: desktop.KeyUsageLeftControl, down: false})
	// Wait for control release after synthesized key-up/reset.
	deadline := time.Now().Add(time.Second)
	for sink.resets.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	for {
		e := b.c.TypeText(b.ctx, "after handoff")
		if e == nil {
			break
		}
		if !errors.Is(e, desktop.ErrControlBusy) || time.Now().After(deadline) {
			t.Fatal(e)
		}
		time.Sleep(time.Millisecond)
	}
	expectK(t, sink, testKeyboardEvent{kind: "text", text: "after handoff"})
	ctx, cancel := context.WithCancel(b.ctx)
	done := make(chan error, 1)
	go func() { done <- b.c.TypeText(ctx, "block") }()
	expectK(t, sink, testKeyboardEvent{kind: "started", text: "block"})
	cancel()
	select {
	case e := <-done:
		if !errors.Is(e, context.Canceled) {
			t.Fatal(e)
		}
	case <-time.After(time.Second):
		t.Fatal("client cancellation blocked")
	}
	expectK(t, sink, testKeyboardEvent{kind: "canceled", text: "block"})
}

func TestStrictNativeSurfaceKeyboardAndText(t *testing.T) {
	native := &surfaceFixtureSource{}
	native.publish(t, image.Pt(640, 360), 1, nil)
	t.Cleanup(func() { _ = native.store.Close() })
	sink := newTestKeyboardSink()
	src := &keyboardNativeFixture{surfaceFixtureSource: native, testKeyboardSink: sink}
	packets := packetsFixture(t)
	var encCalls, encResets, encClosed, decClosed, decReleased atomic.Int32
	server := NewServer(src, ServerConfig{AllowNone: true, AllowTypeText: true, H264SurfaceEncoder: func(context.Context, image.Point) (h264.SurfaceEncoder, error) {
		return &surfaceFixtureEncoder{packets: packets, calls: &encCalls, resets: &encResets, closes: &encClosed}, nil
	}})
	p := connectKeyboard(t, server, ClientConfig{AllowNone: true, EnablePhysicalKeys: true, EnableTypeText: true, H264SurfaceDecoder: func(_ context.Context, size image.Point) (h264.SurfaceDecoder, error) {
		return &surfaceFixtureDecoder{packets: packets, size: size, closed: &decClosed, released: &decReleased}, nil
	}})
	p.start()
	waitKeyboard(t, p, true, true)
	if e := p.c.KeyPhysical(p.ctx, desktop.KeyUsageA, true); e != nil {
		t.Fatal(e)
	}
	expectK(t, sink, testKeyboardEvent{kind: "physical", usage: desktop.KeyUsageA, down: true})
	if e := p.c.KeyPhysical(p.ctx, desktop.KeyUsageA, false); e != nil {
		t.Fatal(e)
	}
	expectK(t, sink, testKeyboardEvent{kind: "physical", usage: desktop.KeyUsageA, down: false})
	if e := p.c.TypeText(p.ctx, "native🙂"); e != nil {
		t.Fatal(e)
	}
	expectK(t, sink, testKeyboardEvent{kind: "text", text: "native🙂"})
	if native.cpu.Load() != 0 {
		t.Fatal("keyboard metadata forced CPU readback")
	}
	t.Log("strict native surface RFB, QEMU key and whole UTF8 response over fragmented stream; no CPU snapshot")
}

func TestTextInvalidRemoteLimitTimeoutAndUnnegotiated(t *testing.T) {
	src, sink := newKeyboardCPU(t)
	cfg := ClientConfig{AllowNone: true, EnableTypeText: true, EnablePhysicalKeys: true}
	// A smaller peer limit is explicitly observable (not a stream teardown).
	p := connectKeyboard(t, NewServer(src, ServerConfig{AllowNone: true, AllowTypeText: true, Limits: Limits{MaxText: 16}, TypeTextTimeout: 40 * time.Millisecond}), cfg)
	p.start()
	waitKeyboard(t, p, true, true)
	if e := p.c.TypeText(p.ctx, "more than sixteen bytes"); !errors.Is(e, ErrInvalidTypeText) {
		t.Fatal("remote max text status", e)
	}
	id, ch, e := p.c.registerText()
	if e != nil {
		t.Fatal(e)
	}
	malformed := make([]byte, 17)
	malformed[0] = msgGoDesktopTypeText
	malformed[1] = 1
	wire.Put32(malformed[4:], uint32(EncodingGoDesktopTypeText))
	wire.Put32(malformed[8:], id)
	wire.Put32(malformed[12:], 1)
	malformed[16] = 0xff
	if e = p.c.send(malformed); e != nil {
		t.Fatal(e)
	}
	select {
	case e = <-ch:
		if !errors.Is(e, ErrInvalidTypeText) {
			t.Fatal("server UTF8 response", e)
		}
	case <-time.After(time.Second):
		t.Fatal("missing text status")
	}
	expectNoK(t, sink)
	if e = p.c.TypeText(p.ctx, "block"); !errors.Is(e, context.DeadlineExceeded) {
		t.Fatal("remote timeout unobservable", e)
	}
	expectK(t, sink, testKeyboardEvent{kind: "started", text: "block"})
	expectK(t, sink, testKeyboardEvent{kind: "canceled", text: "block"})
	if e = p.c.TypeText(p.ctx, "after timeout"); e != nil {
		t.Fatal("connection lost after timeout", e)
	}
	expectK(t, sink, testKeyboardEvent{kind: "text", text: "after timeout"})
	_ = p.c.Close()
	// An unnegotiated private injection is rejected even when a malicious
	// peer bypasses its SDK client APIs; a read-only source receives nothing.
	q := connectKeyboard(t, NewServer(src, ServerConfig{AllowNone: true, ReadOnly: true, AllowTypeText: true}), cfg)
	q.start()
	var raw [17]byte
	raw[0] = msgGoDesktopTypeText
	raw[1] = 1
	wire.Put32(raw[4:], uint32(EncodingGoDesktopTypeText))
	wire.Put32(raw[8:], 1)
	wire.Put32(raw[12:], 1)
	raw[16] = 'a'
	_ = q.c.send(raw[:])
	expectNoK(t, sink)
	// Closure of the stream is observable; no legitimate private result was sent.
	select {
	case e := <-q.serverDone:
		if e == nil {
			t.Fatal("unnegotiated private input accepted")
		}
		q.serverDone <- e
	case <-time.After(time.Second):
		t.Fatal("unnegotiated private input not rejected")
	}
}
