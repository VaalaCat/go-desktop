//go:build js && wasm

package main

import (
	"image"
	"math"
	"strconv"
	"syscall/js"
	"time"

	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/media"
	native "github.com/VaalaCat/go-desktop/protocol/session"
	host "github.com/VaalaCat/go-desktop/protocol/session/host"
)

func codecsNative(a js.Value) ([]media.Codec, bool) {
	if !js.Global().Get("Array").Call("isArray", a).Bool() {
		return nil, false
	}
	n := a.Length()
	if n < 1 || n > 5 {
		return nil, false
	}
	out := make([]media.Codec, 0, n)
	seen := map[media.Codec]bool{}
	for i := 0; i < n; i++ {
		v := a.Index(i)
		if v.Type() != js.TypeString {
			return nil, false
		}
		c := media.Codec(v.String())
		switch c {
		case media.H264, media.H265, media.AV1, media.VP8, media.VP9:
		default:
			return nil, false
		}
		if seen[c] {
			return nil, false
		}
		seen[c] = true
		out = append(out, c)
	}
	return out, true
}
func visualRect(r image.Rectangle) map[string]any {
	return map[string]any{"x": r.Min.X, "y": r.Min.Y, "width": r.Dx(), "height": r.Dy()}
}

func videoVisual(p native.VideoPacket, r image.Rectangle) map[string]any {
	return map[string]any{
		"codec": string(p.Codec), "data": jsBytes(p.Payload()),
		"config": jsBytes(p.Config), "pts": strconv.FormatInt(p.PTS, 10),
		"timeScale": float64(p.TimeScale), "keyframe": p.Keyframe,
		"needsDecoderReset": p.Reset, "region": visualRect(r),
	}
}

func rgbaVisualRect(buffer *frame.Buffer, r image.Rectangle) map[string]any {
	rgba := make([]byte, r.Dx()*r.Dy()*4)
	for y := range r.Dy() {
		src := buffer.Row(r.Min.Y+y, r.Min.X, r.Dx())
		dst := rgba[y*len(src):][:len(src)]
		frame.SwapRedBlue(dst, src, false)
	}
	out := visualRect(r)
	out["kind"], out["data"] = "rgba", jsBytes(rgba)
	return out
}

func desktopVisual(v native.VisualUpdate) map[string]any {
	sz := v.Size()
	full := v.Mode == native.VisualLossless && v.Reset
	out := map[string]any{"width": sz.X, "height": sz.Y, "isFullFrame": full, "isPreviewOnly": v.Mode == native.VisualPreview, "sequence": strconv.FormatUint(v.Sequence(), 10), "deliveryID": float64(v.DeliveryID)}
	out["resumeID"], out["unchanged"] = float64(v.ResumeID), v.Mode == native.VisualUnchanged
	if !v.ReceivedAt.IsZero() {
		out["receiveAgeMs"] = float64(time.Since(v.ReceivedAt)) / float64(time.Millisecond)
	}
	rects := []any{}
	switch v.Mode {
	case native.VisualLossless, native.VisualRegion:
		if full {
			rects = append(rects, rgbaVisualRect(v.Frame.Buffer, v.Frame.Buffer.Bounds()))
		} else {
			for _, r := range v.Frame.Damage {
				rects = append(rects, rgbaVisualRect(v.Frame.Buffer, r))
			}
		}
		if v.Mode == native.VisualRegion {
			out["video"] = videoVisual(v.Video, v.Region)
		}
	case native.VisualVideo:
		out["video"] = videoVisual(v.Video, image.Rectangle{Max: sz})
	case native.VisualRaster:
		for _, tile := range v.Raster.Rects {
			rect := visualRect(tile.Rect)
			kind := "jpeg"
			if tile.Codec == native.RasterPNG {
				kind = "png"
			}
			rect["kind"], rect["data"] = kind, jsBytes(tile.Data)
			rects = append(rects, rect)
		}
	}
	if p := v.Preview; p != nil {
		clear, tiles := make([]any, 0, len(p.Clear)), make([]any, 0, len(p.Rects))
		for _, r := range p.Clear {
			clear = append(clear, visualRect(r))
		}
		for _, t := range p.Rects {
			r := visualRect(t.Rect)
			kind := "jpeg"
			if t.Codec == native.RasterPNG {
				kind = "png"
			}
			r["kind"], r["data"] = kind, jsBytes(t.Data)
			tiles = append(tiles, r)
		}
		out["preview"] = map[string]any{"reset": p.Reset, "clear": clear, "rects": tiles}
	}
	out["rects"] = rects
	return out
}

func bindModernNative(obj js.Value) {
	constructors := []struct {
		name   string
		create func(int, int, bool, host.Options) (*host.Session, error)
	}{
		{"createNativeVideoClientWithCodecs", host.NewVideoClient},
		{"createNativeHybridClientWithCodecs", host.NewHybridClient},
		{"createNativeRegionClientWithCodecs", host.NewRegionClient},
	}
	for _, c := range constructors {
		bind(obj, c.name, 5, func(a []js.Value) any {
			opt, ok := optionsNative(a[3])
			codecs, valid := codecsNative(a[4])
			if !ok || !valid || !number(a[0]) || !number(a[1]) || a[2].Type() != js.TypeBoolean || len(handles) >= 8 {
				return 0
			}
			opt.VideoCodecs = codecs
			return createNative(c.create(a[0].Int(), a[1].Int(), a[2].Bool(), opt))
		})
	}
	bind(obj, "reportNativePresentation", 3, func(a []js.Value) any {
		s, ok := nativeGet(a)
		if !ok || a[1].Type() != js.TypeNumber || a[2].Type() != js.TypeNumber {
			return -1
		}
		id, stage := a[1].Float(), a[2].Float()
		if id < 1 || id > math.MaxUint32 || math.Trunc(id) != id || stage != float64(native.VisualSubmitted) && stage != float64(native.VisualPresented) {
			return -1
		}
		if err := s.ReportPresentation(uint32(id), native.VisualStage(stage)); err != nil {
			return inputResult(err)
		}
		return 0
	})
	bind(obj, "nextVisual", 1, func(a []js.Value) any {
		s, ok := nativeGet(a)
		if !ok {
			return nil
		}
		var v native.VisualUpdate
		if s.VideoOnly() {
			p, err := s.TakeVideo()
			if err != nil {
				return nil
			}
			v = native.VisualUpdate{Mode: native.VisualVideo, Video: p}
		} else {
			update, err := s.TakeVisual()
			if err != nil {
				return nil
			}
			v = update
		}
		return desktopVisual(v)
	})
}
