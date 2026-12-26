package session

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"image"
	"io"
	"os"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/codec/lossless"
	"github.com/VaalaCat/go-desktop/frame"
)

// Equal-input codec-only benchmark. Inputs are preloaded as native BGRA
// outside timings, matching RIV stages' preloaded RGB24 method. Timing
// includes exact damage detection, move verification, payload encoding, and
// decoder, separately. No network, capture or external hints. Every update
// must round-trip pixel-exact (opaque alpha).
func TestRIVSameFrameCodecBenchmark(t *testing.T) {
	file := os.Getenv("GO_DESKTOP_RIV_RGB")
	if file == "" {
		t.Skip("requires explicit benchmark fixture")
	}
	w, h := 1920, 1080
	if v := os.Getenv("GO_DESKTOP_RIV_WIDTH"); v != "" {
		w, _ = strconv.Atoi(v)
	}
	if v := os.Getenv("GO_DESKTOP_RIV_HEIGHT"); v != "" {
		h, _ = strconv.Atoi(v)
	}
	raw, e := os.Open(file)
	if e != nil {
		t.Fatal(e)
	}
	defer raw.Close()
	if w < 1 || h < 1 || int64(w)*int64(h) > frame.DefaultMaxPixels {
		t.Fatal("invalid fixture dimensions")
	}
	// Capture-like resource diagnostic: native BGRA capture does not
	// need an additional full RGB24 conversion buffer. Read fixtures
	// into the reusable BGRA allocation and expand backwards in place.
	// Keep the original fixed input-ring/whole-RGB scratch test as the
	// default so comparisons against previous runs remain reproducible.
	captureReuse := os.Getenv("GO_DESKTOP_RIV_CAPTURE_REUSE") == "1"
	var pix []byte
	if !captureReuse {
		pix = make([]byte, w*h*3)
	}
	readOne := func(b *frame.Buffer) (*frame.Buffer, bool) {
		if captureReuse {
			var first [1]byte
			if _, err := io.ReadFull(raw, first[:]); err == io.EOF {
				return nil, false
			} else if err != nil {
				t.Fatal(err)
			}
			if b == nil {
				b, e = frame.New(w, h, 0)
				if e != nil {
					t.Fatal(e)
				}
			}
			rgbSize := w * h * 3
			b.Pix[0] = first[0]
			if _, err := io.ReadFull(raw, b.Pix[1:rgbSize]); err != nil {
				t.Fatal(err)
			}
			for src, dst := rgbSize-3, len(b.Pix)-4; src >= 0; src, dst = src-3, dst-4 {
				r, g, blue := b.Pix[src], b.Pix[src+1], b.Pix[src+2]
				b.Pix[dst], b.Pix[dst+1], b.Pix[dst+2], b.Pix[dst+3] = blue, g, r, 255
			}
			return b, true
		}
		n, e := io.ReadFull(raw, pix)
		if e == io.EOF && n == 0 {
			return nil, false
		}
		if e != nil {
			t.Fatal(e)
		}
		if b == nil {
			b, e = frame.New(w, h, 0)
			if e != nil {
				t.Fatal(e)
			}
		}
		for src, dst := 0, 0; src < len(pix); src, dst = src+3, dst+4 {
			b.Pix[dst], b.Pix[dst+1], b.Pix[dst+2], b.Pix[dst+3] = pix[src+2], pix[src+1], pix[src], 255
		}
		return b, true
	}
	// Streaming is an independent resource diagnostic: a long immutable
	// input corpus otherwise contributes ~1GiB of irrelevant benchmark RSS.
	// Keep default historical preloaded timing semantics unchanged.
	streaming := os.Getenv("GO_DESKTOP_RIV_STREAMING") == "1"
	// Optional controlled-source resource benchmark: the current exact
	// encoder keeps only previous and anchor input snapshots. Reuse a
	// third input buffer only when neither retained reference points at
	// it. This measures codec working set without source allocation churn.
	// It is not the default immutable producer or physical capture result.
	reuseInput := streaming && os.Getenv("GO_DESKTOP_RIV_REUSE_INPUT") == "1"
	var inputRing [3]*frame.Buffer
	if captureReuse && !reuseInput {
		t.Fatal("capture reuse requires streaming and reusable input")
	}
	if reuseInput && !captureReuse {
		for i := range inputRing {
			inputRing[i], e = frame.New(w, h, 0)
			if e != nil {
				t.Fatal(e)
			}
		}
	}
	var frames []*frame.Buffer
	if !streaming {
		for {
			b, ok := readOne(nil)
			if !ok {
				break
			}
			frames = append(frames, b)
			if len(frames) > 240 {
				t.Fatal("frame count limit")
			}
		}
		if len(frames) == 0 {
			t.Fatal("empty fixture")
		}
	}
	out, e := os.Create(os.Getenv("GO_DESKTOP_RIV_CSV"))
	if e != nil {
		t.Fatal(e)
	}
	defer out.Close()
	c := csv.NewWriter(out)
	c.Write([]string{"cycle", "frame", "bytes", "encode_ns", "detect_ns", "payload_ns", "decode_ns", "commit_ns", "encode_total_ns", "encode_cpu_ns", "decode_cpu_ns"})
	measureCPU := os.Getenv("GO_DESKTOP_RIV_CPU_TIME") == "1"
	if measureCPU && processCPU() == 0 {
		t.Fatal("process CPU clock unavailable")
	}
	enc := FrameEncoder{EnableGradient: true, EnableCopy: true, EnableFill: true, EnableSparse: true, EnableSparseRuns: os.Getenv("GO_DESKTOP_DISABLE_SPARSE_RUNS") != "1", EnablePalette: true, EnableRankPalette: true, EnableTextAtlas: os.Getenv("GO_DESKTOP_DISABLE_TEXTATLAS") != "1", EnableResidualANS: os.Getenv("GO_DESKTOP_DISABLE_ANS") != "1", EnableTemporalANS: os.Getenv("GO_DESKTOP_DISABLE_TEMPORAL_ANS") != "1", EnableAnchorSpans: os.Getenv("GO_DESKTOP_DISABLE_ANCHOR_SPANS") != "1"}
	if statsPath := os.Getenv("GO_DESKTOP_RIV_STATS_FILE"); statsPath != "" {
		file, err := os.Create(statsPath)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		writer := json.NewEncoder(file)
		enc.OnStats = func(s FrameEncodeStats) {
			if err := writer.Encode(s); err != nil {
				t.Fatal(err)
			}
		}
	}
	dec := FrameDecoder{borrowed: os.Getenv("GO_DESKTOP_BORROW_FRAME") == "1", EnableGradient: true, EnableCopy: true, EnableFill: true, EnableSparse: true, EnableSparseRuns: os.Getenv("GO_DESKTOP_DISABLE_SPARSE_RUNS") != "1", EnablePalette: true, EnableRankPalette: true, EnableAnchor: os.Getenv("GO_DESKTOP_DISABLE_ANCHOR") != "1", EnableTextAtlas: os.Getenv("GO_DESKTOP_DISABLE_TEXTATLAS") != "1", EnableResidualANS: os.Getenv("GO_DESKTOP_DISABLE_ANS") != "1", EnableTemporalANS: os.Getenv("GO_DESKTOP_DISABLE_TEMPORAL_ANS") != "1", EnableAnchorSpans: os.Getenv("GO_DESKTOP_DISABLE_ANCHOR_SPANS") != "1"}
	// Separate ownership diagnostic. ReadMemStats can perturb scheduling;
	// never set this option during official timing comparisons.
	var memoryProbe *json.Encoder
	if path := os.Getenv("GO_DESKTOP_RIV_MEM_FILE"); path != "" {
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		memoryProbe = json.NewEncoder(f)
	}
	var geometryProbe *json.Encoder
	if path := os.Getenv("GO_DESKTOP_RIV_GEOMETRY_FILE"); path != "" {
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		geometryProbe = json.NewEncoder(f)
	}
	// Optional exact recorded packet stream for separate decode-only
	// profiling. The fixture checksum is calculated after equality.
	var packetFile *os.File
	if path := os.Getenv("GO_DESKTOP_RIV_PACKET_FILE"); path != "" {
		packetFile, e = os.Create(path)
		if e != nil {
			t.Fatal(e)
		}
		defer packetFile.Close()
	}
	var previous frame.PixelFrame
	var outputScratch []byte
	reuseOutput := os.Getenv("GO_DESKTOP_RIV_REUSE_OUTPUT") == "1"
	cycleCount := 1
	if v := os.Getenv("GO_DESKTOP_RIV_CYCLES"); v != "" {
		cycleCount, _ = strconv.Atoi(v)
	}
	if cycleCount < 1 || cycleCount > 8 {
		t.Fatal("invalid cycles")
	}
	var seq uint64
	nFrames := 0
	for cycle := 0; cycle < cycleCount; cycle++ {
		if streaming {
			if _, e := raw.Seek(0, io.SeekStart); e != nil {
				t.Fatal(e)
			}
		}
		nFrames = 0
		for i := 0; ; i++ {
			var b *frame.Buffer
			if streaming {
				var ok bool
				slot := -1
				if reuseInput {
					for i, candidate := range inputRing {
						if candidate == nil {
							if captureReuse && slot < 0 {
								slot = i
							}
							continue
						}
						if candidate != previous.Buffer && candidate != enc.anchor.Buffer {
							b = candidate
							slot = -1
							break
						}
					}
					if b == nil && slot < 0 {
						t.Fatal("input ring has no unreferenced slot")
					}
				}
				b, ok = readOne(b)
				if !ok {
					break
				}
				if slot >= 0 {
					inputRing[slot] = b
				}
			} else {
				if i >= len(frames) {
					break
				}
				b = frames[i]
			}
			if i >= 240 {
				t.Fatal("frame count limit")
			}
			nFrames++
			seq++
			f := frame.PixelFrame{Buffer: b, Sequence: seq}
			var cpuStart, encodeCPU, decodeCPU int64
			if measureCPU {
				cpuStart = processCPU()
			}
			start := time.Now()
			var body []byte
			var copies []frame.CopyRegion
			var repairs []image.Rectangle
			var planned bool
			if previous.Buffer != nil {
				delta := enc.planner.Plan(previous.Buffer, b, nil, maxFrameRects, true, true)
				copies, repairs, planned = delta.Copies, delta.Repairs, delta.Prepared
				if delta.Damage != nil {
					f.DamageBase, f.Damage = previous.Sequence, delta.Damage
				}
			}
			dtime := time.Since(start)
			if previous.Buffer == nil {
				body, e = enc.EncodeInto(outputScratch, f, 0)
			} else if planned {
				body, e = enc.encodePreparedInto(outputScratch, f, previous, copies, repairs)
			} else {
				body, e = enc.EncodeAgainstInto(outputScratch, f, previous)
			}
			elapsed := time.Since(start)
			if e != nil {
				t.Fatal(e)
			}
			commitStart := time.Now()
			if dec.EnableAnchor {
				enc.commitAnchor(f, body)
			}
			commitTime := time.Since(commitStart)
			encodeTotal := time.Since(start)
			if measureCPU {
				encodeCPU = processCPU() - cpuStart
				cpuStart = processCPU()
			}
			start = time.Now()
			decoded, e := dec.Apply(body)
			decode := time.Since(start)
			if measureCPU {
				decodeCPU = processCPU() - cpuStart
			}
			if e != nil || !bytes.Equal(decoded.Buffer.Pix, b.Pix) {
				t.Fatal(seq, e)
			}
			if packetFile != nil {
				var record [4 + sha256.Size]byte
				binary.LittleEndian.PutUint32(record[:4], uint32(len(body)))
				sum := sha256.Sum256(b.Pix)
				copy(record[4:], sum[:])
				if _, err := packetFile.Write(record[:]); err != nil {
					t.Fatal(err)
				}
				if _, err := packetFile.Write(body); err != nil {
					t.Fatal(err)
				}
			}
			if e = c.Write([]string{fmt.Sprint(cycle), fmt.Sprint(i), fmt.Sprint(len(body)), fmt.Sprint(elapsed.Nanoseconds()), fmt.Sprint(dtime.Nanoseconds()), fmt.Sprint((elapsed - dtime).Nanoseconds()), fmt.Sprint(decode.Nanoseconds()), fmt.Sprint(commitTime.Nanoseconds()), fmt.Sprint(encodeTotal.Nanoseconds()), fmt.Sprint(encodeCPU), fmt.Sprint(decodeCPU)}); e != nil {
				t.Fatal(e)
			}
			if geometryProbe != nil {
				_, parts := testWireParts(body)
				type geometry struct {
					Mode   byte
					Rect   image.Rectangle
					Source image.Point
					Bytes  int
				}
				records := make([]geometry, 0, len(parts))
				for _, part := range parts {
					record := geometry{Mode: part.mode, Rect: part.r, Bytes: len(part.data)}
					if part.mode == frameCopy || part.mode == frameMotionMask || part.mode == frameMotionSelectors {
						record.Source, _, _ = readMoveCoordinates(part.data, part.r)
					}
					records = append(records, record)
				}
				if err := geometryProbe.Encode(map[string]any{"sequence": seq, "full": body[1]&frameFullFlag != 0, "rects": records}); err != nil {
					t.Fatal(err)
				}
			}
			if memoryProbe != nil && (i < 4 || i%30 == 29 || body[1]&frameFullFlag != 0) {
				seen := make(map[frame.PixelReader]bool)
				owned := 0
				capacity := func(p frame.PixelReader) int {
					n := lossless.AnchorStorageBytes(p)
					if n != 0 && !seen[p] {
						seen[p] = true
						owned += n
					}
					return n
				}
				for _, b := range inputRing {
					capacity(b)
				}
				for _, b := range frames {
					capacity(b)
				}
				current, prior, anchor := capacity(b), capacity(previous.Buffer), capacity(enc.anchor.Buffer)
				display, seed, spare, reserve := capacity(dec.last.Buffer), capacity(dec.anchor.Buffer), capacity(dec.spare), capacity(dec.reserve)
				var m runtime.MemStats
				runtime.ReadMemStats(&m)
				if err := memoryProbe.Encode(map[string]any{
					"sequence": seq, "full": body[1]&frameFullFlag != 0, "current": current, "previous": prior, "encoder_anchor": anchor,
					"decoder_display": display, "decoder_anchor": seed, "decoder_spare": spare, "decoder_reserve": reserve,
					"unique_frame_capacity": owned, "frame_allocations": len(seen), "input_rgb": cap(pix), "packet_capacity": cap(body),
					"heap_alloc": m.HeapAlloc, "heap_inuse": m.HeapInuse, "heap_sys": m.HeapSys, "total_alloc": m.TotalAlloc, "gc_count": m.NumGC,
				}); err != nil {
					t.Fatal(err)
				}
			}
			previous = f
			if reuseOutput && cap(body) <= maxExactScratch {
				outputScratch = body[:0]
			} else {
				outputScratch = nil
			}
		}
		if nFrames == 0 {
			t.Fatal("empty fixture")
		}
	}
	c.Flush()
	if e = c.Error(); e != nil {
		t.Fatal(e)
	}
	t.Logf("%d frames × %d cycles, exact BGRA every frame; streaming=%t reuseInput=%t captureReuse=%t", nFrames, cycleCount, streaming, reuseInput, captureReuse)
}
