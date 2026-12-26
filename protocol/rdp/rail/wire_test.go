package rail

import (
	"bytes"
	"encoding/hex"
	"errors"
	"testing"
)

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, e := hex.DecodeString(s)
	if e != nil {
		t.Fatal(e)
	}
	return b
}

// Normative public protocol capture vectors, MS-RDPERP sections 4.1.1.2,
// 4.2.1 and 4.3.2 (July 2026 revision).
func TestOfficialCaptureVectors(t *testing.T) {
	handshake := mustHex(t, "0500080071170000")
	p, rest, e := ParsePDU(handshake)
	if e != nil || len(rest) != 0 {
		t.Fatalf("%#v %v", p, e)
	}
	h, e := ParseHandshake(p)
	if e != nil || h.Build != 6001 || h.Extended {
		t.Fatalf("%#v %v", h, e)
	}
	got, e := h.PDU().MarshalBinary()
	if e != nil || !bytes.Equal(got, handshake) {
		t.Fatalf("%x %v", got, e)
	}
	denied := mustHex(t, "800024000800030015000000000014007c007c00570072006f006e006700410070007000")
	p, rest, e = ParsePDU(denied)
	if e != nil || len(rest) != 0 {
		t.Fatalf("%#v %v", p, e)
	}
	resp, e := ParseExecuteResult(p)
	if e != nil || resp.ExeOrFile != "||WrongApp" || resp.Result != ExecNotAllowed || resp.RawResult != 0x15 || resp.Flags != 8 {
		t.Fatalf("%#v %v", resp, e)
	}
	p, e = resp.PDU()
	if e != nil {
		t.Fatal(e)
	}
	got, e = p.MarshalBinary()
	if e != nil || !bytes.Equal(got, denied) {
		t.Fatalf("%x %v", got, e)
	}
	got, e = DeleteWindow(0x30024)
	if e != nil || !bytes.Equal(got, mustHex(t, "2e0b000000002124000300")) {
		t.Fatalf("%x %v", got, e)
	}
	got, e = (DesktopOrder{Active: 0x100a0, ZOrder: []uint32{0x20066, 0x100a0}}).MarshalBinary()
	if e != nil || !bytes.Equal(got, mustHex(t, "2e140030000004a00001000266000200a0000100")) {
		t.Fatalf("%x %v", got, e)
	}
}
func TestExecuteRoundTripAndMalformed(t *testing.T) {
	req := ExecuteRequest{Flags: 8, ExeOrFile: "||编辑器🚀", WorkingDir: "目录", Arguments: "🙂"}
	p, e := req.PDU()
	if e != nil {
		t.Fatal(e)
	}
	b, e := p.MarshalBinary()
	if e != nil {
		t.Fatal(e)
	}
	p, rest, e := ParsePDU(append(append([]byte{}, b...), []byte{5, 0, 4, 0}...))
	if e != nil || len(rest) != 4 {
		t.Fatalf("%x %v", rest, e)
	}
	got, e := ParseExecute(p)
	if e != nil || got != req {
		t.Fatalf("%#v %v", got, e)
	}
	for i := 0; i < len(b); i++ {
		_, _, e := ParsePDU(b[:i])
		if !errors.Is(e, ErrMalformed) {
			t.Fatalf("accepted truncation %d", i)
		}
	}
	for _, bad := range []ExecuteRequest{{ExeOrFile: ""}, {ExeOrFile: "a\x00b"}, {ExeOrFile: string([]byte{255})}, {ExeOrFile: string(bytes.Repeat([]byte("a"), 261))}} {
		if _, e := bad.PDU(); !errors.Is(e, ErrMalformed) {
			t.Fatalf("accepted %#v: %v", bad, e)
		}
	}
	for _, bad := range [][]byte{{1, 0, 4, 0}, {1, 0, 12, 0, 0, 0, 1, 0, 0, 0, 0, 0}, {1, 0, 14, 0, 0, 0, 2, 0, 0, 0, 0, 0, 0, 0xd8}, {1, 0, 14, 0, 0, 0, 2, 0, 0, 0, 0, 0, 0, 0}} {
		p, _, e := ParsePDU(bad)
		if e == nil {
			_, e = ParseExecute(p)
		}
		if !errors.Is(e, ErrMalformed) {
			t.Fatalf("accepted %x: %v", bad, e)
		}
	}
}
func TestCapabilitiesAndWindow(t *testing.T) {
	caps := Capabilities{RemotePrograms: RemoteProgramsSupported | HandshakeExSupported, WindowLevel: 2}
	var parsed Capabilities
	if e := parsed.Parse(CapabilityRemotePrograms, caps.RemoteProgramsBody()); e != nil {
		t.Fatal(e)
	}
	if e := parsed.Parse(CapabilityWindow, caps.WindowBody()); e != nil {
		t.Fatal(e)
	}
	if caps != parsed || !parsed.Enhanced() {
		t.Fatalf("%#v", parsed)
	}
	w := WindowState{ID: 5, Style: 0x90000000, Show: 5, Title: "App", X: -20, Y: 10, Width: 640, Height: 360, New: true}
	b, e := w.MarshalBinary()
	if e != nil {
		t.Fatal(e)
	}
	if b[0] != 0x2e || int(le.Uint16(b[1:])) != len(b) || le.Uint32(b[3:]) != 0x1101df1e || le.Uint32(b[7:]) != 5 {
		t.Fatalf("%x", b)
	}
	// Independent field offsets for this known title and rectangle.
	if le.Uint32(b[32:]) != uint32(0xffffffec) || le.Uint32(b[40:]) != 640 || le.Uint16(b[len(b)-4:]) != 640 || le.Uint16(b[len(b)-2:]) != 360 {
		t.Fatalf("%x", b)
	}
	m := MapSurfaceToWindow{SurfaceID: 3, WindowID: 5, Width: 640, Height: 360}
	b, e = m.MarshalBinary()
	if e != nil || !bytes.Equal(b, mustHex(t, "030005000000000000008002000068010000")) {
		t.Fatalf("%x %v", b, e)
	}
	got, e := ParseMapSurfaceToWindow(b)
	if e != nil || m != got {
		t.Fatalf("%#v %v", got, e)
	}
	if _, e := ParseMapSurfaceToWindow(b[:17]); !errors.Is(e, ErrMalformed) {
		t.Fatal(e)
	}
}
func FuzzParsePDU(f *testing.F) {
	f.Add([]byte{5, 0, 8, 0, 1, 0, 0, 0})
	f.Add([]byte{1, 0, 14, 0, 0, 0, 2, 0, 0, 0, 0, 0, 97, 0})
	f.Fuzz(func(t *testing.T, b []byte) {
		p, _, e := ParsePDU(b)
		if e != nil {
			return
		}
		switch p.Type {
		case Execute:
			_, _ = ParseExecute(p)
		case ExecuteResult:
			_, _ = ParseExecuteResult(p)
		case Handshake, HandshakeEx:
			_, _ = ParseHandshake(p)
		}
	})
}

func TestWindowOrderReceived(t *testing.T) {
	w := WindowState{ID: 5, Style: 0x90000000, Show: 5, Title: "中文", X: 20, Y: 10, Width: 640, Height: 360, New: true}
	b, e := w.MarshalBinary()
	if e != nil {
		t.Fatal(e)
	}
	deleted, _ := DeleteWindow(5)
	got, rest, e := ParseWindowOrder(append(b, deleted...))
	if e != nil || got.Window == nil || *got.Window != w {
		t.Fatalf("%#v %v", got, e)
	}
	got, rest, e = ParseWindowOrder(rest)
	if e != nil || got.Deleted != 5 || len(rest) != 0 {
		t.Fatalf("%#v %v", got, e)
	}
	for i := 0; i < len(b); i++ {
		if _, _, e := ParseWindowOrder(b[:i]); e == nil {
			t.Fatalf("accepted truncated order at %d", i)
		}
	}
	for _, b := range [][]byte{mustHex(t, "2e070001000004"), mustHex(t, "2e0b000000004101000000")} {
		if _, _, e := ParseWindowOrder(b); !errors.Is(e, ErrUnsupported) {
			t.Fatalf("unsupported order %x %v", b, e)
		}
	}
}
func FuzzParseWindowOrder(f *testing.F) {
	f.Add([]byte{0x2e, 11, 0, 0, 0, 0, 0x21, 1, 0, 0, 0})
	f.Fuzz(func(t *testing.T, b []byte) { _, _, _ = ParseWindowOrder(b) })
}
