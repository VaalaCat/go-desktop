package session

import (
	"bytes"
	"github.com/VaalaCat/go-desktop/frame"
	"io"
	"os"
	"testing"
)

// Optional same-frame shader crop, measured independently from the wire suite.
func TestResidualANSWireNegotiationAndExact(t *testing.T) {
	path := os.Getenv("GO_DESKTOP_SHADER_RGB")
	if path == "" {
		t.Skip("set GO_DESKTOP_SHADER_RGB to actual RIV RGB24 fixture")
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	const w, h = 640, 384
	b, _ := frame.New(w, h, 0)
	row := make([]byte, 1920*3)
	for y := 0; y < h; y++ {
		if _, err = io.ReadFull(file, row); err != nil {
			t.Fatal(err)
		}
		for x := 0; x < w; x++ {
			p := b.Row(y, x, 1)
			p[0], p[1], p[2], p[3] = row[x*3+2], row[x*3+1], row[x*3], 255
		}
	}
	enc := FrameEncoder{EnableGradient: true, EnableResidualANS: true}
	packet, err := enc.Encode(frame.PixelFrame{Buffer: b, Sequence: 1}, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	_, parts := testWireParts(packet)
	for _, p := range parts {
		if p.mode == frameResidualANS {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("ANS mode not selected")
	}
	dec := FrameDecoder{EnableGradient: true}
	if _, err = dec.Apply(packet); err == nil {
		t.Fatal("unnegotiated mode accepted")
	}
	dec.EnableResidualANS = true
	got, err := dec.Apply(packet)
	if err != nil || !bytes.Equal(got.Buffer.Pix, b.Pix) {
		t.Fatal(err)
	}
}
