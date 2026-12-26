package session

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/csv"
	"fmt"
	"io"
	"os"
	"strconv"
	"testing"
	"time"
)

// Decode exact recorded packets from the equal-input harness without
// running an encoder or capture workload in the measured stage. A full
// SHA256 of each expected BGRA image is checked outside decode timing.
func TestExactPacketReplay(t *testing.T) {
	path := os.Getenv("GO_DESKTOP_RIV_PACKET_REPLAY")
	if path == "" {
		t.Skip("requires explicit recorded benchmark fixture")
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	output, err := os.Create(os.Getenv("GO_DESKTOP_RIV_CSV"))
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	csvw := csv.NewWriter(output)
	if err = csvw.Write([]string{"cycle", "frame", "bytes", "decode_ns", "decode_cpu_ns"}); err != nil {
		t.Fatal(err)
	}
	cycles := 1
	if v := os.Getenv("GO_DESKTOP_RIV_CYCLES"); v != "" {
		cycles, err = strconv.Atoi(v)
		if err != nil || cycles < 1 || cycles > 8 {
			t.Fatal("invalid cycles")
		}
	}
	for i := 0; i < cycles; i++ {
		if _, err = f.Seek(0, io.SeekStart); err != nil {
			t.Fatal(err)
		}
		d := FrameDecoder{borrowed: os.Getenv("GO_DESKTOP_BORROW_FRAME") == "1", EnableGradient: true, EnableCopy: true, EnableFill: true, EnableSparse: true, EnableSparseRuns: true, EnablePalette: true, EnableRankPalette: true, EnableAnchor: true, EnableTextAtlas: true, EnableResidualANS: true, EnableTemporalANS: true, EnableAnchorSpans: true}
		var packet []byte
		for n := 0; ; n++ {
			var record [4 + sha256.Size]byte
			_, err = io.ReadFull(f, record[:])
			if err == io.EOF {
				if n == 0 {
					t.Fatal("empty fixture")
				}
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			size := int(binary.LittleEndian.Uint32(record[:4]))
			if size < minFramePayload || size > DefaultMaxFramePayload || n >= 240 {
				t.Fatal("invalid recorded packet")
			}
			if cap(packet) < size {
				packet = make([]byte, size)
			} else {
				packet = packet[:size]
			}
			if _, err = io.ReadFull(f, packet); err != nil {
				t.Fatal(err)
			}
			cpu := processCPU()
			start := time.Now()
			got, err := d.Apply(packet)
			wall := time.Since(start)
			cpu = processCPU() - cpu
			if err != nil {
				t.Fatal(n, err)
			}
			if sha256.Sum256(got.Buffer.Pix) != [sha256.Size]byte(record[4:]) {
				t.Fatal("incorrect decoded frame", n)
			}
			if err = csvw.Write([]string{fmt.Sprint(i), fmt.Sprint(n), fmt.Sprint(size), fmt.Sprint(wall.Nanoseconds()), fmt.Sprint(cpu)}); err != nil {
				t.Fatal(err)
			}
		}
	}
	csvw.Flush()
	if err = csvw.Error(); err != nil {
		t.Fatal(err)
	}
}
