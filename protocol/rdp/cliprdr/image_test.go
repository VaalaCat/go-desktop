package cliprdr

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"io"
	"net"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
	wire "github.com/gen2brain/rdp/cliprdr"
)

// Pipe channels stand in for an embedding RDP transport's raw virtual
// channel. The length prefix is fixture framing, not an RDP wire protocol.
// Crucially, it checks the length before allocating a receive buffer.
type pipeChannel struct{ net.Conn }

func (c pipeChannel) SendPDU(ctx context.Context, pdu []byte) error {
	if d, ok := ctx.Deadline(); ok {
		_ = c.SetWriteDeadline(d)
	}
	h := binary.LittleEndian.AppendUint32(nil, uint32(len(pdu)))
	if _, e := c.Write(h); e != nil {
		return e
	}
	_, e := c.Write(pdu)
	return e
}
func (c pipeChannel) ReceivePDU(ctx context.Context, max int) ([]byte, error) {
	if d, ok := ctx.Deadline(); ok {
		_ = c.SetReadDeadline(d)
	}
	var h [4]byte
	if _, e := io.ReadFull(c, h[:]); e != nil {
		return nil, e
	}
	n := binary.LittleEndian.Uint32(h[:])
	if uint64(n) > uint64(max) {
		return nil, ErrInvalidPDU
	}
	b := make([]byte, n)
	_, e := io.ReadFull(c, b)
	return b, e
}
func pngFixture(t *testing.T) ([]byte, *image.NRGBA) {
	t.Helper()
	im := image.NewNRGBA(image.Rect(0, 0, 3, 3))
	for y := 0; y < 3; y++ {
		for x := 0; x < 3; x++ {
			im.SetNRGBA(x, y, color.NRGBA{R: byte(x*30 + 10), G: byte(y*20 + 15), B: 42, A: 255})
		}
	}
	var b bytes.Buffer
	if e := png.Encode(&b, im); e != nil {
		t.Fatal(e)
	}
	return b.Bytes(), im
}
func TestRawImageClipboardWireExchange(t *testing.T) {
	data, im := pngFixture(t)
	for _, which := range []ImageFormat{PNG, DIB} {
		t.Run(map[ImageFormat]string{PNG: "PNG", DIB: "DIB"}[which], func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			a, b := net.Pipe()
			defer a.Close()
			defer b.Close()
			ch, peer := pipeChannel{a}, pipeChannel{b}
			r, e := NewImageReceiver(ch, true)
			if e != nil {
				t.Fatal(e)
			}
			payload, id := data, uint32(0xC055)
			if which == DIB {
				payload, id = wire.EncodeDIB(im), wire.CfDib
			}
			offer := wire.BuildFormats([]wire.Format{{ID: 0xC055, Name: wire.FormatPNG}, {ID: wire.CfDib}, {ID: 0xC099, Name: wire.FormatFileGroup}}, true)
			done := make(chan error, 1)
			go func() {
				if e := peer.SendPDU(ctx, offer); e != nil {
					done <- e
					return
				}
				p, e := peer.ReceivePDU(ctx, MaxPDUBytes)
				if e != nil {
					done <- e
					return
				}
				msg, e := wire.Parse(p)
				if e != nil || msg.Type != wire.MsgFormatListResponse || msg.Flags != wire.FlagResponseOK {
					done <- ErrInvalidPDU
					return
				}
				p, e = peer.ReceivePDU(ctx, MaxPDUBytes)
				if e != nil {
					done <- e
					return
				}
				msg, e = wire.Parse(p)
				if e != nil || msg.Type != wire.MsgFormatDataRequest {
					done <- ErrInvalidPDU
					return
				}
				got, e := wire.ParseFormatDataRequest(msg.Body)
				if e != nil || got != id {
					done <- ErrInvalidPDU
					return
				}
				done <- peer.SendPDU(ctx, wire.BuildFormatDataResponse(true, payload))
			}()
			raw, e := ch.ReceivePDU(ctx, MaxOfferBytes+8)
			if e != nil {
				t.Fatal(e)
			}
			formats, e := r.AcceptOffer(ctx, raw)
			if e != nil || !formats.PNG || !formats.DIB {
				t.Fatalf("offer=%+v err=%v", formats, e)
			}
			got, e := r.RequestImage(ctx, formats.Sequence, which)
			if e != nil {
				t.Fatal(e)
			}
			if e = <-done; e != nil {
				t.Fatal(e)
			}
			decoded, e := png.Decode(bytes.NewReader(got.PNG))
			if e != nil || decoded.Bounds() != im.Bounds() {
				t.Fatalf("decoded=%v err=%v", decoded, e)
			}
			for y := 0; y < 3; y++ {
				for x := 0; x < 3; x++ {
					if color.NRGBAModel.Convert(decoded.At(x, y)) != color.NRGBAModel.Convert(im.At(x, y)) {
						t.Fatalf("pixel mismatch (%d,%d): %v != %v", x, y, decoded.At(x, y), im.At(x, y))
					}
				}
			}
			if got.Text != "" {
				t.Fatal("unexpected text")
			}
		})
	}
}

func TestImageOfferChangesAndRefused(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	ch, peer := pipeChannel{a}, pipeChannel{b}
	r, _ := NewImageReceiver(ch, true)
	first := wire.BuildFormats([]wire.Format{{ID: 0xC011, Name: wire.FormatPNG}}, true)
	next := wire.BuildFormats([]wire.Format{{ID: 0xC012, Name: wire.FormatPNG}}, true)
	data, _ := pngFixture(t)
	done := make(chan error, 1)
	go func() {
		for _, step := range [][]byte{first, next} {
			if step[0] != byte(wire.MsgFormatList) {
				done <- ErrInvalidPDU
				return
			}
			if e := peer.SendPDU(ctx, step); e != nil {
				done <- e
				return
			}
			ack, e := peer.ReceivePDU(ctx, MaxPDUBytes)
			if e != nil {
				done <- e
				return
			}
			m, e := wire.Parse(ack)
			if e != nil || m.Type != wire.MsgFormatListResponse {
				done <- ErrInvalidPDU
				return
			}
			if bytes.Equal(step, first) {
				p, e := peer.ReceivePDU(ctx, MaxPDUBytes)
				if e != nil {
					done <- e
					return
				}
				m, e = wire.Parse(p)
				if e != nil || m.Type != wire.MsgFormatDataRequest {
					done <- ErrInvalidPDU
					return
				}
			}
		}
		if e := peer.SendPDU(ctx, wire.BuildFormatDataResponse(true, data)); e != nil {
			done <- e
			return
		}
		p, e := peer.ReceivePDU(ctx, MaxPDUBytes)
		if e != nil {
			done <- e
			return
		}
		msg, e := wire.Parse(p)
		if e != nil || msg.Type != wire.MsgFormatDataRequest {
			done <- ErrInvalidPDU
			return
		}
		id, e := wire.ParseFormatDataRequest(msg.Body)
		if e != nil || id != 0xC012 {
			done <- ErrInvalidPDU
			return
		}
		done <- peer.SendPDU(ctx, wire.BuildFormatDataResponse(false, nil))
	}()
	p, e := ch.ReceivePDU(ctx, MaxOfferBytes+8)
	if e != nil {
		t.Fatal(e)
	}
	f, e := r.AcceptOffer(ctx, p)
	if e != nil {
		t.Fatal(e)
	}
	if got, e := r.RequestImage(ctx, f.Sequence, Automatic); !errors.Is(e, ErrOfferChanged) || len(got.PNG) != 0 {
		t.Fatalf("stale content: %v %v", got, e)
	}
	if _, e = r.RequestImage(ctx, r.Offer().Sequence, Automatic); !errors.Is(e, ErrResponseRefused) {
		t.Fatalf("refusal: %v", e)
	}
	if e = <-done; e != nil {
		t.Fatal(e)
	}
}
func TestPreflightRejectsDecompressionBomb(t *testing.T) {
	data, im := pngFixture(t)
	p := bytes.Clone(data)
	binary.BigEndian.PutUint32(p[16:20], 1<<20) // huge dimensions, unchanged IDAT
	binary.BigEndian.PutUint32(p[29:33], crc32.ChecksumIEEE(p[12:29]))
	cfg, e := png.DecodeConfig(bytes.NewReader(p))
	if e != nil || cfg.Width != 1<<20 {
		t.Fatalf("fixture header incorrect: %v %v", cfg, e)
	}
	if _, e = DecodeImage(PNG, p); !errors.Is(e, desktop.ErrInvalidClipboard) {
		t.Fatalf("bomb accepted: %v", e)
	}
	dib := wire.EncodeDIB(im)
	binary.LittleEndian.PutUint32(dib[4:8], 1<<30)
	if _, e = DecodeImage(DIB, dib); !errors.Is(e, desktop.ErrInvalidClipboard) {
		t.Fatalf("DIB bomb accepted: %v", e)
	}
	for _, bad := range [][]byte{nil, []byte("not PNG"), data[:32]} {
		if _, e = DecodeImage(PNG, bad); e == nil {
			t.Fatal("malformed PNG accepted")
		}
	}
	if _, e = parseStrict([]byte{5, 0, 1, 0, 255, 0, 0, 0}, MaxPDUBodyBytes); e == nil {
		t.Fatal("truncated PDU accepted")
	}
}
