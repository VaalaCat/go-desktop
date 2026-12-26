// Package webcodec adapts browser WebCodecs to the generic Go video SDK.
// It does not require JS glue beyond Go's normal WASM runtime; native
// VideoFrame handles remain in the browser and are available via Surface.Use.
package webcodec

import (
	"fmt"
	"math"

	"github.com/VaalaCat/go-desktop/codec/video"
	"github.com/VaalaCat/go-desktop/media"
)

// Options selects codec profiles and the browser acceleration hint. A hint
// is not a hardware guarantee and never sets video.Capability.Hardware.
type Options struct {
	CodecStrings         map[media.Codec]string
	HardwareAcceleration string // "", "no-preference", "prefer-hardware", "prefer-software"
}
type Provider struct {
	codecs       map[media.Codec]string
	acceleration string
}

var defaultCodecs = map[media.Codec]string{
	media.VP8:  "vp8",
	media.VP9:  "vp09.00.40.08",
	media.H264: "avc1.42001f",
	media.H265: "hvc1.1.6.L120.B0",
	media.AV1:  "av01.0.08M.08",
}
var orderedCodecs = []media.Codec{media.VP8, media.VP9, media.H264, media.H265, media.AV1}

func New(o Options) (*Provider, error) {
	if o.HardwareAcceleration == "" {
		o.HardwareAcceleration = "no-preference"
	}
	switch o.HardwareAcceleration {
	case "no-preference", "prefer-hardware", "prefer-software":
	default:
		return nil, fmt.Errorf("webcodec: invalid acceleration hint")
	}
	p := &Provider{codecs: make(map[media.Codec]string, len(defaultCodecs)), acceleration: o.HardwareAcceleration}
	for c, s := range defaultCodecs {
		p.codecs[c] = s
	}
	for c, s := range o.CodecStrings {
		if _, ok := p.codecs[c]; !ok || len(s) == 0 || len(s) > 128 {
			return nil, fmt.Errorf("webcodec: invalid codec profile")
		}
		p.codecs[c] = s
	}
	return p, nil
}

var _ video.Provider = (*Provider)(nil)

const maxJSInteger = 1<<53 - 1

func micros(pts int64, scale uint32) (float64, error) {
	if scale == 0 || pts < -maxJSInteger || pts > maxJSInteger {
		return 0, fmt.Errorf("webcodec: invalid timestamp")
	}
	n := math.Round(float64(pts) * 1e6 / float64(scale))
	if math.Abs(n) > maxJSInteger || math.Round(n*float64(scale)/1e6) != float64(pts) {
		return 0, fmt.Errorf("webcodec: timestamp cannot roundtrip through integer microseconds")
	}
	return n, nil
}
func ticks(us float64, scale uint32) (int64, error) {
	if math.IsNaN(us) || math.IsInf(us, 0) || math.Abs(us) > maxJSInteger || math.Trunc(us) != us || scale == 0 {
		return 0, fmt.Errorf("webcodec: invalid output timestamp")
	}
	v := math.Round(us * float64(scale) / 1e6)
	if math.Abs(v) > maxJSInteger {
		return 0, fmt.Errorf("webcodec: output timestamp out of range")
	}
	return int64(v), nil
}

// Annex-B is the public media.Sample convention, not AVCC/HVCC.
func annexB(data []byte) bool {
	return len(data) >= 4 && data[0] == 0 && data[1] == 0 && (data[2] == 1 || len(data) >= 5 && data[2] == 0 && data[3] == 1)
}

func validateConfiguration(c media.Codec, data []byte) error {
	switch c {
	case media.H264, media.H265:
		// Configuration is exclusively parameter sets, never a display AU.
		for len(data) > 0 {
			if !annexB(data) {
				return fmt.Errorf("webcodec: configuration must be Annex-B parameter sets")
			}
			start := 3
			if data[2] == 0 {
				start = 4
			}
			end := len(data)
			for i := start + 1; i+2 < len(data); i++ {
				if annexB(data[i:]) {
					end = i
					break
				}
			}
			typ := data[start] & 31
			allowed := typ == 7 || typ == 8
			if c == media.H265 {
				if end-start < 2 {
					return fmt.Errorf("webcodec: short HEVC NAL")
				}
				typ = (data[start] >> 1) & 63
				allowed = typ == 32 || typ == 33 || typ == 34
			}
			if !allowed {
				return fmt.Errorf("webcodec: configuration contains non-parameter NAL")
			}
			data = data[end:]
		}
		return nil
	case media.AV1:
		// Raw sequence header OBU(s) in low-overhead format. Reject av1C and
		// display/frame OBUs; temporal delimiters/metadata are permitted.
		for len(data) > 0 {
			h := data[0]
			typ := (h >> 3) & 15
			if h&0x81 != 0 || h&2 == 0 || (typ != 1 && typ != 2 && typ != 5) {
				return fmt.Errorf("webcodec: invalid AV1 config OBU")
			}
			offset := 1
			if h&4 != 0 {
				offset++
			}
			if offset >= len(data) {
				return fmt.Errorf("webcodec: truncated AV1 config OBU")
			}
			var n uint64
			done := false
			for i := 0; i < 8 && offset < len(data); i++ {
				b := data[offset]
				offset++
				n |= uint64(b&127) << uint(7*i)
				if b&128 == 0 {
					done = true
					break
				}
			}
			if !done || n > uint64(len(data)-offset) {
				return fmt.Errorf("webcodec: invalid AV1 config length")
			}
			data = data[offset+int(n):]
		}
		return nil
	default:
		return fmt.Errorf("%w: VP8/VP9 do not use separate configuration", video.ErrUnsupported)
	}
}

type unit struct {
	start, end int
	typ        byte
}

func annexUnits(data []byte, codec media.Codec) ([]unit, error) {
	var out []unit
	for at := 0; at < len(data); {
		if !annexB(data[at:]) {
			return nil, fmt.Errorf("webcodec: malformed Annex-B")
		}
		hdr := at + 3
		if data[at+2] == 0 {
			hdr++
		}
		end := len(data)
		for i := hdr + 1; i+2 < len(data); i++ {
			if annexB(data[i:]) {
				end = i
				break
			}
		}
		typ := data[hdr] & 31
		if codec == media.H265 {
			if end-hdr < 2 {
				return nil, fmt.Errorf("webcodec: short HEVC NAL")
			}
			typ = (data[hdr] >> 1) & 63
		}
		if len(out) >= 8192 {
			return nil, fmt.Errorf("webcodec: too many NAL units")
		}
		out = append(out, unit{at, end, typ})
		at = end
	}
	return out, nil
}
func obuUnits(data []byte) ([]unit, error) {
	var out []unit
	for at := 0; at < len(data); {
		h := data[at]
		if h&0x81 != 0 || h&2 == 0 {
			return nil, fmt.Errorf("webcodec: invalid AV1 OBU")
		}
		offset := at + 1
		if h&4 != 0 {
			offset++
		}
		var n uint64
		done := false
		for i := 0; i < 8 && offset < len(data); i++ {
			b := data[offset]
			offset++
			n |= uint64(b&127) << uint(7*i)
			if b&128 == 0 {
				done = true
				break
			}
		}
		if !done || n > uint64(len(data)-offset) {
			return nil, fmt.Errorf("webcodec: invalid AV1 OBU length")
		}
		end := offset + int(n)
		if len(out) >= 8192 {
			return nil, fmt.Errorf("webcodec: too many OBUs")
		}
		out = append(out, unit{at, end, (h >> 3) & 15})
		at = end
	}
	return out, nil
}

// Preserve a leading access-unit/temporal delimiter. Never duplicate complete
// in-band headers: an extra delimiter can split a key chunk into two units.
func injectConfig(codec media.Codec, setup, data []byte, max int) ([]byte, error) {
	if len(setup) == 0 {
		return data, nil
	}
	var parse func([]byte) ([]unit, error)
	var delimiter byte
	switch codec {
	case media.H264:
		parse = func(b []byte) ([]unit, error) { return annexUnits(b, codec) }
		delimiter = 9
	case media.H265:
		parse = func(b []byte) ([]unit, error) { return annexUnits(b, codec) }
		delimiter = 35
	case media.AV1:
		parse = obuUnits
		delimiter = 2
	default:
		return nil, video.ErrUnsupported
	}
	before, e := parse(setup)
	if e != nil {
		return nil, e
	}
	key, e := parse(data)
	if e != nil {
		return nil, e
	}
	var present [64]bool
	for _, u := range key {
		present[u.typ] = true
	}
	// If the key itself has complete configuration, it wins.
	if codec == media.H264 && present[7] && present[8] || codec == media.H265 && present[32] && present[33] && present[34] || codec == media.AV1 && present[1] {
		return data, nil
	}
	pos := 0
	if len(key) > 0 && key[0].typ == delimiter {
		pos = key[0].end
	}
	n := len(data)
	for _, u := range before {
		if u.typ != delimiter && !present[u.typ] {
			if u.end-u.start > max-n {
				return nil, fmt.Errorf("webcodec: combined config/sample too large")
			}
			n += u.end - u.start
		}
	}
	if n == len(data) {
		return data, nil
	}
	result := make([]byte, 0, n)
	result = append(result, data[:pos]...)
	for _, u := range before {
		if u.typ != delimiter && !present[u.typ] {
			result = append(result, setup[u.start:u.end]...)
		}
	}
	result = append(result, data[pos:]...)
	return result, nil
}
