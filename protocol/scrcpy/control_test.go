package scrcpy

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

type fragmentWriter struct {
	bytes.Buffer
	closed bool
}

func (w *fragmentWriter) Write(b []byte) (int, error) { return w.Buffer.Write(b[:min(3, len(b))]) }
func (w *fragmentWriter) Close() error                { w.closed = true; return nil }

func TestOfficialControlGoldenVectors(t *testing.T) {
	// Golden byte vectors from official v5.2 app/tests/test_control_msg_serialize.c.
	ctx := context.Background()
	w := new(fragmentWriter)
	c, e := OpenControl(w, Version)
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	for _, tc := range []struct {
		send func() error
		hex  string
	}{
		{func() error { return c.SendKey(ctx, KeyEvent{Action: KeyUp, KeyCode: 66, Repeat: 5, MetaState: 0x41}) }, "0001000000420000000500000041"},
		{func() error { return c.SendText(ctx, "hello, world!") }, "010000000d68656c6c6f2c20776f726c6421"},
		{func() error {
			return c.SendTouch(ctx, TouchEvent{Action: TouchDown, PointerID: 0x1234567887654321, Position: image.Pt(100, 200), Size: image.Pt(1080, 1920), Pressure: 65535, ActionButton: 1, Buttons: 1})
		}, "0200123456788765432100000064000000c804380780ffff0000000100000001"},
	} {
		w.Reset()
		if e := tc.send(); e != nil {
			t.Fatal(e)
		}
		if got := hex.EncodeToString(w.Bytes()); got != tc.hex {
			t.Fatalf("want %s got %s", tc.hex, got)
		}
	}
}

func TestControlValidationNoWrite(t *testing.T) {
	ctx := context.Background()
	w := new(fragmentWriter)
	c, e := OpenControl(w, Version)
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	for _, e := range []error{
		c.SendKey(ctx, KeyEvent{Action: 99}),
		c.SendTouch(ctx, TouchEvent{Action: TouchDown, Size: image.Pt(0, 720)}),
		c.SendText(ctx, strings.Repeat("猫", 101)),
		c.SendText(ctx, "\x00"),
		c.SendText(ctx, "\xff"),
	} {
		if e == nil {
			t.Fatal("invalid control accepted")
		}
	}
	if w.Len() != 0 || w.closed {
		t.Fatal("invalid call did I/O")
	}
	if e = c.SendText(ctx, "猫"); e != nil {
		t.Fatal(e)
	}
	if got := hex.EncodeToString(w.Bytes()); got != "0100000003e78cab" {
		t.Fatal(got)
	}
}

func TestControlCancellationClosesBlockedWrite(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	c, e := OpenControl(a, Version)
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if e = c.SendText(ctx, "blocked"); !errors.Is(e, context.DeadlineExceeded) {
		t.Fatal(e)
	}
	if e = c.SendKey(context.Background(), KeyEvent{Action: KeyDown, KeyCode: 66}); !errors.Is(e, io.ErrClosedPipe) {
		t.Fatal(e)
	}
}

func TestDuplexControlClipboardScrollResizeUHID(t *testing.T) {
	// Wire layout matches upstream v5.2 ControlMessageReader and DeviceMessageWriter.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	a, b := net.Pipe()
	defer b.Close()
	c, e := OpenDuplexControl(a, ControlOptions{ServerVersion: Version, AllowClipboard: true, AllowUHID: true, FlexDisplay: true})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	type testCase struct {
		hex      string
		send     func() error
		response string
		kind     DeviceMessageKind
	}
	tests := []testCase{
		{"0300000064000000c8043807800800f80000000001", func() error {
			return c.SendScroll(ctx, ScrollEvent{Position: image.Pt(100, 200), Size: image.Pt(1080, 1920), Horizontal: 1, Vertical: -1, Buttons: 1})
		}, "", 0},
		{"0800", func() error { return c.RequestClipboard(ctx, ClipboardNoKey) }, "0000000006e4b8ade69687", DeviceClipboard},
		{"09000000000000002a0000000003e78cab", func() error { return c.SetClipboard(ctx, 42, "猫", false) }, "01000000000000002a", DeviceClipboardAck},
		{"15050002d0", func() error { return c.RequestResize(ctx, image.Pt(1280, 720)) }, "", 0},
		{"0c000100120034036b62640003010203", func() error {
			return c.CreateUHID(ctx, UHIDDevice{ID: 1, VendorID: 0x12, ProductID: 0x34, Name: "kbd", Descriptor: []byte{1, 2, 3}})
		}, "", 0},
		{"0d000100020407", func() error { return c.SendUHID(ctx, 1, []byte{4, 7}) }, "02000100020506", DeviceUHIDOutput},
		{"0e0001", func() error { return c.DestroyUHID(ctx, 1) }, "", 0},
		{"11", func() error { return c.ResetVideo(ctx) }, "", 0},
	}
	remote := make(chan error, 1)
	go func() {
		for _, tc := range tests {
			want, _ := hex.DecodeString(tc.hex)
			got := make([]byte, len(want))
			if _, e := io.ReadFull(b, got); e != nil {
				remote <- e
				return
			}
			if !bytes.Equal(got, want) {
				remote <- fmt.Errorf("wire got %x want %x", got, want)
				return
			}
			resp, _ := hex.DecodeString(tc.response)
			for _, v := range resp {
				if _, e := b.Write([]byte{v}); e != nil {
					remote <- e
					return
				}
			}
		}
		remote <- nil
	}()
	for _, tc := range tests {
		if e := tc.send(); e != nil {
			t.Fatal(e)
		}
		if tc.kind != 0 {
			msg, e := c.ReadDeviceMessage(ctx)
			if e != nil || msg.Kind != tc.kind {
				t.Fatal(msg, e)
			}
			switch tc.kind {
			case DeviceClipboard:
				if msg.Text != "中文" {
					t.Fatal(msg)
				}
			case DeviceClipboardAck:
				if msg.Sequence != 42 {
					t.Fatal(msg)
				}
			case DeviceUHIDOutput:
				if msg.ID != 1 || !bytes.Equal(msg.Data, []byte{5, 6}) {
					t.Fatal(msg)
				}
			}
		}
	}
	if e = <-remote; e != nil {
		t.Fatal(e)
	}
}

func TestDuplexControlBoundsAndAuthorization(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	c, _ := OpenDuplexControl(a, ControlOptions{ServerVersion: Version})
	if e := c.SetClipboard(context.Background(), 0, "x", false); e == nil {
		t.Fatal("unauthorized")
	}
	if e := c.RequestResize(context.Background(), image.Pt(800, 600)); e == nil {
		t.Fatal("non-flex resize")
	}
	if e := c.SendUHID(context.Background(), 1, []byte{1}); e == nil {
		t.Fatal("unauthorized UHID")
	}
	c.Close()
	a, b = net.Pipe()
	defer b.Close()
	c, _ = OpenDuplexControl(a, ControlOptions{ServerVersion: Version, AllowClipboard: true})
	defer c.Close()
	go b.Write([]byte{0, 0xff, 0xff, 0xff, 0xff})
	if _, e := c.ReadDeviceMessage(context.Background()); !errors.Is(e, ErrProtocol) {
		t.Fatal(e)
	}
	if e := c.SendText(context.Background(), "a"); !errors.Is(e, io.ErrClosedPipe) {
		t.Fatal(e)
	}
}
