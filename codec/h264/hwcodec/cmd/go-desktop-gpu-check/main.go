// Local hardware-only synthetic codec diagnostic. No screen capture, no input
// injection, no network listener, no upload. Output is explicitly local.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"github.com/VaalaCat/go-desktop/codec/h264/hwcodec"
	"github.com/VaalaCat/go-desktop/codec/h264/hwcodec/internal/nativerfbcheck"
	"github.com/VaalaCat/go-desktop/frame"
	hw "github.com/shibukawa/hwmediacodec"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

type result struct {
	OS, Arch, Result, Error, Stage string
	Capabilities                   []hw.Capability
	Frames                         []measurement
	CPUKernels                     cpuKernelResult
	NativeSurface                  nativeResult
	NativeRegion                   regionMeasurement
	NativeCapture                  nativeCaptureResult
	NativeRFB                      nativerfbcheck.Report
	NativeSession                  nativeSessionResult
}
type measurement struct {
	Width, Height           int
	Bytes                   int
	EncodeMS, DecodeMS      float64
	ExpectedRGB, DecodedRGB [3]byte
	ColorWithinTolerance    bool
	PNG                     string
}

func main() {
	surfaceOnly := flag.Bool("surface", false, "strict hardware native surface decode + encode diagnostic")
	regionOnly := flag.Bool("region", false, "strict synthetic native GPU crop diagnostic only (no screen/input)")
	captureOnly := flag.Bool("capture-surface", false, "strict real display native capture -> native hardware encoder (macOS only; no screenshots saved)")
	outputDir := flag.String("output-dir", "", "new directory for local diagnostics")
	autoPattern := flag.Bool("auto-pattern", false, "automatically render a visible terminal fixture (requires prior screen consent)")
	nativeRFB := flag.Bool("native-rfb", false, "actual native screen -> RFB H264 -> native texture; visible terminal fixture, no screenshots saved")
	nativeSession := flag.Bool("native-session", false, "actual native capture -> hardware H264 -> native Session -> native decode (requires visible terminal and prior screen consent)")
	renderNode := flag.String("dmabuf-render-node", "", "Linux Wayland native session: explicit render node")
	displayID := flag.String("display", "", "optional display ID for --capture-surface")
	flag.Parse()
	if *autoPattern && !*captureOnly && !*nativeRFB && !*nativeSession {
		fmt.Println("--auto-pattern requires --capture-surface or --native-rfb")
		os.Exit(2)
	}
	modes := 0
	for _, on := range []bool{*surfaceOnly, *regionOnly, *captureOnly, *nativeRFB, *nativeSession} {
		if on {
			modes++
		}
	}
	if modes > 1 {
		fmt.Println("Choose one of --surface, --region, --capture-surface, --native-rfb, or --native-session")
		os.Exit(2)
	}
	var out string
	var e error
	if *outputDir != "" {
		out = *outputDir
		e = os.Mkdir(out, 0700)
	} else {
		out, e = os.MkdirTemp(".", "go-desktop-gpu-report-")
	}
	if e != nil {
		fmt.Println(e)
		os.Exit(1)
	}
	r := result{OS: runtime.GOOS, Arch: runtime.GOARCH, Result: "not verified", Stage: "setup"}
	// Checkpoint each diagnostic so a fatal native callback or runtime panic
	// cannot erase the previous result. No screen/image data is written here.
	save := func(stage string) {
		r.Stage = stage
		b, e := json.MarshalIndent(r, "", "  ")
		if e == nil {
			tmp := filepath.Join(out, "report.json.tmp")
			if os.WriteFile(tmp, b, 0600) == nil {
				_ = os.Rename(tmp, filepath.Join(out, "report.json"))
			}
		}
	}
	save("setup")

	if modes == 0 || *surfaceOnly || *regionOnly {
		save("synthetic CPU pixel kernels")
		r.CPUKernels, e = runCPUKernels()
		save("synthetic CPU pixel kernels complete")
		if e != nil {
			r.Error = e.Error()
			save("CPU kernel verification failed")
			fmt.Println("CPU kernel diagnostic failed:", e)
			os.Exit(1)
		}
		fmt.Printf("CPU kernels %s: %s; RGB %.0f -> %.0f ns/row, gradient %.0f -> %.0f ns/row\n", r.CPUKernels.Architecture, r.CPUKernels.Status, r.CPUKernels.PortableRGBNS, r.CPUKernels.NativeRGBNS, r.CPUKernels.PortableGradientNS, r.CPUKernels.NativeGradientNS)
	}
	if modes == 0 {
		save("synthetic CPU buffer codec")
		e = run(out, &r)
	}
	if e != nil {
		r.Error = e.Error()
		fmt.Println("Hardware test unavailable or failed:", e)
	} else if modes == 0 {
		r.Result = "PASS hardware-only H264 encode/decode synthetic frames"
	}
	if *regionOnly {
		save("synthetic GPU region")
		e = runSurfaceRegion(&r.NativeRegion, func(sub string) { save("synthetic GPU region: " + sub) })
		if e != nil {
			r.Error = e.Error()
			fmt.Println("Native GPU region failed:", e)
		} else {
			r.Result = r.NativeRegion.Result
		}
	} else if *nativeSession {
		save("native desktop Session")
		e = runNativeSession(*displayID, *renderNode, &r.NativeSession)
		if e != nil {
			r.Error = e.Error()
			r.NativeSession.Error = e.Error()
			fmt.Println("Native Session diagnostic failed:", e)
		} else {
			r.Result = r.NativeSession.Result
		}
	} else if *nativeRFB {
		save("native desktop RFB")
		e = nativerfbcheck.Run(*displayID, &r.NativeRFB)
		if e != nil {
			r.Error = e.Error()
			r.NativeRFB.Error = e.Error()
			fmt.Println("Native RFB diagnostic failed:", e)
		} else {
			r.Result = r.NativeRFB.Result
		}
	} else if *captureOnly {
		save("native desktop capture")
		e = runCaptureSurface(*displayID, *autoPattern, &r.NativeCapture)
		if e != nil {
			r.Error = e.Error()
			r.NativeCapture.Error = e.Error()
			fmt.Println("Native capture failed:", e)
		} else {
			r.Result = r.NativeCapture.Result
		}
	} else {
		save("synthetic native surface")
		surfaceErr := runSurface(out, &r.NativeSurface)
		if surfaceErr != nil {
			r.NativeSurface.Error = surfaceErr.Error()
			fmt.Println("Native surface diagnostic unavailable or failed:", surfaceErr)
		}
		save("synthetic GPU region")
		regionErr := runSurfaceRegion(&r.NativeRegion, func(sub string) { save("synthetic GPU region: " + sub) })
		if regionErr != nil {
			r.NativeRegion.Error = regionErr.Error()
			fmt.Println("Native GPU region diagnostic unavailable or failed:", regionErr)
		} else {
			fmt.Printf("Native GPU region %v: %d bytes, mean RGB error %.2f\n", r.NativeRegion.Region, r.NativeRegion.EncodedBytes, r.NativeRegion.MeanAbsoluteRGBError)
		}
		if *surfaceOnly {
			if surfaceErr == nil {
				r.Result = r.NativeSurface.Result
			} else {
				r.Error = surfaceErr.Error()
			}
		}
	}
	r.Stage = "complete"
	b, _ := json.MarshalIndent(r, "", "  ")
	if e = os.WriteFile(filepath.Join(out, "report.json"), b, 0600); e != nil {
		fmt.Println("report write error:", e)
	} else {
		fmt.Printf("Local report: %s (nothing uploaded)\n", out)
	}
	if r.Result == "not verified" {
		os.Exit(1)
	}
}
func run(out string, r *result) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	caps, e := hwcodec.Probe(ctx)
	r.Capabilities = caps
	if e != nil {
		return fmt.Errorf("synthetic hardware probe: %w", e)
	}
	fmt.Println("Hardware capabilities:", caps)
	size := image.Pt(640, 360)
	enc, e := hwcodec.EncoderFactory(hwcodec.Options{FPS: 30, Bitrate: 2_000_000})(ctx, size)
	if e != nil {
		return fmt.Errorf("synthetic encoder open: %w", e)
	}
	defer enc.Close()
	dec, e := hwcodec.DecoderFactory(ctx, size)
	if e != nil {
		return fmt.Errorf("synthetic decoder open: %w", e)
	}
	defer dec.Close()
	for i, want := range [][3]byte{{32, 70, 107}, {19, 111, 99}} {
		b, e := frame.New(size.X, size.Y, 0)
		if e != nil {
			return e
		}
		for y := 0; y < b.Height; y++ {
			for x := 0; x < b.Width; x++ {
				p := b.Row(y, x, 1)
				v := [3]byte{16, 35, 54}
				if x > 36 && x < 604 && y > 36 && y < 324 {
					v = [3]byte{236, 244, 250}
				}
				if x > 80 && x < 275 && y > 90 && y < 225 {
					v = want
				}
				if x > 350 && x < 550 && y > 90 && y < 290 {
					v = [3]byte{197, 220, 238}
				}
				p[0], p[1], p[2], p[3] = v[2], v[1], v[0], 255
			}
		}
		t := time.Now()
		data, e := enc.Encode(ctx, frame.Frame{Buffer: b, Sequence: uint64(i + 1), Time: t}, i == 0)
		if e != nil {
			return fmt.Errorf("synthetic frame %d encoding: %w", i+1, e)
		}
		encTime := time.Since(t)
		t = time.Now()
		got, e := dec.Decode(ctx, data)
		if e != nil {
			return fmt.Errorf("synthetic frame %d decoding (%d encoded bytes): %w", i+1, len(data), e)
		}
		decTime := time.Since(t)
		if got.Width < size.X || got.Height < size.Y {
			return fmt.Errorf("unexpected frame size")
		}
		p := got.Row(150, 140, 1)
		decoded := [3]byte{p[2], p[1], p[0]}
		ok := true
		for k := range decoded {
			d := int(decoded[k]) - int(want[k])
			if d > 20 || d < -20 {
				ok = false
			}
		}
		m := measurement{Width: got.Width, Height: got.Height, Bytes: len(data), EncodeMS: float64(encTime) / 1e6, DecodeMS: float64(decTime) / 1e6, ExpectedRGB: want, DecodedRGB: decoded, ColorWithinTolerance: ok, PNG: fmt.Sprintf("hardware-decoded-%d.png", i+1)}
		im := image.NewNRGBA(got.Bounds())
		for y := 0; y < got.Height; y++ {
			for x := 0; x < got.Width; x++ {
				p := got.Row(y, x, 1)
				j := y*im.Stride + x*4
				im.Pix[j], im.Pix[j+1], im.Pix[j+2], im.Pix[j+3] = p[2], p[1], p[0], 255
			}
		}
		f, e := os.Create(filepath.Join(out, m.PNG))
		if e != nil {
			return e
		}
		e = png.Encode(f, im)
		f.Close()
		if e != nil {
			return e
		}
		r.Frames = append(r.Frames, m)
		fmt.Printf("frame %d: %d bytes, encode %.2fms, decode %.2fms, RGB %v (target %v)\n", i+1, len(data), m.EncodeMS, m.DecodeMS, decoded, want)
		if !ok {
			return fmt.Errorf("decoded color outside tolerance")
		}
	}
	return nil
}
